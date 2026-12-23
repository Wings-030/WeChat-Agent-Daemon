package pipeline

import (
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	prompts "wechat-agent-daemon/internal/prompt"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/sticker"
	"wechat-agent-daemon/internal/store"
)

type stickerSource interface {
	CheckSticker(context.Context, string, mcp.SendStickerRequest) error
}

// delivery belongs to one RunTurn. Only the engine can drain queued stickers.
type delivery struct {
	mu                    sync.Mutex
	e                     *Engine
	ch                    channel.Channel
	account, chat, sender string
	valid                 func() bool
	group                 mcp.TextSender
	closed, wrote         bool
	replayFinal           bool
	scheduled             bool
	sentElsewhere         atomic.Bool
	failed                error
	stickers              []mcp.SendStickerRequest
	modes                 map[string]string
	allowTargets          bool
	turnNotes             string
}

func (e *Engine) newDelivery(ctx context.Context, spec *runtime.SessionSpec, account string, valid func() bool, hooks *mcp.TurnHooks) *delivery {
	d := &delivery{e: e, account: account, chat: spec.ChatID, sender: spec.SenderID, valid: valid, group: hooks.Text, replayFinal: spec.Ephemeral, scheduled: spec.Purpose == "scheduled"}
	if e.channels != nil {
		d.ch, _ = e.channels.Get(spec.Channel)
	}
	hooks.OnSent = d.rememberReplayable
	hooks.OnDelivery = func(err error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if !d.closed {
			d.recordDelivery(err)
		}
	}
	if spec.Channel == "native" && d.ch != nil {
		hooks.SendText = d.toolText
		if _, ok := d.ch.(stickerSource); ok && e.store != nil {
			spec.SystemPrompt = prompts.Join(spec.SystemPrompt, prompts.Text("stickers"))
			d.turnNotes = prompts.StickersUnavailable
			d.modes = make(map[string]string)
			d.allowTargets = spec.IsNativeAdmin()
			if d.allowTargets {
				hooks.Queue = d.queue
				hooks.React = d.react
			}
			p, _, err := e.store.StickerPolicy(ctx, account, d.chat)
			if err == nil && *p.Enabled {
				d.modes[d.chat] = p.Mode
				hooks.Queue = d.queue
				if p.Mode != "exact" {
					hooks.React = d.react
				}
				if e.cfgFn != nil {
					spec.SystemPrompt = prompts.Join(spec.SystemPrompt, e.cfgFn().Prompts.Sticker)
				}
				d.turnNotes = e.stickerNotes(ctx, account, d.chat, p)
			}
		}
	}
	return d
}

func (e *Engine) stickerNotes(ctx context.Context, account, chat string, p store.StickerPolicy) string {
	var available []string
	if p.Mode == "category" || *p.Cooldown > 0 {
		recent, cooling, err := e.store.RecentStickers(ctx, account, chat, p)
		if err != nil || cooling {
			return prompts.StickersUnavailable
		}
		if p.Mode == "category" {
			items, err := e.store.Saved(ctx, account)
			if err != nil {
				return prompts.StickersUnavailable
			}
			available = availableCategories(items, p, recent)
		}
	}
	return prompts.StickerGuidance(p.Mode, p.Tendency, *p.Limit, available)
}

func availableCategories(items []store.Sticker, p store.StickerPolicy, recent map[string]bool) []string {
	counts := map[string]int{}
	for _, x := range items {
		if allowedSticker(x, p) && !recent[x.ID] {
			counts[x.Category]++
		}
	}
	var out []string
	for _, label := range sticker.Categories() {
		if n := counts[label]; n > 0 {
			out = append(out, fmt.Sprintf("%s (%d)", label, n))
		}
	}
	return out
}

// Keep credential protection independent of the sender's tool permissions.
// Ordinary technical discussion (e.g. password rotation) is allowed.
func (d *delivery) outboundText(chat, text string) string {
	if strings.HasSuffix(chat, "@chatroom") {
		return logging.NewSecretRegistry(d.e.cfgFn().Secrets()...).Redact(text)
	}
	return text
}

