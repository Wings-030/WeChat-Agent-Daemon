package mcp

import (
	"context"
	"testing"

	"wechat-agent-daemon/internal/runtime"
)

func TestAdminToolBoundary(t *testing.T) {
	s := NewServer(ServerOptions{})
	active := true
	calls := 0
	b := SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "owner", Admin: true},
		ChatID:          "owner",
		Hooks: TurnHooks{Admin: &AdminTurn{
			Write: "wechat_accept_friend", Valid: func() bool { return active }, Call: func(context.Context, string, string, string) (any, error) { calls++; return "ok", nil },
		}},
	}
	if !s.isToolPermitted(b, "wechat_accept_friend") || s.isToolPermitted(b, "wechat_add_friend") || s.isToolPermitted(b, "wechat_update_profile") {
		t.Fatal("tool grant")
	}
	s.executeToolCall(t.Context(), b, "wechat_accept_friend", map[string]any{"id": "another"})
	if calls != 0 {
		t.Fatal("target injection")
	}
	s.executeToolCall(t.Context(), b, "wechat_accept_friend", nil)
	if calls != 1 {
		t.Fatal("bound operation")
	}
	active = false
	if s.isToolPermitted(b, "wechat_contacts") {
		t.Fatal("stale grant")
	}
	active = true
	b.Admin = false
	if s.isToolPermitted(b, "wechat_contacts") {
		t.Fatal("public")
	}
}

func TestGroupAdminBoundTools(t *testing.T) {
	s := NewServer(ServerOptions{})
	b := SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "owner", Admin: true},
		ChatID:          "g@chatroom",
		Hooks:           TurnHooks{Admin: &AdminTurn{Write: "wechat_accept_friend", Valid: func() bool { return true }}},
	}
	if !s.isToolPermitted(b, "wechat_accept_friend") {
		t.Fatal("administrator ID in a group keeps admin tools")
	}
	b.Admin = false
	if s.isToolPermitted(b, "wechat_accept_friend") {
		t.Fatal("grant leaked")
	}
}
