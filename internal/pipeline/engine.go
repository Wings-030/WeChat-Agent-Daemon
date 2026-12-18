package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/memory"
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
	STT       media.Transcriber
	Logger    *slog.Logger
	RandFloat func() float64
}

// Engine orchestrates dedupe, STT, ACL/triggering, debounce, local commands,
// per-chat serialization, runtime turns, humanization, and emergency pause.
type Engine struct {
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

	sttMu sync.RWMutex
	stt   media.Transcriber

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
		stt:         opts.STT,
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

// SetSTT updates the active STT client on config hot-reload.
func (e *Engine) SetSTT(stt media.Transcriber) {
	e.sttMu.Lock()
	e.stt = stt
	e.sttMu.Unlock()
}

func (e *Engine) getSTT() media.Transcriber {
	e.sttMu.RLock()
	s := e.stt
	e.sttMu.RUnlock()
	return s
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
	scheduled *scheduler.Task
	Channel   string `json:"channel"`
	ChatID    string `json:"chatId"`
	Prompt    string `json:"prompt"`
}

// ProactiveResult summarizes the outcome of a manual proactive turn.
type ProactiveResult struct {
	SessionID string   `json:"sessionId"`
	Bubbles   []string `json:"bubbles"`
	Skipped   bool     `json:"skipped"`
	LatencyMS int64    `json:"latencyMs"`
}

// TriggerProactive executes a single manual proactive generation turn from WebUI
// for the target channel and chat, applying humanization rules.
func (e *Engine) TriggerProactive(ctx context.Context, req ProactiveRequest) (ProactiveResult, error) {
	e.lastActivity.Store(time.Now().UnixMilli())
	if e.rt == nil {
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
	isGroup := strings.HasSuffix(chatID, "@chatroom")
	profile := runtime.DetermineProfile(cfg.Admins, chName, chatID, isGroup)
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
			runtime.DetermineProfile(current.Admins, chName, chatID, isGroup) == profile && (chName != "weixinoc" || profile == runtime.ProfileAdminPrivate)
	}
	if e.channels == nil || !valid() {
		return ProactiveResult{}, errors.New("渠道不可用或没有发言权限")
	}
	ch, ok := e.channels.Get(chName)
	if !ok {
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
	authorized := valid
	valid = func() bool { return authorized() && e.recallReady(ctx, chName, chatID) && e.windowReady(ctx, window) }
	defer e.applyForget(ctx, chName, chatID, window)
	if !valid() {
		return ProactiveResult{}, errors.New("发言权限已失效")
	}
	aud := audience(cfg, chName, account, chatID, chatID, isGroup, profile)
	var memProfile memory.Profile
	var memCtx string
	if e.memory != nil {
		access := aud.Access()
		if resp, err := e.memory.Search(ctx, access, memory.SearchRequest{Query: prompt, Limit: 5}); err == nil {
			memCtx = memory.FormatContextBlock(resp.Hits)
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
		Profile:         profile,
		ModelID:         cfg.Runtime.Agy.ModelFor(chName, chatID),
		SystemPrompt:    runtime.BuildSystemPrompt(cfg.Persona.SystemPrompt, memProfile, profile),
		MediaSandboxDir: sandboxDir,
	}
	e.bindTools(ctx, &spec, valid, mcp.TurnHooks{})

	if !valid() {
		return ProactiveResult{}, errors.New("发言权限已失效")
	}
	prefix := "[管理员手动主动发言指令]\n"
	if req.scheduled != nil {
		prefix = "[定时任务到期，请在当前会话执行，不要重新创建任务]\n"
	}
	res, err := e.rt.RunTurn(ctx, spec, runtime.PromptInput{
		Text:          prefix + prompt,
		MemoryContext: memCtx,
	}, nil)
	if err != nil {
		return ProactiveResult{}, err
	}

	humanized := Humanize(res.Text, cfg.Pipeline, profile, e.randFloat)
	latencyMS := time.Since(start).Milliseconds()

	if !humanized.Skipped {
		for i, bubble := range humanized.Bubbles {
			if i > 0 && humanized.Delays[i] > 0 {
				timer := time.NewTimer(humanized.Delays[i])
				select {
				case <-ctx.Done():
					timer.Stop()
					return ProactiveResult{}, ctx.Err()
				case <-timer.C:
				}
			}
			if !valid() {
				return ProactiveResult{}, errors.New("发言权限已失效")
			}
			if sendErr := sendText(ctx, ch, mcp.SendTextRequest{
				ChatID: chatID,
				Text:   bubble,
			}); sendErr != nil {
				return ProactiveResult{}, fmt.Errorf("send proactive bubble #%d: %w", i+1, sendErr)
			}
			if e.store != nil {
				_, _ = e.store.AppendChatLog(ctx, store.ChatLog{
					Channel:    chName,
					ChatID:     chatID,
					SenderID:   "assistant",
					SenderName: "Assistant",
					Direction:  "outgoing",
					MsgType:    "text",
					Content:    bubble,
					OccurredAt: time.Now().UTC(),
				})
			}
		}
		if e.store != nil && len(humanized.Bubbles) > 0 {
			if err := e.store.RecordReply(ctx, chName, chatID, 0); err != nil {
				e.logger.Warn("record proactive reply", "error", err)
			}
		}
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
	profile := runtime.DetermineProfile(cfg.Admins, ev.Channel, ev.SenderID, ev.IsGroup)
	if ev.InitialProfile != "" && ev.InitialProfile != string(profile) {
		e.finish(ctx, ids)
		return
	}
	ev.InitialProfile = string(profile)
	binding := e.binding(ev.Channel)
	allowed := func() bool {
		current := e.cfgFn()
		if ctx.Err() != nil || binding.Err() != nil || !e.access(current, ev, profile) {
			return false
		}
		if !e.IsPaused() {
			return true
		}
		cmd, ok := parseLocalCommand(ev)
		return ok && profile == runtime.ProfileAdminPrivate && (cmd.Name == "/resume" || cmd.Name == "/status" || cmd.Name == "/pause")
	}
	if !allowed() {
		e.finish(ctx, ids)
		return
	}
	if !ev.Logged {
		if e.memory != nil {
			i := memory.Identity{Channel: ev.Channel, Account: ev.AccountID, User: ev.SenderID}
			if err := e.memory.Observe(ctx, i, person(cfg, i), ev.ChatID, ev.SenderName); err != nil {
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
			ev = e.transcribeVoiceIfNeeded(ctx, ev)
		}
		if ctx.Err() != nil {
			return
		}
		if e.store != nil {
			content := strings.TrimSpace(ev.Text)
			if content == "" && len(ev.Attachments) > 0 {
				content = fmt.Sprintf("[%s]", ev.Attachments[0].Kind)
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
	if cmd, ok := parseLocalCommand(ev, cfg.Pipeline.Commands); ok {
		if _, custom := cfg.Pipeline.Commands[cmd.Name]; custom && !ev.Admitted && !e.acl.CheckRateLimit(cfg, ev, profile) {
			e.finish(ctx, ids)
			return
		}
		if err := e.reserve(ctx, ids); err != nil {
			e.logger.Warn("cannot reserve local command", "error", err)
			return
		}
		reply := e.executeLocalCommand(ctx, ev, profile, cmd)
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
					observer.ObserveSticker(work, hit, func() bool { return work.Err() == nil && !e.IsPaused() && e.access(e.cfgFn(), snapshot, profile) })
				}()
			}
		}
	}
	// Admission & trigger rules (DM whitelist / group wake / probability).
	if ev.IsGroup {
		e.sample(ctx, ev)
	}
	trig := e.acl.CheckAdmission(cfg, ev, profile)
	if !trig.Allowed {
		e.finish(ctx, ids)
		return
	}

	// Rate limiting.
	if !ev.Admitted && !e.acl.CheckRateLimit(cfg, ev, profile) {
		e.finish(ctx, ids)
		e.logger.Warn("chat rate limit exceeded", "channel", ev.Channel, "chat_id", ev.ChatID)
		return
	}

	if e.store != nil && !ev.Admitted {
		if err := e.store.AdmitReceipt(ctx, ev.ReceiptID); err != nil {
			e.logger.Error("checkpoint admission", "error", err)
			return
		}
	}

	// Keep the receipt pending until the batch reaches the Agent.
	item := DebouncedItem{Kind: ev.Kind,
		Separate:    ev.Kind == channel.KindImage && !cfg.Pipeline.MergeAlbum,
		ReceiptID:   ev.ReceiptID,
		MessageID:   ev.MessageID,
		Text:        trig.CleanText,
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
		Profile:    profile,
	}
	e.debouncer.Add(meta, item, cfg.Pipeline.DebounceWindow.Std(), func(batch DebouncedBatch) {
		e.processBatch(batch.binding, batch)
	})
}

func (e *Engine) transcribeVoiceIfNeeded(ctx context.Context, ev channel.InboundEvent) channel.InboundEvent {
	var voiceAtt *channel.MediaAttachment
	for i := range ev.Attachments {
		if ev.Attachments[i].Kind == channel.KindVoice {
			voiceAtt = &ev.Attachments[i]
			break
		}
	}
	if ev.Kind != channel.KindVoice && voiceAtt == nil {
		return ev
	}

	durSec := 0
	if voiceAtt != nil {
		durSec = voiceAtt.DurationSec
	}

	var formatted string
	if strings.TrimSpace(ev.VoiceTranscript) != "" {
		formatted = media.FormatVoiceTranscript(durSec, ev.VoiceTranscript)
	} else if voiceAtt != nil && voiceAtt.LocalPath != "" {
		if stt := e.getSTT(); stt != nil {
			txt, err := stt.Transcribe(ctx, voiceAtt.LocalPath)
			if err != nil {
				e.logger.Warn("inbound voice STT failed; degrading to placeholder",
					"channel", ev.Channel, "chat_id", ev.ChatID, "error", err)
				formatted = media.FormatVoiceFallback(durSec)
			} else {
				formatted = media.FormatVoiceTranscript(durSec, txt)
			}
		} else {
			formatted = media.FormatVoiceFallback(durSec)
		}
	} else {
		formatted = media.FormatVoiceFallback(durSec)
	}

	if strings.TrimSpace(ev.Text) == "" {
		ev.Text = formatted
	} else {
		ev.Text = ev.Text + "\n" + formatted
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

func (e *Engine) runBatch(ctx context.Context, batch *DebouncedBatch) {
	ids := receiptIDs(*batch)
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
		return e.recallReady(ctx, batch.Channel, batch.ChatID) && e.windowReady(ctx, window) && e.cfgFn().Admins.MemoryOwner == cfg.Admins.MemoryOwner && ctx.Err() == nil && !e.IsPaused() && batch.generation == e.generation(batch.Channel, batch.ChatID, false) && e.access(e.cfgFn(), ev, batch.Profile)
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
	userText, images := assembleBatchInput(*batch)
	if strings.TrimSpace(userText) == "" && len(images) == 0 {
		e.finish(ctx, ids)
		return
	}

	// Build incremental missed group context since last reply.
	incrementalCtx := ""
	var through int64
	if batch.IsGroup && e.store != nil {
		incrementalCtx, through = e.buildIncrementalGroupContext(ctx, *batch)
	}

	// Retrieve scoped long-term memories (empty string on zero hits).
	aud := audience(cfg, batch.Channel, batch.AccountID, batch.ChatID, batch.SenderID, batch.IsGroup, batch.Profile)
	aud.Text = batch.Items[len(batch.Items)-1].Text
	aud.Source = batch.Items[len(batch.Items)-1].MessageID
	var memProfile memory.Profile
	var memCtx string
	if e.memory != nil {
		access := aud.Access()
		if resp, err := e.memory.Search(ctx, access, memory.SearchRequest{
			Query: userText,
			Limit: 5,
		}); err == nil {
			memCtx = memory.FormatContextBlock(resp.Hits)
		}
	}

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
		Profile:         batch.Profile,
		ModelID:         cfg.Runtime.Agy.ModelFor(batch.Channel, batch.ChatID),
		SystemPrompt:    runtime.BuildSystemPrompt(cfg.Persona.SystemPrompt, memProfile, batch.Profile),
		MediaSandboxDir: sandboxDir,
	}
	mode := cfg.Access.GroupReply
	if override := cfg.Access.GroupReplies[batch.ChatID]; override != "" {
		mode = override
	}
	reply := e.groupReply(*batch, mode, valid)
	e.bindTools(ctx, &spec, valid, mcp.TurnHooks{Text: reply, Admin: e.adminTurn(cfg, *batch, valid)})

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
	res, err := e.rt.RunTurn(ctx, spec, runtime.PromptInput{
		Text:               userText,
		Images:             images,
		IncrementalContext: incrementalCtx,
		MemoryContext:      memCtx,
	}, nil)
	if err != nil {
		e.logger.Error("agent turn failed",
			"channel", batch.Channel, "chat_id", batch.ChatID, "error", err)
		return
	}

	humanized := Humanize(res.Text, cfg.Pipeline, batch.Profile, e.randFloat)

	if humanized.Skipped || len(humanized.Bubbles) == 0 || !valid() {
		e.finish(ctx, ids)
		return
	}

	if e.channels == nil {
		return
	}
	ch, ok := e.channels.Get(batch.Channel)
	if !ok {
		return
	}

	for i, bubble := range humanized.Bubbles {
		if !valid() {
			return
		}
		if i > 0 && humanized.Delays[i] > 0 {
			timer := time.NewTimer(humanized.Delays[i])
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if !valid() {
			return
		}
		var sendErr error
		if reply != nil {
			_, sendErr = reply(ctx, bubble)
		} else {
			sendErr = sendText(ctx, ch, mcp.SendTextRequest{ChatID: batch.ChatID, Text: bubble})
		}
		if sendErr != nil {
			e.logger.Error("outbound bubble send failed; stopping without blind retry",
				"channel", batch.Channel, "chat_id", batch.ChatID, "bubble_index", i, "error", sendErr)
			return
		}
		if e.store != nil {
			_, _ = e.store.AppendChatLog(ctx, store.ChatLog{
				Channel:    batch.Channel,
				ChatID:     batch.ChatID,
				SenderID:   "assistant",
				SenderName: "Assistant",
				Direction:  "outgoing",
				MsgType:    "text",
				Content:    bubble,
				OccurredAt: time.Now().UTC(),
			})
		}
	}
	if e.store != nil {
		if !batch.IsGroup && batch.Items[len(batch.Items)-1].Kind != channel.KindSticker {
			ev.MessageID = aud.Source
			ev.Text = aud.Text
			e.sample(ctx, ev)
		}
		if err := e.store.RecordReply(ctx, batch.Channel, batch.ChatID, through); err != nil {
			e.logger.Warn("record reply", "error", err)
		}
	}
	e.finish(ctx, ids)
}

func (e *Engine) buildIncrementalGroupContext(ctx context.Context, batch DebouncedBatch) (string, int64) {
	logs, err := e.store.MissedMessages(ctx, batch.Channel, batch.ChatID)
	if err != nil || len(logs) == 0 {
		return "", 0
	}
	batchMsgIDs := make(map[string]struct{}, len(batch.Items))
	for _, it := range batch.Items {
		if it.MessageID != "" {
			batchMsgIDs[it.MessageID] = struct{}{}
		}
	}

	var missed []store.ChatLog
	for _, l := range logs {
		if l.Direction == "outgoing" {
			continue
		}
		if l.MessageID != "" {
			if _, inBatch := batchMsgIDs[l.MessageID]; inBatch {
				continue
			}
		}
		missed = append(missed, l)
	}
	return runtime.FormatColdStartHistory(missed), logs[len(logs)-1].ID
}

func assembleBatchInput(batch DebouncedBatch) (string, []runtime.ImageInput) {
	var lines []string
	var images []runtime.ImageInput

	senderLabel := strings.TrimSpace(batch.SenderName)
	if senderLabel == "" {
		senderLabel = batch.SenderID
	}

	for _, it := range batch.Items {
		var parts []string
		if q := it.Quote; q != nil && !q.Recalled && q.ImagePath != "" {
			if data, err := os.ReadFile(q.ImagePath); err == nil && len(data) > 0 {
				images = append(images, runtime.ImageInput{MimeType: http.DetectContentType(data), Data: data})
				parts = append(parts, "[引用图片]")
			} else {
				parts = append(parts, "[引用图片下载失败]")
			}
		}
		if it.Quote != nil && !it.Quote.Recalled && strings.TrimSpace(it.Quote.Text) != "" {
			qSender := strings.TrimSpace(it.Quote.SenderName)
			if qSender == "" {
				qSender = it.Quote.SenderID
			}
			if qSender != "" {
				parts = append(parts, fmt.Sprintf("[引用 %s：%s]", qSender, it.Quote.Text))
			} else {
				parts = append(parts, fmt.Sprintf("[引用：%s]", it.Quote.Text))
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
						parts = append(parts, fmt.Sprintf("[图片：%s]", att.LocalPath))
					}
				} else if att.DownloadErr != "" {
					parts = append(parts, "[图片下载失败]")
				}
			} else if att.Kind == channel.KindFile {
				if att.LocalPath != "" {
					parts = append(parts, fmt.Sprintf("[文件：%s]", att.LocalPath))
				} else {
					parts = append(parts, "[文件下载失败]")
				}
			}
		}
		if len(parts) > 0 {
			line := strings.Join(parts, " ")
			if batch.IsGroup && senderLabel != "" {
				lines = append(lines, fmt.Sprintf("%s: %s", senderLabel, line))
			} else {
				lines = append(lines, line)
			}
		}
	}

	return strings.Join(lines, "\n"), images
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