// Only record confirmed sends. A history failure must never cause a resend.
func (e *Engine) rememberOutgoing(account, ch, chat, id, kind, body string) {
	if e.store == nil || chat == "" {
		return
	}
	if body == "" {
		body = prompts.Attachment(kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := e.store.AppendChatLog(ctx, store.ChatLog{AccountID: account, Channel: ch, ChatID: chat, MessageID: id, SenderID: "assistant", SenderName: prompts.Assistant, Direction: "outgoing", MsgType: kind, Content: body})
	if err != nil {
		e.store.RecordIncident(store.Incident{Feature: "pipeline", Category: "pipeline", Stage: "history", Reason: "outgoing_history_failed", Source: "wxagd", Outcome: "sent"})
	}
}

func (d *delivery) rememberReplayable(chat, kind, body string, res mcp.SendResult) {
	if d.ch == nil {
		return
	}
	if d.scheduled && chat != d.chat {
		// A confirmed task send counts even when the scheduling chat stays silent.
		// MCP media callbacks can run outside d.mu. Keep d.wrote chat-local.
		d.sentElsewhere.Store(true)
	}
	// A nonempty ID lets the recipient's chat cursor pick up sends outside
	// its own model response, even when the channel returns no message ID.
	id := res.MessageID
	if id == "" {
		id = "outgoing:" + cryptorand.Text()
	}
	d.e.rememberOutgoing(d.account, d.ch.Name(), chat, id, kind, body)
}

func (d *delivery) toolText(ctx context.Context, r mcp.SendTextRequest) (mcp.SendResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed != nil || !d.valid() || ctx.Err() != nil || d.e.IsPaused() {
		return mcp.SendResult{}, context.Canceled
	}
	var res mcp.SendResult
	var err error
	r.Text = d.outboundText(r.ChatID, r.Text)
	if d.group != nil && r.ChatID == d.chat {
		res, err = d.group(ctx, r.Text)
	} else {
		res, err = d.ch.SendText(ctx, r)
	}
	if err == nil {
		err = res.Check()
	}
	if err == nil && res.Status != "skipped" {
		d.rememberReplayable(r.ChatID, "text", r.Text, res)
	}
	if r.ChatID == d.chat && res.Status != "skipped" {
		d.recordDelivery(err)
	}
	return res, err
}

// Caller holds d.mu. A later success cannot clear an ambiguous outcome.
func (d *delivery) recordDelivery(err error) {
	if err != nil {
		d.failed = err
	} else {
		d.wrote = true
	}
}

func stickerKey(r mcp.SendStickerRequest) string {
	if r.SourceKind == "prepared" {
		return "prepared:" + r.PreparedID
	}
	return r.StickerID
}

func (d *delivery) check(ctx context.Context, r mcp.SendStickerRequest, index int) error {
	if ctx.Err() != nil || !d.valid() || d.e.IsPaused() || r.ChatID == "" || (r.ChatID != d.chat && !d.allowTargets) {
		return context.Canceled
	}
	src, ok := d.ch.(stickerSource)
	if !ok {
		return context.Canceled
	}
	if err := src.CheckSticker(ctx, d.account, r); err != nil {
		if d.e.logger != nil {
			d.e.logger.Warn("sticker source verification failed", "source", r.SourceKind)
		}
		return &mcp.GatewayError{Code: "sticker_source_unavailable"}
	}
	p, _, err := d.e.store.StickerPolicy(ctx, d.account, r.ChatID)
	if err != nil || !*p.Enabled || (d.modes[r.ChatID] != "" && p.Mode != d.modes[r.ChatID]) {
		return &mcp.GatewayError{Code: "permission_denied"}
	}
	d.modes[r.ChatID] = p.Mode
	recent, cooling, err := d.e.store.RecentStickers(ctx, d.account, r.ChatID, p)
	count := 0
	for _, prior := range d.stickers[:index] {
		if prior.ChatID == r.ChatID {
			count++
			if *p.Recent > 0 && stickerKey(prior) == stickerKey(r) {
				return &mcp.GatewayError{Code: "rate_limited"}
			}
		}
	}
	if err != nil || count >= *p.Limit || cooling || recent[stickerKey(r)] || count > 0 && *p.Cooldown > 0 {
		return &mcp.GatewayError{Code: "rate_limited"}
	}
	if r.SourceKind == "saved" {
		item, err := d.e.store.SavedSticker(ctx, d.account, r.StickerID)
		if err != nil || !allowedSticker(item, p) {
			return &mcp.GatewayError{Code: "permission_denied"}
		}
	} else if len(*p.Categories) > 0 {
		return &mcp.GatewayError{Code: "permission_denied"}
	}
	live, _ := d.e.channels.Get("native")
	if live != d.ch || ctx.Err() != nil || !d.valid() || d.e.IsPaused() {
		return context.Canceled
	}
	return nil
}

func (d *delivery) queue(ctx context.Context, r mcp.SendStickerRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed != nil || ctx.Err() != nil {
		return &mcp.GatewayError{Code: "rate_limited"}
	}
	if err := d.check(ctx, r, len(d.stickers)); err != nil {
		return err
	}
	d.stickers = append(d.stickers, r)
	return nil
}

func (d *delivery) seal() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
}

func waitDelivery(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (d *delivery) sendSticker(ctx context.Context, r mcp.SendStickerRequest, index int) (err error) {
	audit := store.AuditLog{Channel: "native", ChatID: r.ChatID, SenderID: d.sender, ToolName: "sticker_delivery", Decision: "denied", Reason: "unavailable"}
	defer func() { _, _ = d.e.store.RecordAudit(context.WithoutCancel(ctx), audit) }()
	if err = d.check(ctx, r, index); err != nil {
		return err
	}
	res, err := d.ch.SendSticker(ctx, r)
	if err == nil {
		err = res.Check()
	}
	if err != nil {
		audit.Decision, audit.Reason = "error", "unknown"
		if res.Status == "failed" || res.Status == "cancelled" {
			audit.Reason = "failed"
		}
		return err
	}
	if res.Status == "skipped" {
		audit.Decision, audit.Reason = "allowed", "skipped"
		return nil
	}
	d.rememberReplayable(r.ChatID, "sticker", prompts.Sticker, res)
	audit.Decision, audit.Reason = "allowed", "accepted"
	if r.ChatID == d.chat {
		d.wrote = true
	}
	return d.e.store.RecordSticker(context.WithoutCancel(ctx), d.account, r.ChatID, stickerKey(r))
}

func (d *delivery) finish(ctx context.Context, res runtime.TurnResult, cfg config.PipelineConfig, admin bool) (HumanizedOutput, error) {
	d.seal()
	res.Text = d.outboundText(d.chat, res.Text)
	out := Humanize(res.Text, cfg, admin, d.e.randFloat)
	if res.StopReason != "" && res.StopReason != "end_turn" {
		return out, errors.New("incomplete agent turn")
	}
	if d.failed != nil {
		return out, d.failed
	}
	if out.Skipped && !out.Empty {
		for _, queued := range d.stickers {
			_, _ = d.e.store.RecordAudit(context.WithoutCancel(ctx), store.AuditLog{Channel: "native", ChatID: queued.ChatID, SenderID: d.sender, ToolName: "sticker_delivery", Decision: "skipped", Reason: "final_skip"})
		}
		d.stickers = nil
		out.Skipped = !d.wrote && !d.sentElsewhere.Load()
		return out, nil
	}
	if !d.valid() || ctx.Err() != nil || d.ch == nil {
		return out, context.Canceled
	}
	for i, bubble := range out.Bubbles {
		if err := waitDelivery(ctx, out.Delays[i]); err != nil {
			return out, err
		}
		if !d.valid() {
			return out, context.Canceled
		}
		var err error
		var sent mcp.SendResult
		if d.group != nil {
			sent, err = d.group(ctx, bubble)
		} else {
			sent, err = d.ch.SendText(ctx, mcp.SendTextRequest{ChatID: d.chat, Text: bubble})
			if err == nil {
				err = sent.Check()
			}
		}
		if err != nil {
			return out, err
		}
		if sent.Status == "skipped" {
			continue
		}
		d.wrote = true
		if d.replayFinal {
			d.rememberReplayable(d.chat, "text", bubble, sent)
		} else {
			d.e.rememberOutgoing(d.account, d.ch.Name(), d.chat, "", "text", bubble)
		}
	}
	for i, r := range d.stickers {
		if d.wrote {
			if err := waitDelivery(ctx, computeLogDelay(3, cfg, rand.Float64())); err != nil {
				return out, err
			}
		}
		if err := d.sendSticker(ctx, r, i); err != nil {
			return out, err
		}
	}
	out.Skipped = !d.wrote && !d.sentElsewhere.Load()
	return out, nil
}
