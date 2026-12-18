package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Receipt carries a normalized event, without a dependency on the channel package.
type Receipt struct {
	EventKey, ChatID, MessageID, ServerID string
	Payload                               []byte
	Recall                                bool
}

type PendingMessage struct {
	ID       int64
	Payload  []byte
	Logged   bool
	Admitted bool
}

// Receive commits a whole polling page (or one SSE event) before dispatch.
// IDs correspond to input positions. Zero means duplicate or recall.
func (s *Store) Receive(ctx context.Context, cur ChannelCursor, records []Receipt, tokens map[string]string, ttl time.Duration) ([]int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	now := time.Now()
	ids := make([]int64, len(records))
	for i, r := range records {
		if r.Recall {
			if r.MessageID == "" && r.ServerID != "" {
				err = tx.QueryRowContext(ctx, `SELECT message_id FROM message_aliases WHERE channel=? AND account_id=? AND chat_id=? AND server_id=?`, cur.Channel, cur.AccountID, r.ChatID, r.ServerID).Scan(&r.MessageID)
				if err != nil && err != sql.ErrNoRows {
					return nil, err
				}
				records[i].MessageID = r.MessageID
			}
			if r.MessageID == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx, "UPDATE learning SET done=1,body='' WHERE channel=? AND account=? AND chat=? AND message=?", cur.Channel, cur.AccountID, r.ChatID, r.MessageID); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM inbound_inbox WHERE channel=? AND account_id=? AND chat_id=? AND message_id=? AND state='pending'`, cur.Channel, cur.AccountID, r.ChatID, r.MessageID); err != nil {
				return nil, err
			}
			// Invalidate a warm CLI history atomically with the cursor. The next
			// turn rebuilds it from the remaining non-recalled chat log.
			if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO recall_resets(channel,chat,token)
 SELECT ?,?,hex(randomblob(16)) WHERE EXISTS(SELECT 1 FROM chat_logs WHERE channel=? AND chat_id=? AND message_id=? AND recalled=0)`, cur.Channel, r.ChatID, cur.Channel, r.ChatID, r.MessageID); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE chat_logs SET recalled=1 WHERE channel=? AND chat_id=? AND message_id=?`, cur.Channel, r.ChatID, r.MessageID); err != nil {
				return nil, err
			}
			continue
		}
		if len(r.Payload) == 0 {
			continue
		}
		if r.EventKey == "" {
			return nil, fmt.Errorf("store: missing event key")
		}
		key := r.EventKey
		if cur.AccountID != "" {
			// Honor unexpired pre-migration dedupe records before switching to account-scoped keys.
			var legacy int
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM inbound_dedupe WHERE channel=? AND message_key=? AND expires_at_ms>?)`, cur.Channel, key, now.UnixMilli()).Scan(&legacy)
			if err != nil {
				return nil, err
			}
			if legacy != 0 {
				continue
			}
			key = cur.AccountID + "\x00" + key
		}
		ok, err := claimInbound(ctx, tx, cur.Channel, key, r.ChatID, now.UnixMilli(), now.Add(ttl).UnixMilli())
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO inbound_inbox(channel,account_id,chat_id,message_id,event_key,payload,created_ms)
  VALUES(?,?,?,?,?,?,?) ON CONFLICT(channel,account_id,event_key) WHERE state='pending' DO NOTHING`, cur.Channel, cur.AccountID, r.ChatID, r.MessageID, r.EventKey, r.Payload, now.UnixMilli())
		if err != nil {
			return nil, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, err
		}
		if n > 0 {
			if r.ServerID != "" && r.MessageID != "" {
				if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO message_aliases VALUES(?,?,?,?,?)`, cur.Channel, cur.AccountID, r.ChatID, r.ServerID, r.MessageID); err != nil {
					return nil, err
				}
			}
			ids[i], err = res.LastInsertId()
			if err != nil {
				return nil, err
			}
		}
	}
	for peer, token := range tokens {
		if err := saveContextToken(ctx, tx, cur.Channel, cur.AccountID, peer, token); err != nil {
			return nil, err
		}
	}
	if cur.Cursor != "" || cur.SyncBuf != "" {
		if err := saveCursor(ctx, tx, cur); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit inbox: %w", err)
	}
	return ids, nil
}

// Pending returns bounded pages in arrival order. Close rows before running
// any callbacks: the core database intentionally uses a single connection.
func (s *Store) Pending(ctx context.Context, ch, account string, after int64) ([]PendingMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,payload,logged,admitted FROM inbound_inbox WHERE channel=? AND account_id=? AND state='pending' AND id>? ORDER BY id LIMIT 100`, ch, account, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PendingMessage
	for rows.Next() {
		var r PendingMessage
		if err := rows.Scan(&r.ID, &r.Payload, &r.Logged, &r.Admitted); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// LogReceipt keeps the transcript and its chat log in the same transaction.
func (s *Store) LogReceipt(ctx context.Context, id int64, payload []byte, entry ChatLog) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE inbound_inbox SET logged=1,payload=? WHERE id=? AND logged=0 AND state='pending'`, payload, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if entry.Content != "" {
		if _, err = appendChatLog(ctx, tx, entry); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AdmitReceipt records that rate limiting and any random wake decision have
// already been applied. Restart still rechecks the current access rules.
func (s *Store) AdmitReceipt(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, "UPDATE inbound_inbox SET admitted=1 WHERE id=? AND state='pending'", id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

// UnavailableReceipt indicates that a recall or another worker won the
// reservation race. All other messages in the transaction remain pending.
type UnavailableReceipt struct{ ID int64 }

func (e *UnavailableReceipt) Error() string {
	return fmt.Sprintf("store: receipt %d is no longer pending", e.ID)
}

// BeginDispatch reserves every receipt before a command or Agent can cause
// external side effects. Interrupted turns are never replayed automatically.
func (s *Store) BeginDispatch(ctx context.Context, ids []int64) error {
	return s.updateReceipts(ctx, ids, func(tx *sql.Tx, id int64) error {
		res, err := tx.ExecContext(ctx, `UPDATE inbound_inbox SET state='started',payload=NULL WHERE id=? AND state='pending'`, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return &UnavailableReceipt{ID: id}
		}
		return nil
	})
}

func (s *Store) FinishReceipts(ctx context.Context, ids []int64) error {
	return s.updateReceipts(ctx, ids, func(tx *sql.Tx, id int64) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM inbound_inbox WHERE id=?", id)
		return err
	})
}

func (s *Store) updateReceipts(ctx context.Context, ids []int64, apply func(*sql.Tx, int64) error) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if err := apply(tx, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ResetPollingSession clears expired polling and reply credentials together.
func (s *Store) ResetPollingSession(ctx context.Context, channel, account string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE channel_cursors SET sync_buf='', updated_at_ms=? WHERE channel=? AND account_id=?", time.Now().UnixMilli(), channel, account); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM channel_context_tokens WHERE channel=? AND account_id=?", channel, account); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DiscardPending(ctx context.Context, ch, account string) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM learning WHERE channel=? AND account=? AND done=0", ch, account); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM inbound_inbox WHERE channel=? AND account_id=? AND state='pending'`, ch, account)
	return err
}
