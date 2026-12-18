package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("store: record not found")

// ChannelCursor stores channel consumption cursors and sync buffers.
type ChannelCursor struct {
	Channel   string
	AccountID string
	Cursor    string
	SyncBuf   string
	UpdatedAt time.Time
}

// ChatSession maps a WeChat chat to a long-lived Agent session.
type ChatSession struct {
	Channel        string
	ChatID         string
	Engine         string
	Profile        string
	AgentSessionID string
	ModelID        string
	LastActiveAt   time.Time
	LastReplyAt    time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ChatLog records an inbound or outbound message for cold-start recovery and
// incremental group context injection.
type ChatLog struct {
	ID         int64
	Channel    string
	ChatID     string
	MessageID  string
	SenderID   string
	SenderName string
	Direction  string
	MsgType    string
	Content    string
	Recalled   bool
	OccurredAt time.Time
	CreatedAt  time.Time
}

// AuditLog records tool execution and security policy decisions.
type AuditLog struct {
	ID          int64
	Channel     string
	ChatID      string
	SenderID    string
	Profile     string
	Engine      string
	ToolName    string
	Decision    string
	Reason      string
	ArgsSummary string
	DurationMS  int64
	CreatedAt   time.Time
}

// ShadowRecord stores an intercepted Shadow mode draft reply.
type ShadowRecord struct {
	ID            int64
	Channel       string
	ChatID        string
	SenderID      string
	TriggerReason string
	InputSummary  string
	DraftReply    string
	BubblesJSON   string
	ToolCallsJSON string
	LatencyMS     int64
	Skipped       bool
	CreatedAt     time.Time
}

// GetCursor loads the persisted cursor and sync_buf for a channel account.
func (s *Store) GetCursor(ctx context.Context, channel, accountID string) (ChannelCursor, error) {
	var cur ChannelCursor
	var updatedMS int64
	err := s.db.QueryRowContext(ctx, `
SELECT channel, account_id, cursor, sync_buf, updated_at_ms
FROM channel_cursors
WHERE channel = ? AND account_id = ?`,
		channel, accountID,
	).Scan(&cur.Channel, &cur.AccountID, &cur.Cursor, &cur.SyncBuf, &updatedMS)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelCursor{}, ErrNotFound
	}
	if err != nil {
		return ChannelCursor{}, fmt.Errorf("store: get cursor: %w", err)
	}
	cur.UpdatedAt = millisToTime(updatedMS)
	return cur, nil
}

// SaveCursor upserts a channel cursor and sync_buf.
func (s *Store) SaveCursor(ctx context.Context, cur ChannelCursor) error {
	now := cur.UpdatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO channel_cursors (channel, account_id, cursor, sync_buf, updated_at_ms)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(channel, account_id) DO UPDATE SET
	cursor = excluded.cursor,
	sync_buf = excluded.sync_buf,
	updated_at_ms = excluded.updated_at_ms`,
		cur.Channel, cur.AccountID, cur.Cursor, cur.SyncBuf, now.UTC().UnixMilli(),
	)
	if err != nil {
		return fmt.Errorf("store: save cursor: %w", err)
	}
	return nil
}

// ClearSyncBuf resets sync_buf for a channel account (e.g. weixin_oc -14 timeout).
func (s *Store) ClearSyncBuf(ctx context.Context, channel, accountID string) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE channel_cursors
SET sync_buf = '', updated_at_ms = ?
WHERE channel = ? AND account_id = ?`,
		time.Now().UTC().UnixMilli(), channel, accountID,
	)
	if err != nil {
		return fmt.Errorf("store: clear sync_buf: %w", err)
	}
	return nil
}

// GetContextToken retrieves the latest context_token for a channel peer.
func (s *Store) GetContextToken(ctx context.Context, channel, peerID string) (string, error) {
	var token string
	err := s.db.QueryRowContext(ctx, `
SELECT context_token
FROM channel_context_tokens
WHERE channel = ? AND peer_id = ?`,
		channel, peerID,
	).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: get context token: %w", err)
	}
	return token, nil
}

