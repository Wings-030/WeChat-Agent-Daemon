package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

type voiceFake struct {
	fakeGateway
	status string
	voices int
}

func (g *voiceFake) SendVoice(_ context.Context, channel, chat string, audio []byte, valid func() bool) (SendResult, error) {
	if channel != "native" || chat != "chat" || string(audio) != "ID3mock" || !valid() {
		return SendResult{}, context.Canceled
	}
	g.voices++
	return SendResult{Status: g.status}, nil
}

func TestVoiceDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, status, text      string
		requests, voices, texts int
		fail                    bool
	}{
		{"success", "sent", "**你好**", 1, 1, 0, false},
		{"long", "sent", "一二三", 0, 0, 1, false},
		{"empty", "sent", "[笑]", 0, 0, 1, false},
		{"synthesis", "sent", "你好", 1, 0, 1, false},
		{"rejected", "failed", "你好", 1, 1, 1, false},
		{"uncertain", "unknown", "你好", 1, 1, 0, true},
		{"revoked", "sent", "你好", 1, 0, 0, true},
		{"secret", "sent", "密码：123", 0, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			var revoked atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if tc.name == "revoked" {
					revoked.Store(true)
				}
				if tc.name == "synthesis" {
					w.WriteHeader(500)
					return
				}
				w.Write([]byte("ID3mock"))
			}))
			defer srv.Close()
			cfg := config.Default()
			c := &cfg.Peripherals.TTS
			c.BaseURL = srv.URL
			c.APIKey = "mock"
			c.ReferenceID = "voice"
			c.MaxChars = 2
			st, err := store.Open(t.Context(), ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			g := &voiceFake{status: tc.status}
			s := NewServer(ServerOptions{Gateway: g, State: st, Config: func() *config.Config { return cfg }})
			b := SessionBinding{
				TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: false},
				ChatID:          "chat",
				Capabilities:    Capabilities{SendVoice: true, SendText: true},
				Valid:           func() bool { return !revoked.Load() },
			}
			var outcomes []error
			b.Hooks.OnDelivery = func(err error) { outcomes = append(outcomes, err) }
			const tool = "wechat_send_voice"
			if s.isToolPermitted(b, tool) {
				t.Fatal("disabled")
			}
			c.Enabled = true
			if !s.executeToolCall(t.Context(), b, tool, map[string]any{"text": "好", "chat_id": "other"}).IsError {
				t.Fatal("cross chat")
			}
			args := map[string]any{"text": tc.text}
			res := s.executeToolCall(t.Context(), b, tool, args)
			if tc.voices+tc.texts > 0 && (len(outcomes) != 1 || (outcomes[0] != nil) != tc.fail) {
				t.Fatal(outcomes)
			}
			if res.IsError != tc.fail || int(requests.Load()) != tc.requests || g.voices != tc.voices || len(g.sentTexts) != tc.texts {
				t.Fatal(res, requests.Load(), g.voices, g.sentTexts)
			}
			if tc.name == "success" {
				res = s.executeToolCall(t.Context(), b, tool, args)
				if res.IsError || requests.Load() != 1 || len(g.sentTexts) != 1 || g.voices != 1 || len(outcomes) != 2 {
					t.Fatal("cooldown")
				}
				// Cross-chat fallback uses the recipient's cooldown and never replies to the group.
				b.Admin = true
				b.SenderID = "owner"
				b.ChatID = "g@chatroom"
				args["chat_id"] = "chat"
				res = s.executeToolCall(t.Context(), b, tool, args)
				if res.IsError || requests.Load() != 1 || len(g.sentTexts) != 2 || g.voices != 1 || g.sentTexts[1].ChatID != "chat" || len(outcomes) != 2 {
					t.Fatal("cooldown")
				}
			}
		})
	}
}
