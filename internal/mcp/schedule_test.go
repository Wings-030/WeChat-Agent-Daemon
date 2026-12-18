package mcp

import (
	"testing"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

func TestScheduleToolsScope(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "account"
	s := NewServer(ServerOptions{State: db, Config: func() *config.Config { return c }})
	b := SessionBinding{Channel: "native", ChatID: "g@chatroom", SenderID: "u", Profile: runtime.ProfileChatPublic, Capabilities: DefaultP0Capabilities()}
	if s.isToolPermitted(b, "schedule_create") {
		t.Fatal("implicit group access")
	}
	c.Security.ScheduleChats = []string{b.ChatID}
	if !s.isToolPermitted(b, "schedule_create") {
		t.Fatal("missing grant")
	}
	out, _, err := s.callSchedule(ctx, b, "schedule_create", map[string]any{"cron": "0 9 * * *", "prompt": "meeting"})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(scheduler.Task).ID
	other := b
	other.SenderID = "v"
	if _, _, err = s.callSchedule(ctx, other, "schedule_delete", map[string]any{"id": id}); err == nil {
		t.Fatal("foreign deletion")
	}
	if _, _, err = s.callSchedule(ctx, b, "schedule_delete", map[string]any{"id": id}); err != nil {
		t.Fatal(err)
	}
	c.Security.ScheduleChats = nil
	if s.isToolPermitted(b, "schedule_list") {
		t.Fatal("grant survived revocation")
	}
}