// SaveContextToken upserts the context_token for a channel peer.
func (s *Store) SaveContextToken(ctx context.Context, channel, peerID, token string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO channel_context_tokens (channel, peer_id, context_token, updated_at_ms)
VALUES (?, ?, ?, ?)
ON CONFLICT(channel, peer_id) DO UPDATE SET
	context_token = excluded.context_token,
	updated_at_ms = excluded.updated_at_ms`,
		channel, peerID, token, time.Now().UTC().UnixMilli(),
	)
	if err != nil {
		return fmt.Errorf("store: save context token: %w", err)
	}
	return nil
}

// ClearContextTokens removes all context tokens for a channel.
func (s *Store) ClearContextTokens(ctx context.Context, channel string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM channel_context_tokens WHERE channel = ?`, channel)
	if err != nil {
		return fmt.Errorf("store: clear context tokens: %w", err)
	}
	return nil
}

// ClaimInbound atomically claims an inbound message key for idempotent processing.
// Expired entries for the same key are evicted before insertion.
func (s *Store) ClaimInbound(ctx context.Context, channel, messageKey, chatID string, ttl time.Duration) (bool, error) {
	now := time.Now().UTC()
	nowMS := now.UnixMilli()
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	expiresMS := now.Add(ttl).UnixMilli()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin claim inbound: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
DELETE FROM inbound_dedupe
WHERE channel = ? AND message_key = ? AND expires_at_ms <= ?`,
		channel, messageKey, nowMS,
	); err != nil {
		return false, fmt.Errorf("store: evict expired dedupe key: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO inbound_dedupe (channel, message_key, chat_id, seen_at_ms, expires_at_ms)
VALUES (?, ?, ?, ?, ?)`,
		channel, messageKey, chatID, nowMS, expiresMS,
	)
	if err != nil {
		return false, fmt.Errorf("store: insert dedupe key: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: check dedupe rows affected: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit claim inbound: %w", err)
	}
	return affected == 1, nil
}

// PruneDedupe deletes dedupe records whose expiration timestamp is before t.
func (s *Store) PruneDedupe(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM inbound_dedupe WHERE expires_at_ms <= ?`, before.UTC().UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("store: prune dedupe: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: prune dedupe rows: %w", err)
	}
	return n, nil
}

// GetChatSession loads a mapped chat session.
func (s *Store) GetChatSession(ctx context.Context, channel, chatID string) (ChatSession, error) {
	var cs ChatSession
	var lastActiveMS, lastReplyMS, createdMS, updatedMS int64
	err := s.db.QueryRowContext(ctx, `
SELECT channel, chat_id, engine, profile, agent_session_id, model_id,
       last_active_at_ms, last_reply_at_ms, created_at_ms, updated_at_ms
FROM chat_sessions
WHERE channel = ? AND chat_id = ?`,
		channel, chatID,
	).Scan(
		&cs.Channel, &cs.ChatID, &cs.Engine, &cs.Profile, &cs.AgentSessionID, &cs.ModelID,
		&lastActiveMS, &lastReplyMS, &createdMS, &updatedMS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ChatSession{}, ErrNotFound
	}
	if err != nil {
		return ChatSession{}, fmt.Errorf("store: get chat session: %w", err)
	}
	cs.LastActiveAt = millisToTime(lastActiveMS)
	cs.LastReplyAt = millisToTime(lastReplyMS)
	cs.CreatedAt = millisToTime(createdMS)
	cs.UpdatedAt = millisToTime(updatedMS)
	return cs, nil
}

// UpsertChatSession creates or updates a WeChat chat <-> Agent session mapping.
func (s *Store) UpsertChatSession(ctx context.Context, cs ChatSession) error {
	now := time.Now().UTC()
	if cs.LastActiveAt.IsZero() {
		cs.LastActiveAt = now
	}
	if cs.CreatedAt.IsZero() {
		cs.CreatedAt = now
	}
	if cs.UpdatedAt.IsZero() {
		cs.UpdatedAt = now
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO chat_sessions (
	channel, chat_id, engine, profile, agent_session_id, model_id,
	last_active_at_ms, last_reply_at_ms, created_at_ms, updated_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(channel, chat_id) DO UPDATE SET
	engine = excluded.engine,
	profile = excluded.profile,
	agent_session_id = excluded.agent_session_id,
	model_id = excluded.model_id,
	last_active_at_ms = excluded.last_active_at_ms,
	last_reply_at_ms = excluded.last_reply_at_ms,
	updated_at_ms = excluded.updated_at_ms`,
		cs.Channel, cs.ChatID, cs.Engine, cs.Profile, cs.AgentSessionID, cs.ModelID,
		timeToMillis(cs.LastActiveAt), timeToMillis(cs.LastReplyAt),
		timeToMillis(cs.CreatedAt), timeToMillis(cs.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: upsert chat session: %w", err)
	}
	return nil
}

