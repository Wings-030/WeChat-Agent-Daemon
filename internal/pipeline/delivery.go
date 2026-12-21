package pipeline

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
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
	failed                error
	stickers              []mcp.SendStickerRequest
	mode                  string
	turnNotes             string
}

func (e *Engine) newDelivery(ctx context.Context, spec *runtime.SessionSpec, account string, valid func() bool, hooks *mcp.TurnHooks) *delivery {
	d := &delivery{e: e, account: account, chat: spec.ChatID, sender: spec.SenderID, valid: valid, group: hooks.Text}
	if e.channels != nil {
		d.ch, _ = e.channels.Get(spec.Channel)
	}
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
			p, _, err := e.store.StickerPolicy(ctx, account, d.chat)
			if err == nil && *p.Enabled {
				d.mode = p.Mode
				hooks.Queue = d.queue
				if p.Mode != "exact" {
					hooks.React = d.react
				}
				d.turnNotes = fmt.Sprintf("You may decide whether to use sticker tools this turn. Tendency: %s; mode: %s; max: %d. Pass only a brief emotion or scene, never chat text. queued means sent after text. For a sticker-only reply, leave the final text empty; [SKIP] cancels stickers.", p.Tendency, p.Mode, *p.Limit)
			}
		}
	}
	return d
}

// Keep credential protection independent of the sender's tool permissions.
// Ordinary technical discussion (e.g. password rotation) is allowed.
func (d *delivery) outboundText(chat, text string) string {
	if strings.HasSuffix(chat, "@chatroom") {
		return logging.NewSecretRegistry(d.e.cfgFn().Secrets()...).Redact(text)
	}
	return text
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
	if ctx.Err() != nil || !d.valid() || d.e.IsPaused() || r.ChatID != d.chat {
		return context.Canceled
	}
	src, ok := d.ch.(stickerSource)
	if !ok {
		return context.Canceled
	}
	if err := src.CheckSticker(ctx, d.account, r); err != nil {
		return &mcp.GatewayError{Code: "not_found"}
	}
	p, _, err := d.e.store.StickerPolicy(ctx, d.account, d.chat)
	if err != nil || !*p.Enabled || p.Mode != d.mode {
		return &mcp.GatewayError{Code: "permission_denied"}
	}
	recent, cooling, err := d.e.store.RecentStickers(ctx, d.account, d.chat, p)
	if err != nil || index >= *p.Limit || cooling || recent[stickerKey(r)] || index > 0 && *p.Cooldown > 0 {
		return &mcp.GatewayError{Code: "rate_limited"}
	}
	if *p.Recent > 0 {
		for _, prior := range d.stickers[:index] {
			if stickerKey(prior) == stickerKey(r) {
				return &mcp.GatewayError{Code: "rate_limited"}
			}
		}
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
	audit := store.AuditLog{Channel: "native", ChatID: d.chat, SenderID: d.sender, ToolName: "sticker_delivery", Decision: "denied", Reason: "unavailable"}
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
	audit.Decision, audit.Reason = "allowed", "accepted"
	d.wrote = true
	return d.e.store.RecordSticker(context.WithoutCancel(ctx), d.account, d.chat, stickerKey(r))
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
		d.stickers = nil
		out.Skipped = !d.wrote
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
		if d.group != nil {
			_, err = d.group(ctx, bubble)
		} else {
			err = sendText(ctx, d.ch, mcp.SendTextRequest{ChatID: d.chat, Text: bubble})
		}
		if err != nil {
			return out, err
		}
		d.wrote = true
		if d.e.store != nil {
			_, _ = d.e.store.AppendChatLog(ctx, store.ChatLog{AccountID: d.account, Channel: d.ch.Name(), ChatID: d.chat, SenderID: "assistant", SenderName: "Assistant", Direction: "outgoing", MsgType: "text", Content: bubble, OccurredAt: time.Now().UTC()})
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
	out.Skipped = !d.wrote
	return out, nil
}
