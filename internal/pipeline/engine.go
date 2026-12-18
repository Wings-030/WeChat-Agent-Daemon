package pipeline

import (
	"context"
	"encoding/json"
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
// per-chat serialization, runtime turns, humanization, and Shadow interception.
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
	wg     sync.WaitGroup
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

// IsShadowChat reports whether Shadow mode intercepts outbound sends for chatID.
func (e *Engine) IsShadowChat(chatID string) bool {
	cfg := e.cfgFn()
	if cfg == nil {
		return false
	}
	if cfg.Shadow.Enabled {
		return true
	}
	return containsTrimmed(cfg.Shadow.ChatIDs, chatID)
}

// ProactiveRequest configures a manual WebUI-triggered proactive turn.
type ProactiveRequest struct {
	Channel      string `json:"channel"`
	ChatID       string `json:"chatId"`
	Prompt       string `json:"prompt"`
	BypassShadow bool   `json:"bypassShadow"`
}

// ProactiveResult summarizes the outcome of a manual proactive turn.
type ProactiveResult struct {
	SessionID         string   `json:"sessionId"`
	DraftReply        string   `json:"draftReply"`
	Bubbles           []string `json:"bubbles"`
	Skipped           bool     `json:"skipped"`
	ShadowIntercepted bool     `json:"shadowIntercepted"`
	LatencyMS         int64    `json:"latencyMs"`
}

// TriggerProactive executes a single manual proactive generation turn from WebUI
// for the target channel and chat, applying humanization and Shadow rules.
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

	var mcpServers []runtime.MCPServerSpec
	if e.mcpSrv != nil {
		caps := mcp.DefaultP0Capabilities()
		if e.channels != nil {
			if _, ok := e.channels.Get(chName); ok {
				caps = e.channels.Capabilities(chName)
			}
		}
		tok, mcpURL, err := e.mcpSrv.RegisterSession(mcp.SessionBinding{
			Channel:         chName,
			ChatID:          chatID,
			SenderID:        "webui_admin",
			Profile:         profile,
			MediaSandboxDir: sandboxDir,
			Capabilities:    caps,
		})
		if err == nil {
			defer e.mcpSrv.UnregisterSession(tok)
			mcpServers = append(mcpServers, runtime.MCPServerSpec{
				Name: "wxagd",
				URL:  mcpURL,
			})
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
		MCPServers:      mcpServers,
	}

	res, err := e.rt.RunTurn(ctx, spec, runtime.PromptInput{
		Text:          "[管理员手动主动发言指令]\n" + prompt,
		MemoryContext: memCtx,
	}, nil)
	if err != nil {
		return ProactiveResult{}, err
	}

	humanized := Humanize(res.Text, cfg.Pipeline, profile, e.randFloat)
	latencyMS := time.Since(start).Milliseconds()

	if !req.BypassShadow && e.IsShadowChat(chatID) {
		if e.store != nil {
			bubblesJSON, _ := json.Marshal(humanized.Bubbles)
			toolsJSON, _ := json.Marshal(res.ToolCalls)
			_, _ = e.store.RecordShadow(ctx, store.ShadowRecord{
				Channel:       chName,
				ChatID:        chatID,
				SenderID:      "webui_admin",
				TriggerReason: "proactive_manual",
				InputSummary:  truncateRunes(prompt, 500),
				DraftReply:    res.Text,
				BubblesJSON:   string(bubblesJSON),
				ToolCallsJSON: string(toolsJSON),
				LatencyMS:     latencyMS,
				Skipped:       humanized.Skipped,
			})
		}
		return ProactiveResult{
			SessionID:         res.SessionID,
			DraftReply:        res.Text,
			Bubbles:           humanized.Bubbles,
			Skipped:           humanized.Skipped,
			ShadowIntercepted: true,
			LatencyMS:         latencyMS,
		}, nil
	}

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
		SessionID:  res.SessionID,
		DraftReply: res.Text,
		Bubbles:    humanized.Bubbles,
		Skipped:    humanized.Skipped,
		LatencyMS:  latencyMS,
	}, nil
}

