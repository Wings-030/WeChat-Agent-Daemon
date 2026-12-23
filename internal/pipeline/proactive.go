package pipeline

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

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

// TriggerProactive handles manual and scheduled turns.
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
	isGroup, admin := proactiveTarget(cfg, chName, chatID)
	// The destination controls audience and formatting. The current task owner
	// controls execution, without impersonating a live WeChat speaker.
	executionAdmin := admin
	if task := req.scheduled; task != nil {
		executionAdmin = runtime.IsAdmin(cfg.Admins, chName, task.Owner, false)
	}
	account, enabled := channelAccount(cfg, chName)
	valid := func() bool {
		current := e.cfgFn()
		if task := req.scheduled; task != nil {
			if runtime.IsAdmin(current.Admins, chName, task.Owner, false) != executionAdmin ||
				!e.taskAllowed(current, task.Target) || !e.store.TaskExists(ctx, task.ID) {
				return false
			}
		}
		if VerifiedPair(current) != VerifiedPair(cfg) {
			return false
		}
		id, ok := channelAccount(current, chName)
		_, currentAdmin := proactiveTarget(current, chName, chatID)
		return enabled && ok && id == account && binding.Err() == nil && ctx.Err() == nil &&
			currentAdmin == admin && (chName != "weixinoc" || admin)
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
			spec := runtime.SessionSpec{
				AccountID:       account,
				TurnPermissions: runtime.ProactivePermissions(chName, admin, true),
				TraceID:         trace,
				ChatID:          chatID,
				Audience:        &aud,
				ModelID:         model,
				SystemPrompt:    draftSystem(cfg),
			}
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
		AccountID:       account,
		TurnPermissions: runtime.ProactivePermissions(chName, executionAdmin, false),
		Audience:        &aud,
		ChatID:          chatID,
		ModelID:         model,
		SystemPrompt:    e.chatSystem(cfg, chName, executionAdmin, aud.Group),
		MediaSandboxDir: sandboxDir,
	}
	spec.TraceID = trace
	spec.Purpose = "proactive"
	if req.scheduled != nil {
		spec.Purpose = "scheduled"
		spec.Ephemeral = true
		spec.TaskID = req.scheduled.ID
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
