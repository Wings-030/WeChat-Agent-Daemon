package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreMigrationsIdempotentAndCursorsPersist(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "wxagd.db")

	s, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open #1 failed: %v", err)
	}
	if err := s.SaveCursor(ctx, ChannelCursor{
		Channel:   "weixinoc",
		AccountID: "bot-1",
		Cursor:    "42",
		SyncBuf:   "buf-xyz",
	}); err != nil {
		t.Fatalf("SaveCursor failed: %v", err)
	}
	if err := s.SaveContextToken(ctx, "weixinoc", "bot-1", "peer-1", "ctx-tok-1"); err != nil {
		t.Fatalf("SaveContextToken failed: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close #1 failed: %v", err)
	}

	s2, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open #2 failed: %v", err)
	}
	defer s2.Close()

	cur, err := s2.GetCursor(ctx, "weixinoc", "bot-1")
	if err != nil {
		t.Fatalf("GetCursor failed: %v", err)
	}
	if cur.Cursor != "42" || cur.SyncBuf != "buf-xyz" {
		t.Fatalf("unexpected persisted cursor: %+v", cur)
	}

	tok, err := s2.GetContextToken(ctx, "weixinoc", "bot-1", "peer-1")
	if err != nil || tok != "ctx-tok-1" {
		t.Fatalf("unexpected context token: %q err=%v", tok, err)
	}

	if err := s2.ClearSyncBuf(ctx, "weixinoc", "bot-1"); err != nil {
		t.Fatalf("ClearSyncBuf failed: %v", err)
	}
	cur, err = s2.GetCursor(ctx, "weixinoc", "bot-1")
	if err != nil || cur.SyncBuf != "" || cur.Cursor != "42" {
		t.Fatalf("unexpected cursor after ClearSyncBuf: %+v err=%v", cur, err)
	}

	if err := s2.ClearContextTokens(ctx, "weixinoc", "bot-1"); err != nil {
		t.Fatalf("ClearContextTokens failed: %v", err)
	}
	if _, err := s2.GetContextToken(ctx, "weixinoc", "bot-1", "peer-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after ClearContextTokens, got %v", err)
	}
}

func TestStoreInboundDedupeAndPrune(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	claimed, err := s.ClaimInbound(ctx, "native", "msg-100", "chat-1", time.Hour)
	if err != nil || !claimed {
		t.Fatalf("expected first ClaimInbound=true, got %v err=%v", claimed, err)
	}

	claimedAgain, err := s.ClaimInbound(ctx, "native", "msg-100", "chat-1", time.Hour)
	if err != nil || claimedAgain {
		t.Fatalf("expected duplicate ClaimInbound=false, got %v err=%v", claimedAgain, err)
	}

	// Different channel with same message_key must be allowed.
	claimedOther, err := s.ClaimInbound(ctx, "weixinoc", "msg-100", "chat-1", time.Hour)
	if err != nil || !claimedOther {
		t.Fatalf("expected cross-channel ClaimInbound=true, got %v err=%v", claimedOther, err)
	}

	pruned, err := s.PruneDedupe(ctx, time.Now().UTC().Add(2*time.Hour))
	if err != nil || pruned != 2 {
		t.Fatalf("expected 2 pruned records, got %d err=%v", pruned, err)
	}

	reclaimed, err := s.ClaimInbound(ctx, "native", "msg-100", "chat-1", time.Hour)
	if err != nil || !reclaimed {
		t.Fatalf("expected reclaimed=true after prune, got %v err=%v", reclaimed, err)
	}
}

