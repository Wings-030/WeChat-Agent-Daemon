package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

// Options wires dependencies into the message processing pipeline Engine.
type Options struct {
	Config    func() *config.Config
	Store     *store.Store
	Memory    *memory.Store
	Runtime   runtime.AgentRuntime
	MCP       *mcp.Server
	Channels  *channel.Registry
	Sandbox   *media.Sandbox
	Logger    *slog.Logger
	RandFloat func() float64
}

// Engine orchestrates dedupe, ACL/triggering, debounce, local commands,
// per-chat serialization, runtime turns, humanization, and emergency pause.
type Engine struct {
	drafts       sync.Map // one-use confirmations, scoped to an adapter lifetime
	lastActivity atomic.Int64
	analysisDone chan struct{}
	learnDone    chan struct{}
	cfgFn        func() *config.Config
	store        *store.Store
	memory       *memory.Store
	rt           runtime.AgentRuntime
	mcpSrv       *mcp.Server
	channels     *channel.Registry
	sandbox      *media.Sandbox
	logger       *slog.Logger
	acl          *ACL
	debouncer    *Debouncer
	randFloat    func() float64

	paused      atomic.Bool
	ingress     *chatQueue
	bindings    map[string]channelBinding
	generations map[string]uint64

	slots *turnLimit

	locksMu   sync.Mutex
	chatLocks map[string]*sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
}

