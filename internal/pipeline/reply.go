package pipeline

import (
	"context"
	"slices"
	"sync"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/store"
)

type groupResolver interface {
	GroupTarget(context.Context, string, string, string, string, []string) (mcp.SendTextRequest, error)
}

func (e *Engine) groupReply(batch DebouncedBatch, mode string, valid func() bool) mcp.TextSender {
	if !batch.IsGroup || batch.Channel != "native" {
		return nil
	}
	var mu sync.Mutex
	var stopped error
	first := true
	return func(ctx context.Context, text string) (res mcp.SendResult, err error) {
		mu.Lock()
		defer mu.Unlock()
		if stopped != nil {
			return res, stopped
		}
		defer func() {
			if err != nil {
				stopped = err
				if e.store != nil {
					_, _ = e.store.RecordAudit(context.WithoutCancel(ctx), store.AuditLog{Channel: batch.Channel, ChatID: batch.ChatID, SenderID: batch.SenderID, ToolName: "group_reply", Decision: "denied", Reason: "target_or_send_failed"})
				}
			}
		}()
		if !valid() || ctx.Err() != nil || e.channels == nil {
			return res, context.Canceled
		}
		ch, ok := e.channels.Get(batch.Channel)
		if !ok {
			return res, context.Canceled
		}
		req := mcp.SendTextRequest{ChatID: batch.ChatID}
		if first {
			resolver, ok := ch.(groupResolver)
			if !ok {
				return res, &mcp.GatewayError{Code: "target_unavailable"}
			}
			var ids []string
			for _, it := range batch.Items {
				if e.store != nil {
					recalled, e := e.store.IsRecalled(ctx, batch.Channel, batch.ChatID, it.MessageID)
					if e != nil || recalled {
						continue
					}
				}
				ids = append(ids, it.MessageID)
			}
			req, err = resolver.GroupTarget(ctx, batch.AccountID, batch.ChatID, batch.SenderID, mode, ids)
			if err != nil {
				return res, err
			}
		}
		if !valid() || ctx.Err() != nil {
			return res, context.Canceled
		}
		req.Text = text
		res, err = ch.SendText(ctx, req)
		if err == nil {
			err = res.Check()
		}
		if err == nil {
			first = false
		}
		return res, err
	}
}

func groupReplyMode(access config.AccessConfig, batch DebouncedBatch) (string, bool) {
	mode := access.GroupReply
	if override := access.GroupReplies[batch.ChatID]; override != "" {
		mode = override
	}
	patTurn := batch.IsGroup && slices.ContainsFunc(batch.Items, func(it DebouncedItem) bool { return it.Kind == channel.KindPat && it.Mention })
	if patTurn {
		// A later text in the same batch must not reintroduce targeting.
		mode = "plain"
	}
	return mode, patTurn
}
