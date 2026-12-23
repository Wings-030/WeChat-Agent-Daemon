package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigrationRemovesLegacyRoleColumns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version > 14 {
			break
		}
		if _, err = db.ExecContext(ctx, m.sql); err != nil {
			t.Fatalf("apply v%d: %v", m.version, err)
		}
		if _, err = db.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at_ms) VALUES(?,1)`, m.version); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.ExecContext(ctx, `
INSERT INTO sticker_usage(account,chat,sticker,used) VALUES('acc','room','x',10),('acc','room2','x',20),('else','room','x',30);
INSERT INTO chat_sessions(channel,chat_id,engine,profile,agent_session_id,model_id,last_active_at_ms,last_reply_at_ms,created_at_ms,updated_at_ms,prompt_hash)
VALUES('native','room','agy','old-a','sid-keep','model-keep',10,20,30,40,'hash-keep');
INSERT INTO schedules(id,channel,account,chat,owner,profile,prompt,cron,next_ms,status,source)
VALUES('task-keep','native','acc','group@chatroom','owner','old-a','prompt-keep','0 9 * * *',99,'pending','wechat');
INSERT INTO audit_logs(channel,chat_id,sender_id,profile,engine,tool_name,decision,reason,created_at_ms)
VALUES('native','room','sender','old-b','agy','tool-keep','allowed','reason-keep',50);
`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	stats, err := s.StickerTotals(ctx, "acc")
	if err != nil || stats["x"].Sends != 2 || stats["x"].LastUsed != 20 {
		t.Fatal(stats, err)
	}
	for _, table := range []string{"chat_sessions", "schedules", "audit_logs"} {
		rows, err := s.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			if name == "profile" {
				t.Fatalf("%s still has profile column", table)
			}
		}
		if err = rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	cs, err := s.GetChatSession(ctx, "native", "room")
	if err != nil || cs.AgentSessionID != "sid-keep" || cs.ModelID != "model-keep" || cs.PromptHash != "hash-keep" {
		t.Fatalf("chat session lost data: %+v err=%v", cs, err)
	}
	task, err := s.TaskByID(ctx, "task-keep")
	if err != nil || task.Owner != "owner" || task.Prompt != "prompt-keep" || task.Next != 99 {
		t.Fatalf("schedule lost data: %+v err=%v", task, err)
	}
	audits, err := s.ListAuditLogs(ctx, 10, "")
	if err != nil || len(audits) != 1 || audits[0].ToolName != "tool-keep" || audits[0].Reason != "reason-keep" {
		t.Fatalf("audit lost data: %+v err=%v", audits, err)
	}
}
