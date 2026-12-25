package pipeline

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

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
			if err := e.memory.Observe(ctx, i, VerifiedPair(cfg).Resolve(i.ID()), ev.ChatID, alias); err != nil {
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
				content = prompt.Attachment(string(ev.Attachments[0].Kind))
			}
			if content == "" && ev.Kind == channel.KindSticker {
				content = prompt.Sticker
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
		TurnPermissions: runtime.TurnPermissions{Channel: ev.Channel, SenderID: ev.SenderID, Admin: admin},
		AccountID:       ev.AccountID,
		binding:         binding,
		generation:      e.generation(ev.Channel, ev.ChatID, false),
		ChatID:          ev.ChatID,
		SenderName:      ev.SenderName,
		IsGroup:         ev.IsGroup,
	}
	enqueue := func() bool {
		return e.debouncer.Add(meta, item, cfg.Pipeline.DebounceWindow.Std(), func(batch DebouncedBatch) {
			e.processBatch(batch.binding, batch)
		})
	}
	// Only an active mention by this sender can accept unaddressed follow-ups.
	if ev.IsGroup && ev.SenderID != "" && !ev.MentionsSelf {
		switch ev.Kind {
		case channel.KindText, channel.KindImage, channel.KindFile, channel.KindNote:
			item.FollowUp = true
			if enqueue() {
				return
			}
			item.FollowUp = false
		}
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
	item.ProbabilityHit = trig.Reason == "group_probability"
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
	ev.Text = prompt.Voice(durSec)
	return ev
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

func (e *Engine) reserve(ctx context.Context, ids []int64) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e.store == nil || len(ids) == 0 {
		return nil
	}
	return e.store.BeginDispatch(ctx, ids)
}

func (e *Engine) finish(ctx context.Context, ids []int64) {
	if e.store == nil || len(ids) == 0 {
		return
	}
	if err := e.store.FinishReceipts(ctx, ids); err != nil {
		e.logger.Error("finish inbound receipts", "error", err)
	}
}
