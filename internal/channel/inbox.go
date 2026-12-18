package channel

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"wechat-agent-daemon/internal/store"
)

// Receive persists the normalized messages before invoking any slow handler.
func Receive(ctx context.Context, db *store.Store, cur store.ChannelCursor, events []InboundEvent, tokens map[string]string, ttl time.Duration, handle EventHandler) error {
	if db != nil {
		records := make([]store.Receipt, len(events))
		for i, ev := range events {
			r := store.Receipt{EventKey: ev.EventID, ServerID: ev.ServerID, MessageID: ev.MessageID, ChatID: ev.ChatID, Recall: ev.Type == EventRecalled}
			if ev.Type == EventMessage && !ev.IsFromSelf {
				if r.EventKey == "" {
					r.EventKey = ev.MessageID
				}
				payload, err := json.Marshal(ev)
				if err != nil {
					return fmt.Errorf("encode inbound: %w", err)
				}
				r.Payload = payload
			}
			records[i] = r
		}
		ids, err := db.Receive(ctx, cur, records, tokens, ttl)
		if err != nil {
			return fmt.Errorf("persist %s inbox: %w", cur.Channel, err)
		}
		for i, id := range ids {
			events[i].MessageID = records[i].MessageID
			events[i].Persisted = true
			events[i].ReceiptID = id
		}
	}
	if handle != nil {
		for _, ev := range events {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if db != nil && ev.Type == EventMessage && ev.ReceiptID == 0 {
				continue
			}
			handle(ctx, ev)
		}
	}
	return nil
}

// ReplayPending runs once per adapter start, before reading newer events.
func ReplayPending(ctx context.Context, db *store.Store, ch, account string, handle EventHandler) error {
	if db == nil || handle == nil {
		return nil
	}
	var after int64
	for {
		page, err := db.Pending(ctx, ch, account, after)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, r := range page {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var ev InboundEvent
			if err := json.Unmarshal(r.Payload, &ev); err != nil {
				return fmt.Errorf("decode inbox %d: %w", r.ID, err)
			}
			ev.Persisted = true
			ev.ReceiptID, ev.Logged, ev.Admitted = r.ID, r.Logged, r.Admitted
			handle(ctx, ev)
			after = r.ID
		}
	}
}