// DeleteChatSession deletes a chat session mapping.
func (s *Store) DeleteChatSession(ctx context.Context, channel, chatID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_sessions WHERE channel = ? AND chat_id = ?`, channel, chatID)
	if err != nil {
		return fmt.Errorf("store: delete chat session: %w", err)
	}
	return nil
}

// ListChatSessions returns all mapped chat sessions ordered by last activity descending.
func (s *Store) ListChatSessions(ctx context.Context) ([]ChatSession, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT channel, chat_id, engine, profile, agent_session_id, model_id,
       last_active_at_ms, last_reply_at_ms, created_at_ms, updated_at_ms
FROM chat_sessions
ORDER BY last_active_at_ms DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list chat sessions: %w", err)
	}
	defer rows.Close()

	var out []ChatSession
	for rows.Next() {
		var cs ChatSession
		var lastActiveMS, lastReplyMS, createdMS, updatedMS int64
		if err := rows.Scan(
			&cs.Channel, &cs.ChatID, &cs.Engine, &cs.Profile, &cs.AgentSessionID, &cs.ModelID,
			&lastActiveMS, &lastReplyMS, &createdMS, &updatedMS,
		); err != nil {
			return nil, fmt.Errorf("store: scan chat session: %w", err)
		}
		cs.LastActiveAt = millisToTime(lastActiveMS)
		cs.LastReplyAt = millisToTime(lastReplyMS)
		cs.CreatedAt = millisToTime(createdMS)
		cs.UpdatedAt = millisToTime(updatedMS)
		out = append(out, cs)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate chat sessions: %w", err)
	}
	return out, nil
}

// AppendChatLog inserts a chat log entry and returns its row ID.
func (s *Store) AppendChatLog(ctx context.Context, entry ChatLog) (int64, error) {
	now := time.Now().UTC()
	if entry.OccurredAt.IsZero() {
		entry.OccurredAt = now
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = now
	}
	if strings.TrimSpace(entry.MsgType) == "" {
		entry.MsgType = "text"
	}

	res, err := s.db.ExecContext(ctx, `
INSERT INTO chat_logs (
	channel, chat_id, message_id, sender_id, sender_name, direction,
	msg_type, content, recalled, occurred_at_ms, created_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.Channel, entry.ChatID, entry.MessageID, entry.SenderID, entry.SenderName,
		entry.Direction, entry.MsgType, entry.Content, boolToInt(entry.Recalled),
		entry.OccurredAt.UTC().UnixMilli(), entry.CreatedAt.UTC().UnixMilli(),
	)
	if err != nil {
		return 0, fmt.Errorf("store: append chat log: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: chat log last insert id: %w", err)
	}
	return id, nil
}

