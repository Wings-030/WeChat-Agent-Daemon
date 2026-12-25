package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
)

type targetedChannel struct {
	channel.Channel
	sent []mcp.SendTextRequest
}

func (c *targetedChannel) Name() string { return "native" }
func (c *targetedChannel) GroupTarget(ctx context.Context, account, chat, sender, mode string, ids []string) (mcp.SendTextRequest, error) {
	return mcp.SendTextRequest{ChatID: chat, MentionUserIDs: []string{sender}}, nil
}
func (c *targetedChannel) SendText(ctx context.Context, req mcp.SendTextRequest) (mcp.SendResult, error) {
	c.sent = append(c.sent, req)
	if req.Text == "unknown" {
		return mcp.SendResult{}, nil
	}
	return mcp.SendResult{Status: "accepted"}, nil
}
func TestGroupTurnFirstTextOnly(t *testing.T) {
	ch := &targetedChannel{}
	e := Engine{channels: channel.NewRegistry()}
	e.channels.Register(ch)
	send := e.groupReply(DebouncedBatch{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "speaker"}, IsGroup: true, ChatID: "g@chatroom"}, "mention", func() bool { return true })
	for _, text := range []string{"tool", "bubble", "unknown", "stop"} {
		_, _ = send(t.Context(), text)
	}
	if len(ch.sent) != 3 || ch.sent[0].MentionUserIDs[0] != "speaker" || len(ch.sent[1].MentionUserIDs) != 0 {
		t.Fatal(ch.sent)
	}
}

