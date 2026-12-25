package pipeline

import (
	"context"
	"errors"
	"sync"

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
		resolve := func(replyMode, sourceID string) (mcp.SendTextRequest, error) {
			resolver, ok := ch.(groupResolver)
			if !ok {
				return mcp.SendTextRequest{}, &mcp.GatewayError{Code: "target_unavailable"}
			}
			var ids []string
			for _, it := range batch.Items {
				if sourceID != "" && it.MessageID != sourceID {
					continue
				}
				if e.store != nil {
					recalled, e := e.store.IsRecalled(ctx, batch.Channel, batch.ChatID, it.MessageID)
					if e != nil || recalled {
						continue
					}
				}
				ids = append(ids, it.MessageID)
			}
			return resolver.GroupTarget(ctx, batch.AccountID, batch.ChatID, batch.SenderID, replyMode, ids)
		}
		send := func(req mcp.SendTextRequest) (mcp.SendResult, error) {
			if !valid() || ctx.Err() != nil {
				return mcp.SendResult{}, context.Canceled
			}
			req.Text = text
			return ch.SendText(ctx, req)
		}
		req := mcp.SendTextRequest{ChatID: batch.ChatID}
		if first {
			req, err = resolve(mode, "")
			if err != nil {
				return res, err
			}
		}
		res, err = send(req)
		// Only a definitive pre-queue refusal permits a second submission.
		// Revalidate the exact source, never switch to an older batch item.
		var rejection *mcp.GatewayError
		if req.QuoteMessageID != "" && res.Status == "failed" && errors.As(err, &rejection) && rejection.Code == "unsupported_quote_type" {
			if !valid() || ctx.Err() != nil {
				return res, context.Canceled
			}
			plain, resolveErr := resolve("plain", req.QuoteMessageID)
			if resolveErr != nil {
				return res, resolveErr
			}
			res, err = send(plain)
		}
		if err == nil {
			err = res.Check()
		}
		if err == nil {
			first = false
		}
		return res, err
	}
}

func groupReplyMode(access config.AccessConfig, chat string, pat bool) string {
	if pat {
		return "plain"
	}
	if override := access.GroupReplies[chat]; override != "" {
		return override
	}
	return access.GroupReply
}
