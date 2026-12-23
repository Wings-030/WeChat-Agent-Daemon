package mcp

import (
	"testing"

	"wechat-agent-daemon/internal/runtime"
)

func TestNativeSendBoundary(t *testing.T) {
	s := NewServer(ServerOptions{})
	b := SessionBinding{TurnPermissions: runtime.TurnPermissions{SenderID: "alice", Admin: false}, ChatID: "g@chatroom"}
	for _, tc := range []struct {
		tool string
		args map[string]any
		ok   bool
	}{
		{"send_share", map[string]any{"url": "javascript:bad", "title": "x"}, false},
		{"send_share", map[string]any{"url": "https://example.com", "title": "x"}, true},
		{"send_contact_card", map[string]any{"contact_id": "bob"}, false},
		{"pat", map[string]any{"user_id": "a", "chat_id": "other"}, false},
		{"group_note", map[string]any{"text": "yes", "title": "topic"}, true},
		{"group_note", map[string]any{"text": "yes", "join_message_id": "m"}, true},
		{"group_note", map[string]any{"text": "yes", "title": "topic", "join_message_id": "m"}, false},
	} {
		r := NativeRequest{Tool: "wechat_" + tc.tool}
		if err := s.buildSend(b, &r, tc.args); (err == nil) != tc.ok || err == nil && r.Body["threadId"] != b.ChatID {
			t.Fatal(tc, err)
		}
	}
}

func TestDirectPatRecipient(t *testing.T) {
	s := NewServer(ServerOptions{})
	b := SessionBinding{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "peer"}, ChatID: "peer"}
	for _, id := range []string{"peer", "other"} {
		r := NativeRequest{Tool: "wechat_pat"}
		err := s.buildSend(b, &r, map[string]any{"user_id": id})
		if (err == nil) != (id == "peer") || err == nil && (r.Chat != "peer" || r.Body["userId"] != "peer" || r.Body["kind"] != "pat") {
			t.Fatal(id, r, err)
		}
	}
}

func TestAdminSenderTargets(t *testing.T) {
	s := &Server{}
	for _, b := range []SessionBinding{
		{TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: true, SenderID: "owner"}, ChatID: "owner"},
		{TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: true, SenderID: "owner"}, ChatID: "g@chatroom"},
		{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "owner"}, ChatID: "owner"},
		{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "other"}, ChatID: "g@chatroom"},
		{TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: true, SenderID: "webui_admin"}, ChatID: "owner"},
	} {
		r := NativeRequest{Tool: "wechat_pat"}
		err := s.buildSend(b, &r, map[string]any{"chat_id": "other@chatroom", "user_id": "member"})
		want := b.Admin && b.SenderID == "owner"
		if (err == nil) != want || want && (r.Chat != "other@chatroom" || r.Body["threadId"] != r.Chat) {
			t.Fatal(b, r, err)
		}
		if s.buildSend(b, &r, map[string]any{"chat_id": "another", "user_id": "member"}) == nil {
			t.Fatal("wrong DM peer")
		}
	}
}
