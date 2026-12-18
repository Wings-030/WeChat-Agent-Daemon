package pipeline

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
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
}

func (e *Engine) newDelivery(spec *runtime.SessionSpec, account string, valid func() bool, hooks *mcp.TurnHooks) *delivery {
	d := &delivery{e: e, account: account, chat: spec.ChatID, sender: spec.SenderID, valid: valid, group: hooks.Text}
	if e.channels != nil {
		d.ch, _ = e.channels.Get(spec.Channel)
	}
	if spec.Channel == "native" && d.ch != nil {
		hooks.SendText = d.toolText
		if _, ok := d.ch.(stickerSource); ok && e.store != nil {
			hooks.Queue = d.queue
			hooks.React = d.react
		}
	}
	return d
}

func (d *delivery) toolText(ctx context.Context, r mcp.SendTextRequest) (mcp.SendResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed != nil || !d.valid() || ctx.Err() != nil || d.e.IsPaused() {
		return mcp.SendResult{}, context.Canceled
	}
	var res mcp.SendResult
	var err error
	if d.group != nil {
		res, err = d.group(ctx, r.Text)
	} else {
		res, err = d.ch.SendText(ctx, r)
	}
	if err == nil {
		err = res.Check()
	}
	if r.ChatID == d.chat {
		if err != nil {
			d.failed = err
		} else {
			d.wrote = true
		}
	}
	return res, err
}

func (d *delivery) check(ctx context.Context, r mcp.SendStickerRequest) error {
	if ctx.Err() != nil || !d.valid() || d.e.IsPaused() || r.ChatID != d.chat {
		return context.Canceled
	}
	src, ok := d.ch.(stickerSource)
	if !ok {
		return context.Canceled
	}
	if err := src.CheckSticker(ctx, d.account, r); err != nil {
		return err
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
	if d.closed || d.failed != nil || len(d.stickers) >= 1 {
		return &mcp.GatewayError{Code: "rate_limited"}
	}
	if err := d.check(ctx, r); err != nil {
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

func (d *delivery) sendSticker(ctx context.Context, r mcp.SendStickerRequest) (err error) {
	audit := store.AuditLog{Channel: "native", ChatID: d.chat, SenderID: d.sender, ToolName: "sticker_delivery", Decision: "denied", Reason: "unavailable"}
	defer func() { _, _ = d.e.store.RecordAudit(context.WithoutCancel(ctx), audit) }()
	if err = d.check(ctx, r); err != nil {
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
	return nil
}

func (d *delivery) finish(ctx context.Context, res runtime.TurnResult, cfg config.PipelineConfig, profile runtime.Profile) (HumanizedOutput, error) {
	d.seal()
	out := Humanize(res.Text, cfg, profile, d.e.randFloat)
	if res.StopReason != "" && res.StopReason != "end_turn" {
		return out, errors.New("incomplete agent turn")
	}
	if d.failed != nil {
		return out, d.failed
	}
	if out.Skipped && !out.Empty {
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
	for _, r := range d.stickers {
		if d.wrote {
			if err := waitDelivery(ctx, computeLogDelay(3, cfg, rand.Float64())); err != nil {
				return out, err
			}
		}
		if err := d.sendSticker(ctx, r); err != nil {
			return out, err
		}
	}
	out.Skipped = !d.wrote
	return out, nil
}