func TestNativeGroupQuoteFallback(t *testing.T) {
	const note = `"type":49,"appMessageType":24,"serverId":"42"`
	const text = `"type":1,"serverId":"42"`
	const unsupported = "unsupported_quote_type"
	for _, tc := range []struct {
		name, source, mode, want        string
		status                          int
		code                            string
		recall, poll, rejectPlain, fail bool
	}{
		{name: "note", source: note, mode: "quote", want: "plain"},
		{name: "explicit mention", source: note, mode: "mention", want: "mention"},
		{name: "unknown app", source: `"type":49,"appMessageType":999,"serverId":"42"`, mode: "quote", want: "plain"},
		{name: "no server ID", source: `"type":1`, mode: "quote", want: "plain"},
		{name: "link", source: `"type":49,"appMessageType":5,"serverId":"42"`, mode: "quote", want: "quote"},
		{name: "rejected before queue", source: text, mode: "quote", status: 400, code: unsupported, want: "quote,plain"},
		{name: "recalled before fallback", source: text, mode: "quote", status: 400, code: unsupported, recall: true, want: "quote", fail: true},
		{name: "plain also fails", source: text, mode: "quote", status: 400, code: unsupported, rejectPlain: true, want: "quote,plain", fail: true},
		{name: "unavailable", source: text, mode: "quote", status: 404, code: "quote_target_unavailable", want: "quote", fail: true},
		{name: "unrelated rejection", source: text, mode: "quote", status: 400, code: "invalid_request", want: "quote", fail: true},
		{name: "unknown outcome", source: text, mode: "quote", status: 502, code: unsupported, want: "quote", fail: true},
		{name: "poll rejected", source: text, mode: "quote", status: 400, code: unsupported, poll: true, want: "quote", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []string
			var logs strings.Builder
			var firstKey string
			reject := func(w http.ResponseWriter) {
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"error":{"code":%q,"reason":"private detail"}}`, tc.code)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/accounts/a/groups/g@chatroom/members/u":
					fmt.Fprint(w, `{"state":"present","groupId":"g@chatroom","member":{"id":"u"}}`)
				case "/v1/accounts/a/messages/m":
					extra := ""
					if tc.recall && len(sent) != 0 {
						extra = `,"recall":{}`
					}
					fmt.Fprintf(w, `{"id":"m","threadId":"g@chatroom","senderId":"u","direction":"incoming",%s%s}`, tc.source, extra)
				case "/v1/accounts/a/sends":
					var body struct {
						Text, ThreadID string
						Quote          *struct{ MessageID string }
						Mentions       *struct{ UserIDs []string }
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.ThreadID != "g@chatroom" || body.Text != "reply" {
						t.Error("wrong text or destination")
					}
					key := r.Header.Get("Idempotency-Key")
					if key == "" || key == firstKey {
						t.Error("missing or reused idempotency key")
					}
					firstKey = key
					switch {
					case body.Quote != nil && body.Quote.MessageID == "m" && body.Mentions == nil:
						sent = append(sent, "quote")
					case body.Mentions != nil && strings.Join(body.Mentions.UserIDs, ",") == "u" && body.Quote == nil:
						sent = append(sent, "mention")
					case body.Quote == nil && body.Mentions == nil:
						sent = append(sent, "plain")
					default:
						t.Error("unexpected targeting")
					}
					switch {
					case tc.poll:
						fmt.Fprint(w, `{"id":"job","status":"queued"}`)
					case tc.status != 0 && (len(sent) == 1 || tc.rejectPlain):
						reject(w)
					default:
						fmt.Fprint(w, `{"id":"ok","status":"accepted"}`)
					}
				case "/v1/accounts/a/sends/job":
					reject(w)
				default:
					t.Error("unexpected request", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			e := Engine{channels: channel.NewRegistry()}
			e.channels.Register(native.New(native.Options{
				Config: config.NativeChannelConfig{Enabled: true, BaseURL: srv.URL, AccountID: "a"},
				Logger: slog.New(slog.NewTextHandler(&logs, nil)),
			}))
			b := DebouncedBatch{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "u"},
				AccountID: "a", IsGroup: true, ChatID: "g@chatroom", Items: []DebouncedItem{{MessageID: "older"}, {MessageID: "m"}}}
			send := e.groupReply(b, tc.mode, func() bool { return true })
			res, err := send(t.Context(), "reply")
			if (err != nil) != tc.fail || strings.Join(sent, ",") != tc.want || (!tc.fail && res.Status != "accepted") {
				t.Fatal(sent, res, err)
			}
			if strings.Contains(logs.String(), "private detail") || (tc.status == 400 && tc.code == unsupported && !tc.poll && !strings.Contains(logs.String(), unsupported)) {
				t.Fatal(logs.String())
			}
		})
	}
}

func TestGroupToolPreservesExplicitDestination(t *testing.T) {
	ch := &targetedChannel{}
	e := Engine{channels: channel.NewRegistry(), cfgFn: config.Default}
	e.channels.Register(ch)
	batch := DebouncedBatch{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "owner"}, IsGroup: true, ChatID: "g@chatroom"}
	valid := func() bool { return true }
	h := mcp.TurnHooks{Text: e.groupReply(batch, "mention", valid)}
	d := e.newDelivery(t.Context(), &runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: true}, ChatID: batch.ChatID}, "bot", valid, &h)
	for _, target := range []string{"friend", "other@chatroom", batch.ChatID} {
		_, err := h.SendText(t.Context(), mcp.SendTextRequest{ChatID: target, Text: "hello"})
		if err != nil {
			t.Fatal(err)
		}
		last := ch.sent[len(ch.sent)-1]
		local := target == batch.ChatID
		if last.ChatID != target || (len(last.MentionUserIDs) > 0) != local || d.wrote != local {
			t.Fatal(ch.sent, d.wrote)
		}
	}
	if len(ch.sent) != 3 {
		t.Fatal(ch.sent)
	}
}

func TestGroupReplyModePrecedence(t *testing.T) {
	access := config.AccessConfig{GroupReply: "quote", GroupReplies: map[string]string{"room": "mention"}}
	if mode := groupReplyMode(access, "other", false); mode != "quote" {
		t.Fatal(mode)
	}
	if mode := groupReplyMode(access, "room", false); mode != "mention" {
		t.Fatal(mode)
	}
	batch := DebouncedBatch{Items: []DebouncedItem{{Kind: channel.KindPat, Mention: true, MessageID: "first"}, {Kind: channel.KindPat, Mention: true, MessageID: "last"}, {Kind: channel.KindText}}}
	pat := batch.directedPat()
	if pat == nil || pat.MessageID != "last" || groupReplyMode(access, "room", pat != nil) != "plain" {
		t.Fatal(pat)
	}
}
