package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type migration struct {
	version int
	sql     string
}

var migrations = []migration{{version: 1, sql: `
CREATE TABLE IF NOT EXISTS channel_cursors (
	channel       TEXT NOT NULL,
	account_id    TEXT NOT NULL,
	cursor        TEXT NOT NULL DEFAULT '',
	sync_buf      TEXT NOT NULL DEFAULT '',
	updated_at_ms INTEGER NOT NULL,
	PRIMARY KEY (channel, account_id)
);

CREATE TABLE channel_context_tokens (
 channel TEXT NOT NULL, account_id TEXT NOT NULL, peer_id TEXT NOT NULL,
 context_token TEXT NOT NULL, updated_at_ms INTEGER NOT NULL,
 PRIMARY KEY(channel,account_id,peer_id)
);
CREATE TABLE IF NOT EXISTS inbound_dedupe (
	channel       TEXT NOT NULL,
	message_key   TEXT NOT NULL,
	chat_id       TEXT NOT NULL,
	seen_at_ms    INTEGER NOT NULL,
	expires_at_ms INTEGER NOT NULL,
	PRIMARY KEY (channel, message_key)
);
CREATE INDEX IF NOT EXISTS idx_inbound_dedupe_expires
	ON inbound_dedupe (expires_at_ms);

CREATE TABLE IF NOT EXISTS chat_sessions (
	channel           TEXT NOT NULL,
	chat_id           TEXT NOT NULL,
	engine            TEXT NOT NULL,
	profile           TEXT NOT NULL,
	agent_session_id  TEXT NOT NULL,
	model_id          TEXT NOT NULL DEFAULT '',
	last_active_at_ms INTEGER NOT NULL,
	last_reply_at_ms  INTEGER NOT NULL DEFAULT 0,
	created_at_ms     INTEGER NOT NULL,
	updated_at_ms     INTEGER NOT NULL,
	PRIMARY KEY (channel, chat_id)
);

CREATE TABLE IF NOT EXISTS chat_logs (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	channel        TEXT NOT NULL,
	chat_id        TEXT NOT NULL,
	message_id     TEXT NOT NULL DEFAULT '',
	sender_id      TEXT NOT NULL,
	sender_name    TEXT NOT NULL DEFAULT '',
	direction      TEXT NOT NULL,
	msg_type       TEXT NOT NULL DEFAULT 'text',
	content        TEXT NOT NULL,
	recalled       INTEGER NOT NULL DEFAULT 0,
	occurred_at_ms INTEGER NOT NULL,
	created_at_ms  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chat_logs_lookup
	ON chat_logs (channel, chat_id, occurred_at_ms DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_chat_logs_msgid
	ON chat_logs (channel, chat_id, message_id);

CREATE TABLE IF NOT EXISTS audit_logs (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	channel      TEXT NOT NULL DEFAULT '',
	chat_id      TEXT NOT NULL DEFAULT '',
	sender_id    TEXT NOT NULL DEFAULT '',
	profile      TEXT NOT NULL DEFAULT '',
	engine       TEXT NOT NULL DEFAULT '',
	tool_name    TEXT NOT NULL,
	decision     TEXT NOT NULL,
	reason       TEXT NOT NULL DEFAULT '',
	args_summary TEXT NOT NULL DEFAULT '',
	duration_ms  INTEGER NOT NULL DEFAULT 0,
	created_at_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_logs_created
	ON audit_logs (created_at_ms DESC, id DESC);

CREATE TABLE inbound_inbox (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 channel TEXT NOT NULL, account_id TEXT NOT NULL, chat_id TEXT NOT NULL,
 message_id TEXT NOT NULL, event_key TEXT NOT NULL,
 payload BLOB, logged INTEGER NOT NULL DEFAULT 0, admitted INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL DEFAULT 'pending', created_ms INTEGER NOT NULL
);
CREATE INDEX inbox_pending ON inbound_inbox(channel,account_id,state,id);
CREATE UNIQUE INDEX inbox_event ON inbound_inbox(channel,account_id,event_key) WHERE state='pending';
CREATE INDEX inbox_recall ON inbound_inbox(channel,account_id,chat_id,message_id);
CREATE TABLE message_aliases (
 channel TEXT NOT NULL, account_id TEXT NOT NULL, chat_id TEXT NOT NULL,
 server_id TEXT NOT NULL, message_id TEXT NOT NULL,
 PRIMARY KEY(channel,account_id,chat_id,server_id)
);
CREATE TABLE chat_progress (
 channel TEXT NOT NULL, chat_id TEXT NOT NULL, reset_id INTEGER NOT NULL DEFAULT 0,
 seen_id INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(channel,chat_id)
);
CREATE INDEX chat_log_progress ON chat_logs(channel,chat_id,id);
CREATE INDEX inbox_started ON inbound_inbox(created_ms) WHERE state='started';
CREATE TABLE learning(id INTEGER PRIMARY KEY AUTOINCREMENT,window TEXT NOT NULL,channel TEXT,account TEXT,chat TEXT,sender TEXT,message TEXT,body TEXT,done INTEGER DEFAULT 0, UNIQUE(window,message)); CREATE INDEX learning_due ON learning(done,window,id);`}, {version: 2, sql: `
CREATE TABLE voice_cooldown(window TEXT PRIMARY KEY, last_ms INTEGER NOT NULL);
CREATE TABLE voice_daily(singleton INTEGER PRIMARY KEY CHECK(singleton=1), day TEXT NOT NULL, used INTEGER NOT NULL);
`}, {version: 3, sql: `
CREATE TABLE schedules(id TEXT PRIMARY KEY, channel TEXT NOT NULL, account TEXT NOT NULL, chat TEXT NOT NULL, owner TEXT NOT NULL, profile TEXT NOT NULL, prompt TEXT NOT NULL, cron TEXT NOT NULL,next_ms INTEGER NOT NULL,status TEXT NOT NULL);
CREATE INDEX schedules_due ON schedules(next_ms) WHERE next_ms>0;
`}, {version: 4, sql: `
CREATE TABLE recall_resets(channel TEXT NOT NULL,chat TEXT NOT NULL,token TEXT NOT NULL,PRIMARY KEY(channel,chat));
`}, {version: 5, sql: `
ALTER TABLE schedules ADD COLUMN paused INTEGER NOT NULL DEFAULT 0;
CREATE TABLE schedule_runs(seq INTEGER PRIMARY KEY,task TEXT NOT NULL REFERENCES schedules(id) ON DELETE CASCADE,started INTEGER NOT NULL,status TEXT NOT NULL);
CREATE INDEX task_runs ON schedule_runs(task,seq DESC);
`}, {version: 6, sql: `
CREATE TABLE native_operations (
 account TEXT NOT NULL, request_id TEXT NOT NULL, action TEXT NOT NULL,
 digest TEXT NOT NULL, upstream_id TEXT NOT NULL DEFAULT '',
 state TEXT NOT NULL DEFAULT 'unknown', created_ms INTEGER NOT NULL,
 PRIMARY KEY(account,request_id)
);
CREATE INDEX native_operations_recent ON native_operations(account,created_ms DESC);
`}, {version: 7, sql: `
ALTER TABLE chat_logs ADD COLUMN account_id TEXT NOT NULL DEFAULT '';
CREATE INDEX chat_log_origin ON chat_logs(channel,account_id,chat_id,message_id);
`}, {version: 8, sql: `
CREATE TABLE saved_stickers(account TEXT NOT NULL,id TEXT NOT NULL,caption TEXT NOT NULL,position INTEGER NOT NULL,removed INTEGER NOT NULL,annotation TEXT NOT NULL DEFAULT '{}',PRIMARY KEY(account,id));
CREATE TABLE sticker_policy(account TEXT NOT NULL,chat TEXT NOT NULL,policy TEXT NOT NULL,PRIMARY KEY(account,chat));
CREATE TABLE sticker_usage(seq INTEGER PRIMARY KEY,account TEXT NOT NULL,chat TEXT NOT NULL,sticker TEXT NOT NULL,used INTEGER NOT NULL);
CREATE INDEX recent_stickers ON sticker_usage(account,chat,seq DESC);
`}, {version: 9, sql: `
CREATE TABLE sticker_settings(account TEXT PRIMARY KEY,settings TEXT NOT NULL);
CREATE TABLE sticker_hits(account TEXT,message TEXT,chat TEXT,asset TEXT,hash TEXT,content TEXT,at INTEGER,PRIMARY KEY(account,message));
CREATE INDEX sticker_hit_counts ON sticker_hits(account,hash,at);
CREATE TABLE sticker_collections(account TEXT,hash TEXT,content TEXT,reason TEXT,request_id TEXT,at INTEGER,PRIMARY KEY(account,hash));
`}, {version: 10, sql: `
CREATE TABLE sticker_jobs(seq INTEGER PRIMARY KEY,account TEXT,id TEXT,kind TEXT,state TEXT,UNIQUE(account,id,kind));
CREATE TABLE sticker_vectors(account TEXT,id TEXT,model TEXT,digest TEXT,dimensions INTEGER,vector BLOB,PRIMARY KEY(account,id));
`}, {version: 11, sql: "ALTER TABLE schedules ADD COLUMN source TEXT NOT NULL DEFAULT '';"}, {version: 12, sql: "ALTER TABLE chat_sessions ADD COLUMN prompt_hash TEXT NOT NULL DEFAULT '';"}, {version: 13, sql: "ALTER TABLE sticker_jobs ADD COLUMN reason TEXT NOT NULL DEFAULT '';"}, {version: 14, sql: "ALTER TABLE learning ADD COLUMN reply TEXT NOT NULL DEFAULT '';"}, {version: 15, sql: `
ALTER TABLE chat_sessions DROP COLUMN profile;
ALTER TABLE schedules DROP COLUMN profile;
ALTER TABLE audit_logs DROP COLUMN profile;
`}, {version: 16, sql: `
CREATE TABLE incidents(id INTEGER PRIMARY KEY, at INTEGER NOT NULL, feature TEXT NOT NULL, model TEXT NOT NULL, category TEXT NOT NULL, payload TEXT NOT NULL);
CREATE INDEX incidents_time ON incidents(at DESC,id DESC);
`}, {version: 17, sql: `
CREATE TABLE usage_turns(
 seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, trace TEXT NOT NULL,
 engine TEXT NOT NULL, model TEXT NOT NULL, purpose TEXT NOT NULL, session TEXT NOT NULL,
 mode TEXT NOT NULL, status TEXT NOT NULL, channel TEXT NOT NULL, account TEXT NOT NULL,
 chat TEXT NOT NULL, chat_type TEXT NOT NULL, task TEXT NOT NULL,
 started INTEGER NOT NULL, finished INTEGER NOT NULL, elapsed INTEGER NOT NULL,
 tools INTEGER NOT NULL, reused INTEGER NOT NULL, steps INTEGER NOT NULL,
 input INTEGER, output INTEGER, cache_read INTEGER, cache_write INTEGER, total INTEGER,
 reported INTEGER, step_total INTEGER, source TEXT NOT NULL, quality TEXT NOT NULL, known_input INTEGER
);
CREATE INDEX usage_time ON usage_turns(started,seq);
CREATE INDEX usage_chat ON usage_turns(channel,account,chat,started);
CREATE INDEX usage_task ON usage_turns(task,started);
CREATE TABLE usage_steps(
 turn_id TEXT NOT NULL REFERENCES usage_turns(id) ON DELETE CASCADE,
 engine TEXT NOT NULL,session TEXT NOT NULL,generation TEXT NOT NULL,step INTEGER NOT NULL,
 model TEXT NOT NULL,input INTEGER,output INTEGER,cache_read INTEGER,cache_write INTEGER,total INTEGER,
 PRIMARY KEY(turn_id,step), UNIQUE(engine,session,generation,step)
);
CREATE TABLE usage_cursors(
 engine TEXT NOT NULL,session TEXT NOT NULL,generation TEXT NOT NULL,
 offset_bytes INTEGER NOT NULL,last_step INTEGER NOT NULL,updated INTEGER NOT NULL,
 PRIMARY KEY(engine,session)
);
CREATE TABLE usage_daily(
 started INTEGER NOT NULL,engine TEXT NOT NULL,model TEXT NOT NULL,purpose TEXT NOT NULL,
 mode TEXT NOT NULL,status TEXT NOT NULL,channel TEXT NOT NULL,account TEXT NOT NULL,
 chat TEXT NOT NULL,chat_type TEXT NOT NULL,task TEXT NOT NULL,
 calls INTEGER,failures INTEGER,reused INTEGER,elapsed INTEGER,steps INTEGER,tools INTEGER,
 input INTEGER,output INTEGER,cache_read INTEGER,cache_write INTEGER,total INTEGER,
 reports INTEGER,known_input INTEGER,known_read INTEGER,known_count INTEGER,peak INTEGER,
 PRIMARY KEY(started,engine,model,purpose,mode,status,channel,account,chat,chat_type,task)
);
`}, {version: 18, sql: `
CREATE TABLE sticker_totals(account TEXT NOT NULL, sticker TEXT NOT NULL, sends INTEGER NOT NULL, last_used INTEGER NOT NULL, PRIMARY KEY(account,sticker));
INSERT INTO sticker_totals SELECT account,sticker,count(*),max(used) FROM sticker_usage GROUP BY account,sticker;
CREATE TRIGGER track_sticker_usage AFTER INSERT ON sticker_usage BEGIN
 INSERT INTO sticker_totals VALUES(new.account,new.sticker,1,new.used)
 ON CONFLICT(account,sticker) DO UPDATE SET sends=sends+1,last_used=max(last_used,excluded.last_used);
END;
`}}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version       INTEGER PRIMARY KEY,
	applied_at_ms INTEGER NOT NULL
);`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	for _, m := range migrations {
		var exists int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE version = ?`, m.version).Scan(&exists)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: check migration v%d: %w", m.version, err)
		}

		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: begin migration v%d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: apply migration v%d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at_ms) VALUES (?, ?)`,
			m.version, time.Now().UTC().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: record migration v%d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration v%d: %w", m.version, err)
		}
	}
	return nil
}
