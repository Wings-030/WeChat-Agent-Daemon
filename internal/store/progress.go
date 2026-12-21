package store

import (
	"context"
	"time"
)

// ResetHistory fences off old history without deleting audit data or later arrivals.
func (s *Store) ResetHistory(ctx context.Context, ch, chat string, receipt int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM inbound_inbox WHERE channel=? AND chat_id=? AND state='pending' AND id<?`, ch, chat, receipt); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO chat_progress(channel,chat_id,reset_id)
 VALUES(?,?,(SELECT COALESCE(MAX(id),0) FROM chat_logs WHERE channel=? AND chat_id=?))
 ON CONFLICT(channel,chat_id) DO UPDATE SET reset_id=excluded.reset_id,seen_id=0`, ch, chat, ch, chat); err != nil {
		return err
	}
	return tx.Commit()
}

// MissedMessages snapshots the most recent incoming messages. A sequence number
// distinguishes simultaneous arrivals and is independent of the sender's clock.
func (s *Store) MissedMessages(ctx context.Context, ch, account, chat string, since time.Time, limit int) ([]ChatLog, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM (
 SELECT l.account_id,l.id,l.channel,l.chat_id,l.message_id,l.sender_id,l.sender_name,l.direction,
 l.msg_type,l.content,l.recalled,l.occurred_at_ms,l.created_at_ms
 FROM chat_logs l LEFT JOIN chat_progress p USING(channel,chat_id)
 WHERE l.channel=? AND l.account_id=? AND l.chat_id=? AND l.recalled=0 AND l.direction='incoming'
 AND l.id>MAX(COALESCE(p.seen_id,0),COALESCE(p.reset_id,0))
 AND l.occurred_at_ms>=?
 ORDER BY l.id DESC LIMIT ?) ORDER BY id`, ch, account, chat, since.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanChatLogs(rows)
}

func (s *Store) RecordReply(ctx context.Context, ch, chat string, through int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if through > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO chat_progress(channel,chat_id,seen_id) VALUES(?,?,?)
 ON CONFLICT(channel,chat_id) DO UPDATE SET seen_id=MAX(seen_id,excluded.seen_id)`, ch, chat, through); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE chat_sessions SET last_reply_at_ms=? WHERE channel=? AND chat_id=?`, time.Now().UnixMilli(), ch, chat); err != nil {
		return err
	}
	return tx.Commit()
}

// PruneInbox never deletes pending work or retries ambiguous deliveries.
func (s *Store) PruneInbox(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM learning WHERE done=1 AND id < (SELECT max(id)-10000 FROM learning)"); err != nil {
		return err
	}
	if _, err := s.PruneDedupe(ctx, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM inbound_inbox WHERE id IN
 (SELECT id FROM inbound_inbox WHERE state='started' AND created_ms<=? LIMIT 1000)`, now.Add(-7*24*time.Hour).UnixMilli())
	return err
}

func (s *Store) IsRecalled(ctx context.Context, ch, chat, msg string) (bool, error) {
	var recalled bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM chat_logs WHERE channel=? AND chat_id=? AND message_id=? AND recalled=1)`, ch, chat, msg).Scan(&recalled)
	return recalled, err
}

func (s *Store) LocalMessageID(ctx context.Context, ch, account, chat, server string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT message_id FROM message_aliases WHERE channel=? AND account_id=? AND chat_id=? AND server_id=?`, ch, account, chat, server).Scan(&id)
	return id, err
}

func (s *Store) RecallReset(ctx context.Context, ch, chat string) (string, error) {
	var token string
	err := s.db.QueryRowContext(ctx, "SELECT coalesce((SELECT token FROM recall_resets WHERE channel=? AND chat=?),'')", ch, chat).Scan(&token)
	return token, err
}
func (s *Store) FinishRecallReset(ctx context.Context, ch, chat, token string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM recall_resets WHERE channel=? AND chat=? AND token=?", ch, chat, token)
	return err
}

// TargetHistory includes both directions regardless of the live session cursor.
func (s *Store) TargetHistory(ctx context.Context, ch, account, chat string, since time.Time, limit int) ([]ChatLog, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM (
 SELECT l.account_id,l.id,l.channel,l.chat_id,l.message_id,l.sender_id,l.sender_name,l.direction,
 l.msg_type,l.content,l.recalled,l.occurred_at_ms,l.created_at_ms
 FROM chat_logs l LEFT JOIN chat_progress p USING(channel,chat_id)
 WHERE l.channel=? AND l.account_id=? AND l.chat_id=? AND l.recalled=0
 AND l.id>COALESCE(p.reset_id,0)
 AND l.occurred_at_ms>=?
 ORDER BY l.id DESC LIMIT ?) ORDER BY id`, ch, account, chat, since.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanChatLogs(rows)
}
