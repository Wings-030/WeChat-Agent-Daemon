package mcp

import (
	"testing"
	"wechat-agent-daemon/internal/runtime"
)

func TestNativeSendBoundary(t *testing.T) {
	s := NewServer(ServerOptions{})
	b := SessionBinding{ChatID: "g@chatroom", SenderID: "alice", Profile: runtime.ProfileChatPublic}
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