// MarkChatLogRecalled marks matching messages as recalled so they are excluded
// from future context recovery.
func (s *Store) MarkChatLogRecalled(ctx context.Context, channel, chatID, messageID string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE chat_logs
SET recalled = 1
WHERE channel = ? AND chat_id = ? AND message_id = ?`,
		channel, chatID, messageID,
	)
	if err != nil {
		return 0, fmt.Errorf("store: mark chat log recalled: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: recalled rows affected: %w", err)
	}
	return n, nil
}

// ListRecentChatLogs returns the most recent non-recalled messages for a chat in
// chronological (oldest-to-newest) order.
func (s *Store) ListRecentChatLogs(ctx context.Context, channel, chatID string, limit int) ([]ChatLog, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, channel, chat_id, message_id, sender_id, sender_name, direction,
       msg_type, content, recalled, occurred_at_ms, created_at_ms
FROM (
	SELECT id, channel, chat_id, message_id, sender_id, sender_name, direction,
	       msg_type, content, recalled, occurred_at_ms, created_at_ms
	FROM chat_logs
	WHERE channel = ? AND chat_id = ? AND recalled = 0
	ORDER BY occurred_at_ms DESC, id DESC
	LIMIT ?
)
ORDER BY occurred_at_ms ASC, id ASC`,
		channel, chatID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("store: list recent chat logs: %w", err)
	}
	defer rows.Close()
	return scanChatLogs(rows)
}

// ListChatLogsSince returns non-recalled messages occurring strictly after since
// in chronological order.
func (s *Store) ListChatLogsSince(ctx context.Context, channel, chatID string, since time.Time, limit int) ([]ChatLog, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, channel, chat_id, message_id, sender_id, sender_name, direction,
       msg_type, content, recalled, occurred_at_ms, created_at_ms
FROM chat_logs
WHERE channel = ? AND chat_id = ? AND recalled = 0 AND occurred_at_ms > ?
ORDER BY occurred_at_ms ASC, id ASC
LIMIT ?`,
		channel, chatID, since.UTC().UnixMilli(), limit,
	)
	if err != nil {
		return nil, fmt.Errorf("store: list chat logs since: %w", err)
	}
	defer rows.Close()
	return scanChatLogs(rows)
}

func scanChatLogs(rows *sql.Rows) ([]ChatLog, error) {
	var out []ChatLog
	for rows.Next() {
		var item ChatLog
		var recalledInt int
		var occurredMS, createdMS int64
		if err := rows.Scan(
			&item.ID, &item.Channel, &item.ChatID, &item.MessageID,
			&item.SenderID, &item.SenderName, &item.Direction,
			&item.MsgType, &item.Content, &recalledInt, &occurredMS, &createdMS,
		); err != nil {
			return nil, fmt.Errorf("store: scan chat log: %w", err)
		}
		item.Recalled = recalledInt != 0
		item.OccurredAt = millisToTime(occurredMS)
		item.CreatedAt = millisToTime(createdMS)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate chat logs: %w", err)
	}
	return out, nil
}

// RecordAudit writes a tool-call or security-denial audit entry.
func (s *Store) RecordAudit(ctx context.Context, entry AuditLog) (int64, error) {
	now := entry.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO audit_logs (
	channel, chat_id, sender_id, profile, engine, tool_name,
	decision, reason, args_summary, duration_ms, created_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.Channel, entry.ChatID, entry.SenderID, entry.Profile, entry.Engine,
		entry.ToolName, entry.Decision, entry.Reason, entry.ArgsSummary,
		entry.DurationMS, now.UTC().UnixMilli(),
	)
	if err != nil {
		return 0, fmt.Errorf("store: record audit: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: audit last insert id: %w", err)
	}
	return id, nil
}

// ListAuditLogs returns audit log entries newest first, optionally filtered by decision.
func (s *Store) ListAuditLogs(ctx context.Context, limit int, decisionFilter string) ([]AuditLog, error) {
	if limit <= 0 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(decisionFilter) != "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, channel, chat_id, sender_id, profile, engine, tool_name,
       decision, reason, args_summary, duration_ms, created_at_ms
FROM audit_logs
WHERE decision = ?
ORDER BY created_at_ms DESC, id DESC
LIMIT ?`, decisionFilter, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, channel, chat_id, sender_id, profile, engine, tool_name,
       decision, reason, args_summary, duration_ms, created_at_ms
FROM audit_logs
ORDER BY created_at_ms DESC, id DESC
LIMIT ?`, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list audit logs: %w", err)
	}
	defer rows.Close()

	var out []AuditLog
	for rows.Next() {
		var a AuditLog
		var createdMS int64
		if err := rows.Scan(
			&a.ID, &a.Channel, &a.ChatID, &a.SenderID, &a.Profile, &a.Engine,
			&a.ToolName, &a.Decision, &a.Reason, &a.ArgsSummary, &a.DurationMS, &createdMS,
		); err != nil {
			return nil, fmt.Errorf("store: scan audit log: %w", err)
		}
		a.CreatedAt = millisToTime(createdMS)
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate audit logs: %w", err)
	}
	return out, nil
}

// RecordShadow saves an intercepted Shadow mode draft response.
func (s *Store) RecordShadow(ctx context.Context, rec ShadowRecord) (int64, error) {
	now := rec.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if strings.TrimSpace(rec.BubblesJSON) == "" {
		rec.BubblesJSON = "[]"
	}
	if strings.TrimSpace(rec.ToolCallsJSON) == "" {
		rec.ToolCallsJSON = "[]"
	}

	res, err := s.db.ExecContext(ctx, `
INSERT INTO shadow_records (
	channel, chat_id, sender_id, trigger_reason, input_summary, draft_reply,
	bubbles_json, tool_calls_json, latency_ms, skipped, created_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Channel, rec.ChatID, rec.SenderID, rec.TriggerReason, rec.InputSummary,
		rec.DraftReply, rec.BubblesJSON, rec.ToolCallsJSON, rec.LatencyMS,
		boolToInt(rec.Skipped), now.UTC().UnixMilli(),
	)
	if err != nil {
		return 0, fmt.Errorf("store: record shadow: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: shadow last insert id: %w", err)
	}
	return id, nil
}