// Close cancels pending debounce batches and waits for active turns to exit.
func (e *Engine) Close() {
	e.debouncer.Close()
	e.cancel()
	e.wg.Wait()
}

// HandleEvent processes a single normalized InboundEvent from any Channel adapter.
func (e *Engine) HandleEvent(ctx context.Context, ev channel.InboundEvent) {
	switch ev.Type {
	case channel.EventConnection:
		e.logger.Info("channel connection event",
			"channel", ev.Channel, "state", ev.ConnectionState)
		return

	case channel.EventRecalled:
		e.debouncer.Recall(ev.Channel, ev.ChatID, ev.MessageID)
		if e.store != nil && ev.MessageID != "" {
			if _, err := e.store.MarkChatLogRecalled(ctx, ev.Channel, ev.ChatID, ev.MessageID); err != nil {
				e.logger.Warn("mark recalled chat log failed", "error", err)
			}
		}
		return

	case channel.EventMessage:
		e.handleInboundMessage(ctx, ev)
	}
}

func (e *Engine) handleInboundMessage(ctx context.Context, ev channel.InboundEvent) {
	if ev.IsFromSelf {
		return
	}
	cfg := e.cfgFn()

	// 1. Persistent idempotent deduplication.
	if e.store != nil && ev.EventID != "" {
		ttl := cfg.Channels.Native.EventWindow.Std()
		if ttl <= 0 {
			ttl = 24 * time.Hour
		}
		claimed, err := e.store.ClaimInbound(ctx, ev.Channel, ev.EventID, ev.ChatID, ttl)
		if err != nil {
			e.logger.Error("dedupe claim failed", "channel", ev.Channel, "event_id", ev.EventID, "error", err)
			return
		}
		if !claimed {
			return
		}
	}

	// 2. Pre-debounce STT transcription for voice messages (non-blocking fallback).
	ev = e.transcribeVoiceIfNeeded(ctx, ev)

	// 3. Persist inbound chat log for cold-start recovery and group incremental context.
	if e.store != nil {
		content := strings.TrimSpace(ev.Text)
		if content == "" && len(ev.Attachments) > 0 {
			content = fmt.Sprintf("[%s]", ev.Attachments[0].Kind)
		}
		if content != "" {
			_, _ = e.store.AppendChatLog(ctx, store.ChatLog{
				Channel:    ev.Channel,
				ChatID:     ev.ChatID,
				MessageID:  ev.MessageID,
				SenderID:   ev.SenderID,
				SenderName: ev.SenderName,
				Direction:  "incoming",
				MsgType:    string(ev.Kind),
				Content:    content,
				OccurredAt: ev.OccurredAt,
			})
		}
	}

	profile := runtime.DetermineProfile(cfg.Admins, ev.Channel, ev.SenderID, ev.IsGroup)

	// 4. Local direct commands bypass CLI, debounce, and (for admin /resume & /status) pause.
	if cmd, ok := parseLocalCommand(ev); ok {
		// In DMs, enforce admission (non-whitelisted strangers get silent drop).
		if !ev.IsGroup && profile != runtime.ProfileAdminPrivate {
			adm := e.acl.CheckAdmission(cfg, ev, profile)
			if !adm.Allowed {
				return
			}
		}
		reply := e.executeLocalCommand(ctx, ev, profile, cmd)
		if reply != "" {
			e.deliverControlReply(ctx, ev, cmd.Name, reply)
		}
		return
	}

	if e.IsPaused() {
		return
	}

	// 5. Admission & trigger rules (DM whitelist / group wake / probability).
	trig := e.acl.CheckAdmission(cfg, ev, profile)
	if !trig.Allowed {
		return
	}

	// 6. Rate limiting.
	if !e.acl.CheckRateLimit(cfg, ev, profile) {
		e.logger.Warn("chat rate limit exceeded", "channel", ev.Channel, "chat_id", ev.ChatID)
		return
	}

	// 7. Pure time-window debounce coalescing.
	item := DebouncedItem{
		MessageID:   ev.MessageID,
		Text:        trig.CleanText,
		Quote:       ev.Quote,
		Attachments: ev.Attachments,
		OccurredAt:  ev.OccurredAt,
	}
	meta := DebouncedBatch{
		Channel:       ev.Channel,
		ChatID:        ev.ChatID,
		SenderID:      ev.SenderID,
		SenderName:    ev.SenderName,
		IsGroup:       ev.IsGroup,
		Profile:       profile,
		TriggerReason: trig.Reason,
	}
	e.debouncer.Add(meta, item, cfg.Pipeline.DebounceWindow.Std(), func(batch DebouncedBatch) {
		e.wg.Add(1)
		defer e.wg.Done()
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

func (e *Engine) deliverControlReply(ctx context.Context, ev channel.InboundEvent, cmdName, reply string) {
	if e.IsShadowChat(ev.ChatID) {
		if e.store != nil {
			bubblesJSON, _ := json.Marshal([]string{reply})
			_, _ = e.store.RecordShadow(ctx, store.ShadowRecord{
				Channel:       ev.Channel,
				ChatID:        ev.ChatID,
				SenderID:      ev.SenderID,
				TriggerReason: "command:" + cmdName,
				InputSummary:  ev.Text,
				DraftReply:    reply,
				BubblesJSON:   string(bubblesJSON),
				ToolCallsJSON: "[]",
			})
		}
		return
	}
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
	if ctx.Err() != nil || e.rt == nil {
		return
	}
	if e.IsPaused() {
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

	start := time.Now()
	cfg := e.cfgFn()

	userText, images := assembleBatchInput(batch)
	if strings.TrimSpace(userText) == "" && len(images) == 0 {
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

	var mcpServers []runtime.MCPServerSpec
	if e.mcpSrv != nil {
		caps := mcp.DefaultP0Capabilities()
		if e.channels != nil {
			if _, ok := e.channels.Get(batch.Channel); ok {
				caps = e.channels.Capabilities(batch.Channel)
			}
		}
		tok, mcpURL, err := e.mcpSrv.RegisterSession(mcp.SessionBinding{
			Channel:         batch.Channel,
			ChatID:          batch.ChatID,
			SenderID:        batch.SenderID,
			Profile:         batch.Profile,
			MediaSandboxDir: sandboxDir,
			Capabilities:    caps,
		})
		if err == nil {
			defer e.mcpSrv.UnregisterSession(tok)
			mcpServers = append(mcpServers, runtime.MCPServerSpec{
				Name: "wxagd",
				URL:  mcpURL,
			})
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
		MCPServers:      mcpServers,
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

	// Shadow mode intercepts ALL outbound sends and records full inspection details.
	if e.IsShadowChat(batch.ChatID) {
		if e.store != nil {
			bubblesJSON, _ := json.Marshal(humanized.Bubbles)
			toolsJSON, _ := json.Marshal(res.ToolCalls)
			_, _ = e.store.RecordShadow(ctx, store.ShadowRecord{
				Channel:       batch.Channel,
				ChatID:        batch.ChatID,
				SenderID:      batch.SenderID,
				TriggerReason: batch.TriggerReason,
				InputSummary:  truncateRunes(userText, 500),
				DraftReply:    res.Text,
				BubblesJSON:   string(bubblesJSON),
				ToolCallsJSON: string(toolsJSON),
				LatencyMS:     time.Since(start).Milliseconds(),
				Skipped:       humanized.Skipped,
			})
		}
		return
	}

	if humanized.Skipped || e.IsPaused() {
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

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