func TestStoreSessionsChatLogsAndAudit(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.UpsertChatSession(ctx, ChatSession{
		Channel:        "native",
		ChatID:         "group@chatroom",
		Engine:         "agy",
		AgentSessionID: "sess-1",
		ModelID:        "gemini-4-neon-high",
		PromptHash:     "hash-1",
		LastActiveAt:   now,
		LastReplyAt:    now,
	}); err != nil {
		t.Fatalf("UpsertChatSession failed: %v", err)
	}
	cs, err := s.GetChatSession(ctx, "native", "group@chatroom")
	if err != nil || cs.AgentSessionID != "sess-1" || cs.PromptHash != "hash-1" {
		t.Fatalf("GetChatSession failed: %+v err=%v", cs, err)
	}

	sessions, err := s.ListChatSessions(ctx)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListChatSessions failed: len=%d err=%v", len(sessions), err)
	}

	// Append 3 messages, recall the 2nd.
	_, err = s.AppendChatLog(ctx, ChatLog{
		Channel: "native", ChatID: "group@chatroom", MessageID: "m1",
		SenderID: "u1", SenderName: "Alice", Direction: "incoming", Content: "first",
		OccurredAt: now.Add(-3 * time.Minute),
	})
	if err != nil {
		t.Fatalf("AppendChatLog m1: %v", err)
	}
	_, err = s.AppendChatLog(ctx, ChatLog{
		Channel: "native", ChatID: "group@chatroom", MessageID: "m2",
		SenderID: "u2", SenderName: "Bob", Direction: "incoming", Content: "oops",
		OccurredAt: now.Add(-2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("AppendChatLog m2: %v", err)
	}
	_, err = s.AppendChatLog(ctx, ChatLog{
		Channel: "native", ChatID: "group@chatroom", MessageID: "m3",
		SenderID: "u1", SenderName: "Alice", Direction: "incoming", Content: "third",
		OccurredAt: now.Add(-1 * time.Minute),
	})
	if err != nil {
		t.Fatalf("AppendChatLog m3: %v", err)
	}

	recalled, err := s.MarkChatLogRecalled(ctx, "native", "group@chatroom", "m2")
	if err != nil || recalled != 1 {
		t.Fatalf("MarkChatLogRecalled: n=%d err=%v", recalled, err)
	}

	recent, err := s.ListRecentChatLogs(ctx, "native", "group@chatroom", 10)
	if err != nil || len(recent) != 2 {
		t.Fatalf("expected 2 non-recalled logs, got %d err=%v", len(recent), err)
	}
	if recent[0].Content != "first" || recent[1].Content != "third" {
		t.Fatalf("expected chronological order [first, third], got %+v", recent)
	}

	sinceLogs, err := s.ListChatLogsSince(ctx, "native", "group@chatroom", now.Add(-2*time.Minute), 10)
	if err != nil || len(sinceLogs) != 1 || sinceLogs[0].Content != "third" {
		t.Fatalf("unexpected ListChatLogsSince: %+v err=%v", sinceLogs, err)
	}

	if _, err := s.RecordAudit(ctx, AuditLog{
		Channel: "native", ChatID: "group@chatroom", SenderID: "u1",
		Engine: "agy", ToolName: "run_command",
		Decision: "denied", Reason: "public chats forbid shell",
	}); err != nil {
		t.Fatalf("RecordAudit failed: %v", err)
	}
	audits, err := s.ListAuditLogs(ctx, 10, "denied")
	if err != nil || len(audits) != 1 || audits[0].ToolName != "run_command" {
		t.Fatalf("unexpected ListAuditLogs: %+v err=%v", audits, err)
	}

	if err := s.DeleteChatSession(ctx, "native", "group@chatroom"); err != nil {
		t.Fatalf("DeleteChatSession failed: %v", err)
	}
	if _, err := s.GetChatSession(ctx, "native", "group@chatroom"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestInboxPageAtomicityAndDispatch(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cur := ChannelCursor{Channel: "weixinoc", AccountID: "bot", SyncBuf: "next"}
	page := []Receipt{{EventKey: "one", ChatID: "alice", Payload: []byte("first")}, {ChatID: "alice", Payload: []byte("second")}}
	tokens := map[string]string{"alice": "reply-token"}
	if _, err = s.Receive(ctx, cur, page, tokens, time.Hour); err == nil {
		t.Fatal("incomplete page committed")
	}
	if _, err = s.GetCursor(ctx, cur.Channel, cur.AccountID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unexpected cursor: %v", err)
	}
	page[1].EventKey = "two"
	ids, err := s.Receive(ctx, cur, page, tokens, time.Hour)
	if err != nil || len(ids) != 2 || ids[0] == 0 || ids[1] == 0 {
		t.Fatalf("receive %v: %v", ids, err)
	}
	if token, err := s.GetContextToken(ctx, cur.Channel, cur.AccountID, "alice"); err != nil || token != "reply-token" {
		t.Fatalf("missing token: %v", err)
	}
	if saved, err := s.GetCursor(ctx, cur.Channel, cur.AccountID); err != nil || saved.SyncBuf != "next" {
		t.Fatalf("missing sync buf: %v", err)
	}
	again, err := s.Receive(ctx, cur, page, tokens, time.Hour)
	if err != nil || again[0] != 0 || again[1] != 0 {
		t.Fatalf("duplicate %v: %v", again, err)
	}
	if err = s.BeginDispatch(ctx, ids[1:]); err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, ids); err == nil {
		t.Fatal("double dispatch")
	}
	pending, err := s.Pending(ctx, cur.Channel, cur.AccountID, 0)
	if err != nil || len(pending) != 1 || pending[0].ID != ids[0] {
		t.Fatalf("wrong recovery set: %v %v", pending, err)
	}
	if err = s.FinishReceipts(ctx, ids); err != nil {
		t.Fatal(err)
	}
}

func TestAccountScopedTokensAndInboxRetention(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, bot := range []string{"one", "two"} {
		if err := s.SaveContextToken(ctx, "weixinoc", bot, "owner", bot); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ResetPollingSession(ctx, "weixinoc", "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetContextToken(ctx, "weixinoc", "one", "owner"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if tok, err := s.GetContextToken(ctx, "weixinoc", "two", "owner"); err != nil || tok != "two" {
		t.Fatal("wrong bot token", err)
	}
	ids, err := s.Receive(ctx, ChannelCursor{Channel: "native"}, []Receipt{{EventKey: "1", Payload: []byte("a")}, {EventKey: "2", Payload: []byte("b")}}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BeginDispatch(ctx, ids[:1]); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneInbox(ctx, time.Now().Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.db.QueryRow("SELECT id FROM inbound_inbox ORDER BY id").Scan(&id); err != nil || id != ids[1] {
		t.Fatal("retention", id, err)
	}
}

func TestGroupSnapshotAtIdenticalTimestamps(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	log := ChatLog{Channel: "native", ChatID: "g", OccurredAt: time.Now(), Content: "message", Direction: "incoming"}
	for range 32 {
		if _, err := s.AppendChatLog(ctx, log); err != nil {
			t.Fatal(err)
		}
	}
	logs, err := s.MissedMessages(ctx, "native", "", "g", time.Now().Add(-time.Hour), 30)
	if err != nil || len(logs) != 30 || logs[0].ID != 3 || logs[29].ID != 32 {
		t.Fatalf("wrong snapshot: %d %v", len(logs), err)
	}
	if _, err = s.AppendChatLog(ctx, log); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordReply(ctx, "native", "g", logs[29].ID); err != nil {
		t.Fatal(err)
	}
	logs, err = s.MissedMessages(ctx, "native", "", "g", time.Now().Add(-time.Hour), 30)
	if err != nil || len(logs) != 1 || logs[0].ID != 33 {
		t.Fatal("lost arrival", err)
	}
}

func TestGroupWindowAfterReply(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.RecordReply(ctx, "native", "g", 1); err != nil {
		t.Fatal(err)
	}
	for i, account := range []string{"a", "a", "b", "a"} {
		at := time.Now()
		if i == 1 {
			at = at.Add(-time.Hour)
		}
		if _, err = s.AppendChatLog(ctx, ChatLog{Channel: "native", AccountID: account, ChatID: "g", OccurredAt: at, Direction: "incoming"}); err != nil {
			t.Fatal(err)
		}
	}
	logs, err := s.MissedMessages(ctx, "native", "a", "g", time.Now().Add(-30*time.Minute), 30)
	if err != nil || len(logs) != 1 || logs[0].ID != 4 {
		t.Fatal(logs, err)
	}
}

func TestDispatchRestartBoundary(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cur := ChannelCursor{Channel: "native", AccountID: "a"}
	page := []Receipt{{EventKey: "pending", ChatID: "same", Payload: []byte("keep")}, {EventKey: "started", ChatID: "same", Payload: []byte("never replay")}}
	ids, err := db.Receive(ctx, cur, page, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.AdmitReceipt(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	if err = db.BeginDispatch(ctx, ids[1:]); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, account := range []string{"b", "a"} {
		rows, err := db.Pending(ctx, cur.Channel, account, 0)
		if err != nil {
			t.Fatal(err)
		}
		if account == "b" {
			if len(rows) != 0 {
				t.Fatal("receipt crossed accounts")
			}
			continue
		}
		if len(rows) != 1 || rows[0].ID != ids[0] || !rows[0].Admitted || string(rows[0].Payload) != "keep" {
			t.Fatalf("replay: %+v", rows)
		}
	}
	if err = db.BeginDispatch(ctx, ids[1:]); err == nil {
		t.Fatal("started receipt dispatched twice")
	}
}