// NewEngine constructs a pipeline Engine.
func NewEngine(opts Options) *Engine {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg := opts.Config()
	concurrency := 5
	if cfg != nil && cfg.Runtime.GlobalConcurrency > 0 {
		concurrency = cfg.Runtime.GlobalConcurrency
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{
		cfgFn:       opts.Config,
		store:       opts.Store,
		memory:      opts.Memory,
		rt:          opts.Runtime,
		mcpSrv:      opts.MCP,
		channels:    opts.Channels,
		sandbox:     opts.Sandbox,
		logger:      logger,
		acl:         NewACL(),
		ingress:     newChatQueue(max(4, concurrency)),
		bindings:    make(map[string]channelBinding),
		generations: make(map[string]uint64),
		debouncer:   NewDebouncer(),
		randFloat:   opts.RandFloat,
		slots:       newTurnLimit(concurrency),
		chatLocks:   make(map[string]*sync.Mutex),
		ctx:         ctx,
		cancel:      cancel,
	}
	if cfg != nil && cfg.Daemon.Paused {
		e.paused.Store(true)
	}
	if e.channels != nil && e.store != nil {
		e.analysisDone = make(chan struct{})
		go e.analysisLoop()
	}
	if c, ok := e.rt.(classifier); ok && e.store != nil && e.memory != nil {
		e.lastActivity.Store(time.Now().UnixMilli())
		e.learnDone = make(chan struct{})
		go e.learnLoop(c)
	}
	return e
}

// ACL exposes the underlying ACL evaluator (e.g. for deterministic test hooks).
func (e *Engine) ACL() *ACL {
	return e.acl
}

// IsPaused reports whether automatic outbound replies are paused.
func (e *Engine) IsPaused() bool {
	return e.paused.Load()
}

// SetPaused toggles emergency pause state.
func (e *Engine) SetPaused(v bool) {
	e.paused.Store(v)
}

func (e *Engine) bindTools(ctx context.Context, spec *runtime.SessionSpec, valid func() bool, hooks mcp.TurnHooks) {
	spec.Valid = valid
	if e.mcpSrv == nil {
		return
	}
	caps := mcp.DefaultP0Capabilities()
	if e.channels != nil {
		caps = e.channels.Capabilities(spec.Channel)
	}
	e.mcpSrv.AttachTurn(ctx, spec, caps, hooks)
}

// ProactiveRequest configures a manual WebUI-triggered proactive turn.
type ProactiveRequest struct {
	preview   bool
	scheduled *scheduler.Task
	Mode      string `json:"mode"`
	Ticket    string `json:"ticket"`
	Channel   string `json:"channel"`
	ChatID    string `json:"chatId"`
	Prompt    string `json:"prompt"`
}

// ProactiveResult summarizes the outcome of a manual proactive turn.
type ProactiveResult struct {
	Draft     string   `json:"draft,omitempty"`
	Ticket    string   `json:"ticket,omitempty"`
	SessionID string   `json:"sessionId"`
	Bubbles   []string `json:"bubbles"`
	Skipped   bool     `json:"skipped"`
	LatencyMS int64    `json:"latencyMs"`
}

// TriggerProactive executes a single manual proactive generation turn from WebUI
// for the target channel and chat, applying humanization rules.
// adminProfileContext returns the administrator's long-term profile only for
// administrator turns. It travels with the user message so profile updates do
// not change the stable system prompt hash.
func (e *Engine) adminProfileContext(ctx context.Context, admin bool) string {
	if e.memory == nil || !admin {
		return ""
	}
	prof, err := e.memory.GetProfile(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(prof.Content)
}

func (e *Engine) TriggerProactive(ctx context.Context, req ProactiveRequest) (result ProactiveResult, failure error) {
	trace := rand.Text()[:12]
	started := time.Now()
	feature := "proactive"
	switch req.Mode {
	case "draft", "raw", "confirm":
		feature = req.Mode
	}
	if req.scheduled != nil {
		feature = "scheduled"
	}
	stage, model := "prepare", ""
	reason := ""
	defer func() {
		if failure == nil || stage == "runtime" {
			return
		}
		i := store.Incident{Feature: feature, Model: model, Trace: trace, Source: "wxagd", Stage: stage, Category: "pipeline", Reason: store.ErrorClass(failure), DurationMS: time.Since(started).Milliseconds(), Outcome: "not_sent"}
		if stage == "delivery" {
			i.Outcome = "unconfirmed"
		}
		if reason != "" {
			i.Reason = reason
		}
		e.store.RecordIncident(i)
	}()
	if req.Mode == "cancel" {
		e.drafts.Delete(req.Ticket)
		return ProactiveResult{}, nil
	}
	e.lastActivity.Store(time.Now().UnixMilli())
	if e.rt == nil && req.Mode != "raw" {
		return ProactiveResult{}, fmt.Errorf("pipeline: runtime is not configured")
	}
	chName := strings.TrimSpace(req.Channel)
	chatID := strings.TrimSpace(req.ChatID)
	prompt := strings.TrimSpace(req.Prompt)
	if chName == "" || chatID == "" || prompt == "" {
		return ProactiveResult{}, fmt.Errorf("pipeline: channel, chatId, and prompt are required")
	}

	binding := e.binding(chName)
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(binding, cancel)
	defer func() { stop(); cancel() }()
	cfg := e.cfgFn()
	model = cfg.Runtime.Agy.ModelFor(chName, chatID)
	isGroup := strings.HasSuffix(chatID, "@chatroom")
	admin := runtime.IsAdmin(cfg.Admins, chName, chatID, isGroup)
	account, enabled := channelAccount(cfg, chName)
	valid := func() bool {
		current := e.cfgFn()
		if req.scheduled != nil && (!e.taskAllowed(current, req.scheduled.Target) || !e.store.TaskExists(ctx, req.scheduled.ID)) {
			return false
		}
		if current.Admins.MemoryOwner != cfg.Admins.MemoryOwner {
			return false
		}
		id, ok := channelAccount(current, chName)
		return enabled && ok && id == account && binding.Err() == nil && ctx.Err() == nil &&
			runtime.IsAdmin(current.Admins, chName, chatID, isGroup) == admin && (chName != "weixinoc" || admin)
	}
	if e.channels == nil || !valid() {
		reason = "channel_or_permission_unavailable"
		return ProactiveResult{}, errors.New("渠道不可用或没有发言权限")
	}
	_, ok := e.channels.Get(chName)
	if !ok {
		reason = "channel_disabled"
		return ProactiveResult{}, errors.New("渠道未启用")
	}
	chatLock := e.lockForChat(chName, chatID)
	chatLock.Lock()
	defer chatLock.Unlock()
	if !e.slots.acquire(ctx) {
		return ProactiveResult{}, ctx.Err()
	}
	defer e.slots.release()
	start := time.Now()
	window := memory.Window(chName, account, chatID)
	if err := e.applyForget(ctx, chName, chatID, window); err != nil {
		return ProactiveResult{}, err
	}
	generation := e.generation(chName, chatID, false)
	authorized := valid
	valid = func() bool {
		return generation == e.generation(chName, chatID, false) && authorized() && e.recallReady(ctx, chName, chatID) && e.windowReady(ctx, window)
	}
	defer e.applyForget(ctx, chName, chatID, window)
	if !valid() {
		return ProactiveResult{}, errors.New("发言权限已失效")
	}
	req.Channel, req.ChatID = chName, chatID
	aud := audience(cfg, chName, account, chatID, chatID, isGroup, admin)
	var input runtime.PromptInput
	if req.Mode == "" || req.Mode == "draft" {
		var err error
		input, err = e.composeInput(ctx, cfg, aud, account, req)
		if err != nil {
			return ProactiveResult{}, err
		}
	}
	if req.Mode != "" {
		if req.Mode == "draft" {
			e.drafts.Delete(req.Ticket)
		}
		type recipient struct {
			binding       context.Context
			account, chat string
			admin         bool
			generation    uint64
		}
		dest := recipient{binding, account, chatID, admin, generation}
		switch req.Mode {
		case "draft":
			writer, ok := e.rt.(interface {
				Draft(context.Context, runtime.SessionSpec, string) (string, error)
			})
			if !ok {
				return ProactiveResult{}, errors.New("当前引擎不支持草稿")
			}
			draftCtx, stop := context.WithTimeout(ctx, 90*time.Second)
			defer stop()
			stage = "runtime"
			spec := runtime.SessionSpec{TraceID: trace, DraftOnly: true, Channel: chName, ChatID: chatID, SenderID: "webui_admin", Audience: &aud, ModelID: cfg.Runtime.Agy.ModelFor(chName, chatID), SystemPrompt: draftSystem(cfg)}
			e.bindTools(draftCtx, &spec, valid, mcp.TurnHooks{})
			text, err := writer.Draft(draftCtx, spec, runtime.BuildTurnPrompt(input))
			if errors.Is(err, runtime.ErrQuotaExceeded) {
				return ProactiveResult{}, errors.New("模型额度不足或限流，草稿生成已暂停")
			}
			if err == nil {
				stage = "validate"
				switch {
				case !valid():
					reason = "binding_expired"
				case strings.TrimSpace(text) == "":
					reason = "empty_response"
				case isSkipSignal(text):
					reason = "model_skipped"
				}
			}
			if err != nil || reason != "" {
				return ProactiveResult{}, fmt.Errorf("草稿生成失败，没有发送消息。请查看活动记录 → 错误日志（%s）", trace)
			}
			ticket := rand.Text()
			e.drafts.Store(ticket, dest)
			time.AfterFunc(10*time.Minute, func() { e.drafts.Delete(ticket) })
			return ProactiveResult{Draft: text, Ticket: ticket}, nil
		case "confirm", "raw":
			if req.Mode == "confirm" {
				saved, ok := e.drafts.LoadAndDelete(req.Ticket)
				if !ok || saved != dest {
					return ProactiveResult{}, errors.New("收件人变化或草稿已失效，请重新生成")
				}
			}
			if isSkipSignal(req.Prompt) || (&delivery{e: e}).outboundText(chatID, req.Prompt) != req.Prompt {
				return ProactiveResult{}, errors.New("请检查消息内容或敏感信息")
			}
			ch, enabled := e.channels.Get(chName)
			if !enabled || !valid() || e.IsPaused() {
				return ProactiveResult{}, errors.New("收件人变化或草稿已失效，请重新生成")
			}
			stage = "delivery"
			sent, err := ch.SendText(ctx, mcp.SendTextRequest{ChatID: chatID, Text: req.Prompt})
			if err != nil || sent.Check() != nil || sent.Status == "skipped" {
				return ProactiveResult{}, errors.New("发送结果待确认，请先查看微信")
			}
			if e.store != nil {
				id := sent.MessageID
				if id == "" {
					id = "manual:" + rand.Text()
				}
				e.rememberOutgoing(account, chName, chatID, id, "text", req.Prompt)
				_ = e.store.RecordReply(ctx, chName, chatID, 0)
			}
			return ProactiveResult{Bubbles: []string{req.Prompt}}, nil
		default:
			return ProactiveResult{}, errors.New("无效的发消息操作")
		}
	}
	sandboxDir := ""
	if e.sandbox != nil {
		if d, err := e.sandbox.ChatDir(chName, chatID); err == nil {
			sandboxDir = d
		}
	}

	spec := runtime.SessionSpec{
		Audience:        &aud,
		Channel:         chName,
		ChatID:          chatID,
		SenderID:        "webui_admin",
		Admin:           admin,
		ModelID:         cfg.Runtime.Agy.ModelFor(chName, chatID),
		SystemPrompt:    e.chatSystem(cfg, chName, admin),
		MediaSandboxDir: sandboxDir,
	}
	spec.TraceID = trace
	spec.Purpose = "proactive"
	if req.scheduled != nil {
		spec.Purpose = "scheduled"
	}
	hooks := mcp.TurnHooks{}
	delivery := e.newDelivery(ctx, &spec, account, valid, &hooks)
	defer delivery.seal()
	e.bindTools(ctx, &spec, valid, hooks)

	if !valid() {
		return ProactiveResult{}, errors.New("发言权限已失效")
	}
	input.TurnNotes = delivery.turnNotes
	stage = "runtime"
	res, err := e.rt.RunTurn(ctx, spec, input, nil)
	if err != nil {
		return ProactiveResult{}, err
	}

	latencyMS := time.Since(start).Milliseconds()
	stage = "delivery"
	humanized, err := delivery.finish(ctx, res, cfg.Pipeline, admin)
	if delivery.wrote && e.store != nil {
		if recordErr := e.store.RecordReply(ctx, chName, chatID, 0); recordErr != nil {
			e.logger.Warn("record proactive reply", "error", recordErr)
		}
	}
	if err != nil {
		return ProactiveResult{}, err
	}
	return ProactiveResult{
		SessionID: res.SessionID,
		Bubbles:   humanized.Bubbles,
		Skipped:   humanized.Skipped,
		LatencyMS: latencyMS,
	}, nil
}

// Close cancels pending debounce batches and waits for active turns to exit.
func (e *Engine) Close() {
	e.cancel()
	if e.analysisDone != nil {
		<-e.analysisDone
	}
	if e.learnDone != nil {
		<-e.learnDone
	}
	e.ingress.close()
	e.debouncer.Close()
}

// HandleEvent processes a single normalized InboundEvent from any Channel adapter.
func (e *Engine) HandleEvent(ctx context.Context, ev channel.InboundEvent) {
	// Non-adapter callers must pass through the same durable ingress.
	if e.store != nil && !ev.Persisted && ev.Type != channel.EventConnection {
		cur := store.ChannelCursor{Channel: ev.Channel, AccountID: ev.AccountID}
		if err := channel.Receive(ctx, e.store, cur, []channel.InboundEvent{ev}, nil, e.cfgFn().Channels.Native.EventWindow.Std(), e.HandleEvent); err != nil {
			e.logger.Error("persist inbound", "error", err)
		}
		return
	}
	switch ev.Type {
	case channel.EventConnection:
		e.logger.Info("channel connection event",
			"channel", ev.Channel, "state", ev.ConnectionState)
		return

	case channel.EventRecalled:
		if ev.Channel == "native" && e.store != nil {
			_ = e.store.ForgetStickerHit(ctx, ev.AccountID, ev.MessageID)
		}
		e.debouncer.Recall(ev.Channel, ev.ChatID, ev.MessageID)
		return

	case channel.EventMessage:
		e.handleInboundMessage(ctx, ev)
	}
}

func (e *Engine) finish(ctx context.Context, ids []int64) {
	if e.store == nil || len(ids) == 0 {
		return
	}
	if err := e.store.FinishReceipts(ctx, ids); err != nil {
		e.logger.Error("finish inbound receipts", "error", err)
	}
}

func (e *Engine) reserve(ctx context.Context, ids []int64) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e.store == nil || len(ids) == 0 {
		return nil
	}
	return e.store.BeginDispatch(ctx, ids)
}

func (e *Engine) handleInboundMessage(ctx context.Context, ev channel.InboundEvent) {
	e.lastActivity.Store(time.Now().UnixMilli())
	if ev.IsFromSelf {
		return
	}
	cfg := e.cfgFn()
	ids := []int64{ev.ReceiptID}
	admin := runtime.IsAdmin(cfg.Admins, ev.Channel, ev.SenderID, ev.IsGroup)
	// Do not let ignored group commands enter chat history, learning or AI.
	cmd, isCommand := parseLocalCommand(ev, cfg.Pipeline.Commands)
	if ev.IsGroup {
		if text, _ := commandText(ev); strings.HasPrefix(text, "/") && (!admin || !isCommand) {
			e.finish(ctx, ids)
			return
		}
	}
	binding := e.binding(ev.Channel)
	allowed := func() bool {
		current := e.cfgFn()
		if ctx.Err() != nil || binding.Err() != nil || !e.access(current, ev, admin) {
			return false
		}
		if !e.IsPaused() {
			return true
		}
		return isCommand && admin && (cmd.Name == "/resume" || cmd.Name == "/status" || cmd.Name == "/pause")
	}
	reportSkip := func(reason string) {
		if e.store != nil && !ev.IsFromSelf && reason != "" {
			_, _ = e.store.RecordAudit(ctx, store.AuditLog{Channel: ev.Channel, ChatID: ev.ChatID, ToolName: "reply_check", Decision: "denied", Reason: reason})
		}
	}
	if !allowed() {
		if e.IsPaused() {
			reportSkip("paused")
		} else if result := e.acl.CheckAccess(cfg, ev, admin); !result.Allowed {
			reportSkip(result.Reason)
		}
		e.finish(ctx, ids)
		return
	}
	if !ev.Logged {
		if e.memory != nil {
			i := memory.Identity{Channel: ev.Channel, Account: ev.AccountID, User: ev.SenderID}
			alias := ev.SenderName
			if alias == "" {
				alias = e.contactName(ctx, ev.Channel, ev.SenderID)
			}
			if err := e.memory.Observe(ctx, i, person(cfg, i), ev.ChatID, alias); err != nil {
				e.logger.Warn("identity observation failed", "error", err)
			}
		}
		if !e.IsPaused() && e.channels != nil {
			if ch, ok := e.channels.Get(ev.Channel); ok {
				if reader, ok := ch.(interface {
					MarkRead(context.Context, string) error
				}); ok && cfg.Pipeline.ReadReceipt == "on_inbound" {
					readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
					_ = reader.MarkRead(readCtx, ev.ChatID)
					cancel()
				}
				if resolver, ok := ch.(channel.MediaResolver); ok {
					resolver.ResolveMedia(ctx, &ev)
				}
			}
		}
		if !allowed() {
			e.finish(ctx, ids)
			return
		}
		if !e.IsPaused() {
			ev = ensureVoicePlaceholder(ev)
		}
		if ctx.Err() != nil {
			return
		}
		if e.store != nil {
			content := strings.TrimSpace(ev.Text)
			if content == "" && len(ev.Attachments) > 0 {
				content = fmt.Sprintf("[%s]", ev.Attachments[0].Kind)
			}
			if content == "" && ev.Kind == channel.KindSticker {
				content = "[Sticker]"
			}
			payload, err := json.Marshal(ev)
			if err == nil {
				err = e.store.LogReceipt(ctx, ev.ReceiptID, payload, store.ChatLog{
					AccountID: ev.AccountID, Channel: ev.Channel, ChatID: ev.ChatID, MessageID: ev.MessageID, SenderID: ev.SenderID,
					SenderName: ev.SenderName, Direction: "incoming", MsgType: string(ev.Kind), Content: content, OccurredAt: ev.OccurredAt,
				})
			}
			if err != nil {
				e.logger.Error("checkpoint inbound", "error", err)
				return
			}
		}
	}

	if !allowed() {
		e.finish(ctx, ids)
		return
	}
	// Local direct commands bypass CLI, debounce, and (for admin /resume & /status) pause.
	if isCommand {
		if _, custom := cfg.Pipeline.Commands[cmd.Name]; custom && !ev.Admitted && !e.acl.CheckRateLimit(cfg, ev, admin) {
			e.finish(ctx, ids)
			return
		}
		if err := e.reserve(ctx, ids); err != nil {
			e.logger.Warn("cannot reserve local command", "error", err)
			return
		}
		if !allowed() {
			e.finish(ctx, ids)
			return
		}
		reply := e.executeLocalCommand(ctx, ev, admin, cmd)
		if reply != "" && allowed() {
			e.deliverControlReply(ctx, ev, reply)
		}
		e.finish(ctx, ids)
		return
	}

	if e.IsPaused() {
		e.finish(ctx, ids)
		return
	}

	if ev.Channel == "native" && ev.Kind == channel.KindSticker && e.channels != nil && e.store != nil {
		if ch, ok := e.channels.Get(ev.Channel); ok {
			if observer, ok := ch.(interface {
				ObserveSticker(context.Context, store.StickerHit, func() bool)
			}); ok {
				hit := store.StickerHit{Account: ev.AccountID, Message: ev.MessageID, Chat: ev.ChatID, At: ev.OccurredAt.Unix()}
				snapshot := ev
				go func() {
					work, cancel := context.WithTimeout(binding, 45*time.Second)
					defer cancel()
					observer.ObserveSticker(work, hit, func() bool { return work.Err() == nil && !e.IsPaused() && e.access(e.cfgFn(), snapshot, admin) })
				}()
			}
		}
	}
	// Admission & trigger rules (DM whitelist / group wake / probability).
	if ev.IsGroup && ev.Kind != channel.KindPat {
		e.sample(ctx, ev, "")
	}
	// Keep the receipt pending until the batch reaches the Agent.
	item := DebouncedItem{Kind: ev.Kind, HadQuote: ev.Quote != nil,
		Separate:  ev.Kind == channel.KindImage && !cfg.Pipeline.MergeAlbum,
		ReceiptID: ev.ReceiptID,
		MessageID: ev.MessageID,
		Text:      strings.TrimSpace(ev.Text), Mention: ev.MentionsSelf,
		Quote:       ev.Quote,
		Attachments: ev.Attachments,
		OccurredAt:  ev.OccurredAt,
	}
	meta := DebouncedBatch{
		AccountID: ev.AccountID, binding: binding, generation: e.generation(ev.Channel, ev.ChatID, false),
		Channel:    ev.Channel,
		ChatID:     ev.ChatID,
		SenderID:   ev.SenderID,
		SenderName: ev.SenderName,
		IsGroup:    ev.IsGroup,
		Admin:      admin,
	}
	enqueue := func() bool {
		return e.debouncer.Add(meta, item, cfg.Pipeline.DebounceWindow.Std(), func(batch DebouncedBatch) {
			e.processBatch(batch.binding, batch)
		})
	}
	// Only an active mention by this sender can accept unaddressed follow-ups.
	if ev.IsGroup && ev.SenderID != "" && !ev.MentionsSelf && (ev.Kind == channel.KindText || ev.Kind == channel.KindImage || ev.Kind == channel.KindFile) {
		item.FollowUp = true
		if enqueue() {
			return
		}
		item.FollowUp = false
	}
	trig := e.acl.CheckAdmission(cfg, ev, admin)
	if !trig.Allowed {
		if trig.Reason != "group_pat_other" {
			reportSkip(trig.Reason)
		}
		e.finish(ctx, ids)
		return
	}

	// Rate limiting.
	if !ev.Admitted && !e.acl.CheckRateLimit(cfg, ev, admin) {
		e.finish(ctx, ids)
		reportSkip("rate_limit")
		e.logger.Warn("chat rate limit exceeded", "channel", ev.Channel, "chat_id", ev.ChatID)
		return
	}

	if e.store != nil && !ev.Admitted {
		if err := e.store.AdmitReceipt(ctx, ev.ReceiptID); err != nil {
			e.logger.Error("checkpoint admission", "error", err)
			return
		}
	}

	// A probabilistic interjection or always-follow rule is not a management request.
	if admin && ev.IsGroup {
		meta.passive = !ev.MentionsSelf && trig.Reason != "group_prefix"
	}
	item.Text = trig.CleanText
	enqueue()
}

func ensureVoicePlaceholder(ev channel.InboundEvent) channel.InboundEvent {
	if ev.Kind != channel.KindVoice || strings.TrimSpace(ev.Text) != "" {
		return ev
	}
	durSec := 0
	for i := range ev.Attachments {
		if ev.Attachments[i].Kind == channel.KindVoice {
			durSec = ev.Attachments[i].DurationSec
			break
		}
	}
	if durSec > 0 {
		ev.Text = fmt.Sprintf("[Voice %ds]", durSec)
	} else {
		ev.Text = "[Voice]"
	}
	return ev
}

func (e *Engine) deliverControlReply(ctx context.Context, ev channel.InboundEvent, reply string) {
	if e.channels == nil {
		return
	}
	ch, ok := e.channels.Get(ev.Channel)
	if !ok {
		return
	}
	if err := sendText(ctx, ch, mcp.SendTextRequest{
		ChatID: ev.ChatID,
		Text:   reply,
	}); err != nil {
		e.logger.Warn("send local command reply failed", "channel", ev.Channel, "chat_id", ev.ChatID, "error", err)
	}
}

func (e *Engine) processBatch(ctx context.Context, batch DebouncedBatch) {
	if ctx.Err() != nil || e.rt == nil {
		return
	}
	if e.IsPaused() {
		e.finish(ctx, receiptIDs(batch))
		return
	}
	chatLock := e.lockForChat(batch.Channel, batch.ChatID)
	chatLock.Lock()
	defer chatLock.Unlock()
	if !e.slots.acquire(ctx) {
		return
	}
	defer e.slots.release()
	for len(batch.Items) > 0 {
		before := len(batch.Items)
		e.runBatch(ctx, &batch)
		if len(batch.Items) == before {
			return
		}
	}
}

func receiptIDs(batch DebouncedBatch) []int64 {
	ids := make([]int64, 0, len(batch.Items))
	for _, item := range batch.Items {
		if item.ReceiptID != 0 {
			ids = append(ids, item.ReceiptID)
		}
	}
	return ids
}

func (e *Engine) quotaBlocked(model string) bool {
	gate, ok := e.rt.(runtime.QuotaGate)
	return ok && gate.QuotaBlocked(model)
}

func (e *Engine) runBatch(ctx context.Context, batch *DebouncedBatch) {
	ids := receiptIDs(*batch)
	// A recalled mention must not turn its unaddressed attachments into a wake.
	if batch.IsGroup && !slices.ContainsFunc(batch.Items, func(it DebouncedItem) bool { return !it.FollowUp }) {
		e.finish(ctx, ids)
		return
	}
	cfg := e.cfgFn()
	ev := channel.InboundEvent{Channel: batch.Channel, ChatID: batch.ChatID, AccountID: batch.AccountID, SenderID: batch.SenderID, IsGroup: batch.IsGroup}
	if len(batch.Items) > 0 {
		ev.OccurredAt = batch.Items[0].OccurredAt
	}
	window := memory.Window(batch.Channel, batch.AccountID, batch.ChatID)
	if err := e.applyForget(ctx, batch.Channel, batch.ChatID, window); err != nil {
		e.logger.Error("memory reset pending", "error", err)
		return
	}
	defer e.applyForget(ctx, batch.Channel, batch.ChatID, window)
	valid := func() bool {
		return e.recallReady(ctx, batch.Channel, batch.ChatID) && e.windowReady(ctx, window) && e.cfgFn().Admins.MemoryOwner == cfg.Admins.MemoryOwner && ctx.Err() == nil && !e.IsPaused() && batch.generation == e.generation(batch.Channel, batch.ChatID, false) && e.access(e.cfgFn(), ev, batch.Admin)
	}
	if !valid() {
		e.finish(ctx, ids)
		return
	}
	if e.store != nil {
		for i, it := range batch.Items {
			if q := it.Quote; q != nil && !q.Recalled && q.MessageID != "" {
				recalled, err := e.store.IsRecalled(ctx, batch.Channel, batch.ChatID, q.MessageID)
				if recalled || err != nil {
					batch.Items[i].Quote = nil
				}
			}
		}
	}
	purpose := "dm"
	if batch.IsGroup {
		purpose = "group"
	}
	if e.quotaBlocked(cfg.Runtime.Agy.ModelFor(batch.Channel, batch.ChatID)) {
		e.store.RecordIncident(store.Incident{Feature: purpose, Model: cfg.Runtime.Agy.ModelFor(batch.Channel, batch.ChatID), Category: "quota", Stage: "quota_check", Reason: "quota_paused", Source: "wxagd", Outcome: "not_sent"})
		// Finalize the receipt without typing or sending a late reply.
		e.finish(ctx, ids)
		return
	}
	turnAdmin := batch.Admin
	lines, images, audio := assembleBatchInput(*batch)
	userText := strings.Join(lines, "\n")
	if strings.TrimSpace(userText) == "" && len(images) == 0 && len(audio) == 0 {
		e.finish(ctx, ids)
		return
	}

	var through int64
	var logs []store.ChatLog
	if e.store != nil && cfg.Pipeline.GroupContextLimit > 0 {
		since := time.Time{}
		if batch.IsGroup {
			since = time.Now().Add(-time.Duration(cfg.Pipeline.GroupContextMinutes) * time.Minute)
		}
		history, err := e.store.TargetHistory(ctx, batch.Channel, batch.AccountID, batch.ChatID, since, cfg.Pipeline.GroupContextLimit+len(batch.Items))
		if err != nil {
			e.logger.Warn("history unavailable", "error", err)
		}
		for _, l := range history {
			if batch.IsGroup || replayOutgoing(l) {
				logs = append(logs, l)
				through = l.ID
			}
		}
	}
	// Retrieve scoped long-term memories (empty string on zero hits).
	aud := audience(cfg, batch.Channel, batch.AccountID, batch.ChatID, batch.SenderID, batch.IsGroup, batch.Admin)
	aud.Text = batch.Items[len(batch.Items)-1].Text
	aud.Source = batch.Items[len(batch.Items)-1].MessageID
	input := e.scopedInput(ctx, aud, userText, false)
	// Prepare per-chat media sandbox and ephemeral MCP session binding.
	sandboxDir := ""
	if e.sandbox != nil {
		if d, err := e.sandbox.ChatDir(batch.Channel, batch.ChatID); err == nil {
			sandboxDir = d
		}
	}

	spec := runtime.SessionSpec{
		Audience:        &aud,
		Channel:         batch.Channel,
		ChatID:          batch.ChatID,
		SenderID:        batch.SenderID,
		Admin:           turnAdmin,
		ModelID:         cfg.Runtime.Agy.ModelFor(batch.Channel, batch.ChatID),
		SystemPrompt:    e.chatSystem(cfg, batch.Channel, turnAdmin && !batch.IsGroup),
		MediaSandboxDir: sandboxDir,
	}
	mode := cfg.Access.GroupReply
	if override := cfg.Access.GroupReplies[batch.ChatID]; override != "" {
		mode = override
	}
	patTurn := batch.IsGroup && slices.ContainsFunc(batch.Items, func(it DebouncedItem) bool { return it.Kind == channel.KindPat && it.Mention })
	if patTurn {
		// A later text in the same batch must not reintroduce targeting.
		mode = "plain"
	}
	reply := e.groupReply(*batch, mode, valid)
	hooks := mcp.TurnHooks{Text: reply}
	if turnAdmin {
		hooks.Admin = e.adminTurn(cfg, *batch, valid)
	}
	spec.TraceID = rand.Text()[:12]
	delivery := e.newDelivery(ctx, &spec, batch.AccountID, valid, &hooks)
	defer delivery.seal()
	e.bindTools(ctx, &spec, valid, hooks)

	// Agent tools can send messages during RunTurn, before a text reply exists.
	if !valid() {
		e.finish(ctx, ids)
		return
	}
	if err := e.reserve(ctx, ids); err != nil {
		var stale *store.UnavailableReceipt
		if errors.As(err, &stale) {
			// A recall can arrive after the timer fires, e.g. during memory
			// lookup. Rebuild the prompt without losing the rest of the batch.
			kept := batch.Items[:0]
			for _, item := range batch.Items {
				if item.ReceiptID != stale.ID {
					kept = append(kept, item)
				}
			}
			batch.Items = kept
		} else {
			e.logger.Error("cannot reserve pending messages", "error", err)
		}
		return
	}
	if !valid() {
		e.finish(ctx, ids)
		return
	}
	if cfg.Pipeline.Typing && !batch.IsGroup && e.channels != nil {
		if ch, ok := e.channels.Get(batch.Channel); ok {
			signal := func(active bool) {
				c, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				_ = ch.SendTyping(c, batch.ChatID, active)
			}
			signal(true)
			defer signal(false)
		}
	}
	if !valid() {
		e.finish(ctx, ids)
		return
	}
	attachHistory(&input, *batch, lines, logs, cfg.Pipeline, userText)
	input.RecoverText = recoveryText(*batch, lines, logs, cfg.Pipeline, userText)
	input.Images, input.Audio, input.TurnNotes = images, audio, delivery.turnNotes
	if patTurn {
		input.TurnNotes = strings.TrimSpace(input.TurnNotes + "\n" + prompt.Text("pat"))
	}
	res, err := e.rt.RunTurn(ctx, spec, input, nil)
	if err != nil {
		if errors.Is(err, runtime.ErrQuotaExceeded) {
			e.finish(ctx, ids)
			return
		}
		e.logger.Error("agent turn failed",
			"channel", batch.Channel, "chat_id", batch.ChatID, "error", err)
		return
	}

	output, err := delivery.finish(ctx, res, cfg.Pipeline, turnAdmin)
	if err != nil {
		e.store.RecordIncident(store.Incident{Feature: purpose, Model: spec.ModelID, Trace: spec.TraceID, Stage: "delivery", Category: "pipeline", Reason: store.ErrorClass(err), Source: "wxagd", Outcome: "unconfirmed", Stop: res.StopReason})
		e.logger.Error("outbound delivery stopped", "channel", batch.Channel, "chat_id", batch.ChatID)
	}
	if err == nil && output.Empty && !delivery.wrote {
		e.store.RecordIncident(store.Incident{Feature: purpose, Model: spec.ModelID, Trace: spec.TraceID, Stage: "validate", Category: "response", Reason: "empty_response", Source: "wxagd", Outcome: "not_sent", Stop: res.StopReason})
	}
	if delivery.wrote && e.store != nil {
		if !batch.IsGroup && batch.Items[len(batch.Items)-1].Kind != channel.KindSticker && len(output.Bubbles) > 0 {
			ev.MessageID = aud.Source
			ev.Text = aud.Text
			e.sample(ctx, ev, strings.Join(output.Bubbles, "\n"))
		}
		if err := e.store.RecordReply(ctx, batch.Channel, batch.ChatID, through); err != nil {
			e.logger.Warn("record reply", "error", err)
		}
	}
	e.finish(ctx, ids)
}

func assembleBatchInput(batch DebouncedBatch) ([]string, []runtime.ImageInput, []runtime.AudioInput) {
	lines := make([]string, len(batch.Items))
	var images []runtime.ImageInput
	var audio []runtime.AudioInput

	for i, it := range batch.Items {
		var parts []string
		if it.Kind == channel.KindSticker {
			parts = append(parts, "[Sticker]")
		}
		if q := it.Quote; q != nil && !q.Recalled && q.ImagePath != "" {
			if data, err := os.ReadFile(q.ImagePath); err == nil && len(data) > 0 {
				images = append(images, runtime.ImageInput{MimeType: http.DetectContentType(data), Data: data})
				parts = append(parts, "[Quoted image]")
			} else {
				parts = append(parts, "[Quoted image unavailable]")
			}
		}
		if it.Quote != nil && !it.Quote.Recalled && strings.TrimSpace(it.Quote.Text) != "" {
			qSender := strings.TrimSpace(it.Quote.SenderName)
			if qSender == "" {
				qSender = it.Quote.SenderID
			}
			if qSender != "" {
				parts = append(parts, fmt.Sprintf("[Quote %s: %s]", qSender, it.Quote.Text))
			} else {
				parts = append(parts, fmt.Sprintf("[Quote: %s]", it.Quote.Text))
			}
		}
		if txt := strings.TrimSpace(it.Text); txt != "" {
			parts = append(parts, txt)
		}
		for _, att := range it.Attachments {
			if att.Kind == channel.KindImage {
				if att.LocalPath != "" {
					if data, err := os.ReadFile(att.LocalPath); err == nil && len(data) > 0 {
						images = append(images, runtime.ImageInput{
							MimeType: att.MimeType,
							Data:     data,
						})
						parts = append(parts, fmt.Sprintf("[Image: %s]", att.LocalPath))
					}
				} else if att.DownloadErr != "" {
					parts = append(parts, "[Image unavailable]")
				}
			} else if att.Kind == channel.KindFile {
				if att.LocalPath != "" {
					parts = append(parts, fmt.Sprintf("[File: %s]", att.LocalPath))
				} else {
					parts = append(parts, "[File unavailable]")
				}
			} else if att.Kind == channel.KindVoice {
				switch {
				case att.LocalPath == "":
					parts = append(parts, "[Voice unavailable]")
				default:
					data, err := os.ReadFile(att.LocalPath)
					if err != nil || len(data) == 0 {
						parts = append(parts, "[Voice unreadable]")
					} else if contentType := audioContentType(att.MimeType, data); contentType == "" {
						parts = append(parts, "[Voice unsupported]")
					} else {
						audio = append(audio, runtime.AudioInput{MimeType: contentType, Data: data})
					}
				}
			}
		}
		lines[i] = strings.Join(parts, " ")
	}
	return lines, images, audio
}

func audioContentType(declared string, data []byte) string {
	if t := strings.TrimSpace(declared); strings.HasPrefix(strings.ToLower(t), "audio/") {
		return t
	}
	if t := http.DetectContentType(data); strings.HasPrefix(strings.ToLower(t), "audio/") {
		return t
	}
	return ""
}

func (e *Engine) lockForChat(ch, chatID string) *sync.Mutex {
	key := ch + "\x00" + chatID
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	m, ok := e.chatLocks[key]
	if !ok {
		m = &sync.Mutex{}
		e.chatLocks[key] = m
	}
	return m
}