// ListShadowRecords returns Shadow mode records newest first, optionally filtered by chatID.
func (s *Store) ListShadowRecords(ctx context.Context, limit int, chatIDFilter string) ([]ShadowRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(chatIDFilter) != "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, channel, chat_id, sender_id, trigger_reason, input_summary, draft_reply,
       bubbles_json, tool_calls_json, latency_ms, skipped, created_at_ms
FROM shadow_records
WHERE chat_id = ?
ORDER BY created_at_ms DESC, id DESC
LIMIT ?`, chatIDFilter, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, channel, chat_id, sender_id, trigger_reason, input_summary, draft_reply,
       bubbles_json, tool_calls_json, latency_ms, skipped, created_at_ms
FROM shadow_records
ORDER BY created_at_ms DESC, id DESC
LIMIT ?`, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list shadow records: %w", err)
	}
	defer rows.Close()

	var out []ShadowRecord
	for rows.Next() {
		var r ShadowRecord
		var skippedInt int
		var createdMS int64
		if err := rows.Scan(
			&r.ID, &r.Channel, &r.ChatID, &r.SenderID, &r.TriggerReason, &r.InputSummary,
			&r.DraftReply, &r.BubblesJSON, &r.ToolCallsJSON, &r.LatencyMS, &skippedInt, &createdMS,
		); err != nil {
			return nil, fmt.Errorf("store: scan shadow record: %w", err)
		}
		r.Skipped = skippedInt != 0
		r.CreatedAt = millisToTime(createdMS)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate shadow records: %w", err)
	}
	return out, nil
}

func timeToMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixMilli()
}

func millisToTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
