package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	cfgFn     func() *config.Config
	store     *store.Store
	memory    *memory.Store
	rt        runtime.AgentRuntime
	mcpSrv    *mcp.Server
	channels  *channel.Registry
	sandbox   *media.Sandbox
	logger    *slog.Logger
	acl       *ACL
	debouncer *Debouncer
	randFloat func() float64

	sttMu sync.RWMutex
	stt   media.Transcriber

	paused atomic.Bool

	sem chan struct{}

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
		cfgFn:     opts.Config,
		store:     opts.Store,
		memory:    opts.Memory,
		rt:        opts.Runtime,
		mcpSrv:    opts.MCP,
		channels:  opts.Channels,
		sandbox:   opts.Sandbox,
		logger:    logger,
		acl:       NewACL(),
		debouncer: NewDebouncer(),
		randFloat: opts.RandFloat,
		stt:       opts.STT,
		sem:       make(chan struct{}, concurrency),
		chatLocks: make(map[string]*sync.Mutex),
		ctx:       ctx,
		cancel:    cancel,
	}
	if cfg != nil && cfg.Daemon.Paused {
		e.paused.Store(true)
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

func (e *Engine) bindTools(spec *runtime.SessionSpec) {
	if e.mcpSrv == nil {
		return
	}
	caps := mcp.DefaultP0Capabilities()
	if e.channels != nil {
		caps = e.channels.Capabilities(spec.Channel)
	}
	spec.BindMCP = e.mcpSrv.BindTurn(mcp.SessionBinding{
		Channel: spec.Channel, ChatID: spec.ChatID, SenderID: spec.SenderID,
		Profile: spec.Profile, MediaSandboxDir: spec.MediaSandboxDir, Capabilities: caps,
	})
}

// ProactiveRequest configures a manual WebUI-triggered proactive turn.
type ProactiveRequest struct {
	Channel string `json:"channel"`
	ChatID  string `json:"chatId"`
	Prompt  string `json:"prompt"`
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
	if e.rt == nil {
		return ProactiveResult{}, fmt.Errorf("pipeline: runtime is not configured")
	}
	chName := strings.TrimSpace(req.Channel)
	chatID := strings.TrimSpace(req.ChatID)
	prompt := strings.TrimSpace(req.Prompt)
	if chName == "" || chatID == "" || prompt == "" {
		return ProactiveResult{}, fmt.Errorf("pipeline: channel, chatId, and prompt are required")
	}

	select {
	case e.sem <- struct{}{}:
		defer func() { <-e.sem }()
	case <-ctx.Done():
		return ProactiveResult{}, ctx.Err()
	}

	chatLock := e.lockForChat(chName, chatID)
	chatLock.Lock()
	defer chatLock.Unlock()

	start := time.Now()
	cfg := e.cfgFn()
	isGroup := strings.HasSuffix(chatID, "@chatroom")
	profile := runtime.DetermineProfile(cfg.Admins, chName, chatID, isGroup)
	if chName == "weixinoc" && profile != runtime.ProfileAdminPrivate {
		return ProactiveResult{}, fmt.Errorf("weixin_oc 仅支持向扫码绑定的管理员私聊发言")
	}

	var (
		memProfile memory.Profile
		memCtx     string
	)
	if e.memory != nil {
		if p, err := e.memory.GetProfile(ctx); err == nil {
			memProfile = p
		}
		access := memory.PublicChatAccess(chatID)
		if profile == runtime.ProfileAdminPrivate {
			access = memory.AdminPrivateAccess(chatID)
		}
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
		Channel:         chName,
		ChatID:          chatID,
		SenderID:        "webui_admin",
		Profile:         profile,
		ModelID:         cfg.Runtime.Agy.DefaultModel,
		SystemPrompt:    runtime.BuildSystemPrompt(cfg.Persona.SystemPrompt, memProfile, profile),
		MediaSandboxDir: sandboxDir,
	}
	e.bindTools(&spec)

	res, err := e.rt.RunTurn(ctx, spec, runtime.PromptInput{
		Text:          "[管理员手动主动发言指令]\n" + prompt,
		MemoryContext: memCtx,
	}, nil)
	if err != nil {
		return ProactiveResult{}, err
	}

	humanized := Humanize(res.Text, cfg.Pipeline, profile, e.randFloat)
	latencyMS := time.Since(start).Milliseconds()

	if !humanized.Skipped {
		if e.channels == nil {
			return ProactiveResult{}, fmt.Errorf("pipeline: channel registry unavailable")
		}
		ch, ok := e.channels.Get(chName)
		if !ok {
			return ProactiveResult{}, fmt.Errorf("pipeline: channel %q is not enabled", chName)
		}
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
			if _, sendErr := ch.SendText(ctx, mcp.SendTextRequest{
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
	if ev.IsFromSelf {
		return
	}
	cfg := e.cfgFn()
	ids := []int64{ev.ReceiptID}
	profile := runtime.DetermineProfile(cfg.Admins, ev.Channel, ev.SenderID, ev.IsGroup)
	if ev.Channel == "weixinoc" && (profile != runtime.ProfileAdminPrivate || ev.ChatID != ev.SenderID || ev.AccountID != cfg.Channels.WeixinOC.BotID) {
		e.finish(ctx, ids)
		return
	}

	if !ev.Logged {
		ev = e.transcribeVoiceIfNeeded(ctx, ev)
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
					Channel: ev.Channel, ChatID: ev.ChatID, MessageID: ev.MessageID, SenderID: ev.SenderID,
					SenderName: ev.SenderName, Direction: "incoming", MsgType: string(ev.Kind), Content: content, OccurredAt: ev.OccurredAt,
				})
			}
			if err != nil {
				e.logger.Error("checkpoint inbound", "error", err)
				return
			}
		}
	}

	// Local direct commands bypass CLI, debounce, and (for admin /resume & /status) pause.
	if cmd, ok := parseLocalCommand(ev); ok {
		// In DMs, enforce admission (non-whitelisted strangers get silent drop).
		if !ev.IsGroup && profile != runtime.ProfileAdminPrivate {
			adm := e.acl.CheckAdmission(cfg, ev, profile)
			if !adm.Allowed {
				e.finish(ctx, ids)
				return
			}
		}
		if err := e.reserve(ctx, ids); err != nil {
			e.logger.Warn("cannot reserve local command", "error", err)
			return
		}
		reply := e.executeLocalCommand(ctx, ev, profile, cmd)
		if reply != "" {
			e.deliverControlReply(ctx, ev, reply)
		}
		e.finish(ctx, ids)
		return
	}

	if e.IsPaused() {
		e.finish(ctx, ids)
		return
	}

	// Admission & trigger rules (DM whitelist / group wake / probability).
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
	item := DebouncedItem{
		ReceiptID:   ev.ReceiptID,
		MessageID:   ev.MessageID,
		Text:        trig.CleanText,
		Quote:       ev.Quote,
		Attachments: ev.Attachments,
		OccurredAt:  ev.OccurredAt,
	}
	meta := DebouncedBatch{
		Channel:    ev.Channel,
		ChatID:     ev.ChatID,
		SenderID:   ev.SenderID,
		SenderName: ev.SenderName,
		IsGroup:    ev.IsGroup,
		Profile:    profile,
	}
	e.debouncer.Add(meta, item, cfg.Pipeline.DebounceWindow.Std(), func(batch DebouncedBatch) {
		e.processBatch(e.ctx, batch)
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
	if _, err := ch.SendText(ctx, mcp.SendTextRequest{
		ChatID: ev.ChatID,
		Text:   reply,
	}); err != nil {
		e.logger.Warn("send local command reply failed", "channel", ev.Channel, "chat_id", ev.ChatID, "error", err)
	}
}

func (e *Engine) processBatch(ctx context.Context, batch DebouncedBatch) {
	var ids []int64
	for _, item := range batch.Items {
		if item.ReceiptID != 0 {
			ids = append(ids, item.ReceiptID)
		}
	}
	if ctx.Err() != nil || e.rt == nil {
		return
	}
	if e.IsPaused() {
		e.finish(ctx, ids)
		return
	}
	// Global concurrency limit.
	select {
	case e.sem <- struct{}{}:
		defer func() { <-e.sem }()
	case <-ctx.Done():
		return
	}

	// Strict per-chat serialization.
	chatLock := e.lockForChat(batch.Channel, batch.ChatID)
	chatLock.Lock()
	defer chatLock.Unlock()

	cfg := e.cfgFn()

	// The owner may have changed while the message waited in the debounce queue.
	if batch.Channel == "weixinoc" && runtime.DetermineProfile(cfg.Admins, batch.Channel, batch.SenderID, batch.IsGroup) != runtime.ProfileAdminPrivate {
		e.finish(ctx, ids)
		return
	}
	userText, images := assembleBatchInput(batch)
	if strings.TrimSpace(userText) == "" && len(images) == 0 {
		e.finish(ctx, ids)
		return
	}

	// Build incremental missed group context since last reply.
	incrementalCtx := ""
	if batch.IsGroup && e.store != nil {
		incrementalCtx = e.buildIncrementalGroupContext(ctx, batch)
	}

	// Retrieve scoped long-term memories (empty string on zero hits).
	var (
		memProfile memory.Profile
		memCtx     string
	)
	if e.memory != nil {
		if p, err := e.memory.GetProfile(ctx); err == nil {
			memProfile = p
		}
		access := memory.PublicChatAccess(batch.ChatID)
		if batch.Profile == runtime.ProfileAdminPrivate {
			access = memory.AdminPrivateAccess(batch.ChatID)
		}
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
		Channel:         batch.Channel,
		ChatID:          batch.ChatID,
		SenderID:        batch.SenderID,
		Profile:         batch.Profile,
		ModelID:         cfg.Runtime.Agy.DefaultModel,
		SystemPrompt:    runtime.BuildSystemPrompt(cfg.Persona.SystemPrompt, memProfile, batch.Profile),
		MediaSandboxDir: sandboxDir,
	}
	e.bindTools(&spec)

	// Agent tools can send messages during RunTurn, before a text reply exists.
	if e.IsPaused() {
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
			if len(kept) > 0 {
				batch.Items = kept
				e.debouncer.Dispatch(batch, func(b DebouncedBatch) { e.processBatch(e.ctx, b) })
			}
		} else {
			e.logger.Error("cannot reserve pending messages", "error", err)
		}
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

	if humanized.Skipped || e.IsPaused() {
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
		if e.IsPaused() {
			return
		}
		if i > 0 && humanized.Delays[i] > 0 {
			_ = ch.SendTyping(ctx, batch.ChatID, true)
			timer := time.NewTimer(humanized.Delays[i])
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if e.IsPaused() {
			return
		}
		if _, sendErr := ch.SendText(ctx, mcp.SendTextRequest{
			ChatID: batch.ChatID,
			Text:   bubble,
		}); sendErr != nil {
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
	e.finish(ctx, ids)
}

func (e *Engine) buildIncrementalGroupContext(ctx context.Context, batch DebouncedBatch) string {
	var since time.Time
	if cs, err := e.store.GetChatSession(ctx, batch.Channel, batch.ChatID); err == nil && !cs.LastReplyAt.IsZero() {
		since = cs.LastReplyAt
	} else {
		since = time.Now().UTC().Add(-30 * time.Minute)
	}

	logs, err := e.store.ListChatLogsSince(ctx, batch.Channel, batch.ChatID, since, 30)
	if err != nil || len(logs) == 0 {
		return ""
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
	return runtime.FormatColdStartHistory(missed)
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
