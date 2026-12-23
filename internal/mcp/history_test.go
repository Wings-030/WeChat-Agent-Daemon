package mcp

import (
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func TestHistoryScopeAndPaging(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem, err := memory.Open(ctx, ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "a"
	s := NewServer(ServerOptions{State: db, Memory: mem, Config: func() *config.Config { return cfg }})
	chat := "g@chatroom"
	a := memory.Audience{Window: memory.Window("native", "a", chat), Group: true, Person: "alice", Source: "gone", Text: "我喜欢抹茶"}
	b := SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "alice", Admin: false},
		ChatID:          chat,
		Valid:           func() bool { return true },
		Audience:        &a,
		Capabilities:    DefaultP0Capabilities(),
	}
	at := time.Now().Truncate(time.Second)
	add := func(account, group, text string) {
		if _, err := db.AppendChatLog(ctx, store.ChatLog{AccountID: account, Channel: "native", ChatID: group, SenderName: "alice", MessageID: text, Content: text, OccurredAt: at, Direction: "incoming", Recalled: text == "recalled"}); err != nil {
			t.Fatal(err)
		}
	}
	add("a", chat, "pre-reset")
	if err = db.ResetHistory(ctx, "native", chat, 0); err != nil {
		t.Fatal(err)
	}
	add("a", chat, "first")
	add("a", chat, "second")
	add("b", chat, "other account")
	add("a", "else@chatroom", "other group")
	add("a", chat, "recalled")
	draft := b
	draft.DraftOnly = true
	draft.Capabilities.SendText = true
	if !s.isToolPermitted(draft, "wechat_group_history") || !s.isToolPermitted(draft, "memory_search") || s.isToolPermitted(draft, "memory_save") || s.isToolPermitted(draft, "wechat_send_text") {
		t.Fatal("draft tool scope")
	}
	if !s.isToolPermitted(b, "wechat_group_history") {
		t.Fatal("tool missing")
	}
	read := func(args map[string]any) historyPage {
		t.Helper()
		out, _, err := s.groupHistory(ctx, b, args)
		if err != nil {
			t.Fatal(err)
		}
		return out.(historyPage)
	}
	one := read(map[string]any{"limit": float64(1)})
	if len(one.Messages) != 1 || one.Messages[0].Text != "second" || one.Next == 0 {
		t.Fatal(one)
	}
	two := read(map[string]any{"before": float64(one.Next)})
	if len(two.Messages) != 1 || two.Messages[0].Text != "first" || two.Next != 0 {
		t.Fatal(two)
	}
	if got := read(map[string]any{"keyword": "irs", "since": at.Format(time.RFC3339)}); len(got.Messages) != 1 {
		t.Fatal(got)
	}
	if got := read(map[string]any{"until": at.Format(time.RFC3339)}); len(got.Messages) != 0 {
		t.Fatal(got)
	}
	if _, _, err = s.groupHistory(ctx, b, map[string]any{"chat_id": "x"}); err == nil {
		t.Fatal("target override")
	}
	add("a", chat, "gone")
	fact, err := mem.Remember(ctx, a, a.Text)
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Delete(ctx, a.Access(), fact.ID, a.Person); err != nil {
		t.Fatal(err)
	}
	if got := read(nil); len(got.Messages) != 2 {
		t.Fatal(got)
	}
	scheduled := runtime.SessionSpec{
		TurnPermissions: runtime.ProactivePermissions("native", true, false),
		Purpose:         "scheduled", ChatID: chat, Audience: &a, Valid: b.Valid,
	}
	s.AttachTurn(ctx, &scheduled, b.Capabilities, TurnHooks{})
	token, _, release, err := scheduled.BindMCP("")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	task := s.sessions[token]
	result, _, err := s.groupHistory(ctx, task, map[string]any{"chat_id": "else@chatroom"})
	if err != nil || len(result.(historyPage).Messages) != 1 || task.IsNativeAdmin() {
		t.Fatal("scheduled administrator cross-group read", result, err)
	}
	groupAdmin := b
	groupAdmin.Admin = true
	other, _, err := s.groupHistory(ctx, groupAdmin, map[string]any{"chat_id": "else@chatroom"})
	if err != nil || len(other.(historyPage).Messages) != 1 || other.(historyPage).Messages[0].Text != "other group" {
		t.Fatal(other, err)
	}
	if _, _, err := s.groupHistory(ctx, b, map[string]any{"chat_id": "else@chatroom"}); err == nil {
		t.Fatal("next speaker inherited group admin")
	}
	dm := b
	dm.ChatID = "alice"
	dm.Audience = &memory.Audience{Window: memory.Window("native", "a", "alice")}
	args := map[string]any{"chat_id": chat}
	if _, _, err := s.groupHistory(ctx, dm, args); err == nil {
		t.Fatal("public cross-group read")
	}
	dm.Admin = true
	page, _, err := s.groupHistory(ctx, dm, args)
	if err != nil || len(page.(historyPage).Messages) != 2 {
		t.Fatal("cross-group isolation", page, err)
	}
	if _, _, err := s.groupHistory(ctx, dm, map[string]any{"chat_id": "private"}); err == nil {
		t.Fatal("non-group target")
	}
	cfg.Channels.Native.AccountID = "b"
	if s.isToolPermitted(b, "wechat_group_history") {
		t.Fatal("binding changed")
	}
}
