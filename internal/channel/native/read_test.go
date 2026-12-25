package native

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
)

func TestNotePreviewOnInboundAndMessageReads(t *testing.T) {
	const note = `{"accountId":"a","threadId":"g@chatroom","id":"n","senderId":"u","direction":"incoming","type":49,"appMessageType":24,
		"summary":{"kind":"note","title":"行程","excerpt":"第一天\n第二天…"},"body":"[Note]\n行程\n第一天\n第二天…","content":"private raw data"}`
	a, _ := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/a/messages/n":
			io.WriteString(w, note)
		case "/v1/accounts/a/threads/g@chatroom/messages":
			io.WriteString(w, `{"items":[`+note+`]}`)
		case "/v1/accounts/a/threads/other/messages":
			io.WriteString(w, `{"items":[{"accountId":"b","threadId":"other","type":49,"appMessageType":24,"body":"private"}]}`)
		default:
			t.Error("unexpected request", r.URL)
			http.NotFound(w, r)
		}
	})
	ctx := t.Context()
	var ev channel.InboundEvent
	event := nativeEvent{Cursor: "1", Kind: "message.committed", Payload: json.RawMessage(`{"messageId":"n","threadId":"g@chatroom"}`)}
	if err := a.handleNativeEvent(ctx, event, func(_ context.Context, item channel.InboundEvent) { ev = item }); err != nil {
		t.Fatal(err)
	}
	if ev.Kind != channel.KindNote || !ev.IsGroup || ev.MentionsSelf || len(ev.PendingMedia) != 0 || len(ev.Attachments) != 0 ||
		!strings.Contains(ev.Text, "preview only") || !strings.HasSuffix(ev.Text, "\n行程\n第一天\n第二天…") ||
		strings.Count(ev.Text, "行程") != 1 || strings.Contains(ev.Text, "private") {
		t.Fatal(ev)
	}
	got, err := a.GetMessage(ctx, ev.ChatID, ev.MessageID)
	if err != nil || got.Type != "note" || got.Text != ev.Text {
		t.Fatal(got, err)
	}
	for _, query := range []string{"", "行程"} {
		items, err := a.searchMessages(ctx, ev.ChatID, 10, query)
		if err != nil || len(items) != 1 || items[0].Type != "note" || items[0].Text != ev.Text {
			t.Fatal(items, err)
		}
	}
	if msg, err := a.GetMessage(ctx, "other", "n"); err == nil || msg.Text != "" {
		t.Fatal("cross-chat note", msg, err)
	}
	if items, err := a.ListMessages(ctx, "other", 10); err == nil || len(items) != 0 {
		t.Fatal("cross-account note", items, err)
	}
	_, err = a.NativeAction(ctx, mcp.NativeRequest{Tool: "wechat_download_media", Chat: ev.ChatID, ID: "n", Valid: func() bool { return true }})
	var gw *mcp.GatewayError
	if !errors.As(err, &gw) || gw.Code != "unsupported" {
		t.Fatal(err)
	}
}

func TestNotePreviewFallbacks(t *testing.T) {
	for _, tc := range []struct{ fields, suffix string }{
		{`"summary":{"kind":"note","title":"标题","excerpt":"标题"},"body":"ignored"`, "\n标题"},
		{`"summary":{"kind":"note","excerpt":"只有摘要"}`, "\n只有摘要"},
		{`"body":"[Note]\n旧版摘要"`, "\n旧版摘要"},
		{`"body":"[Note]","content":"ignored"`, "preview unavailable]"},
		{`"content":"ignored"`, "preview unavailable]"},
	} {
		var m nativeMessage
		if err := json.Unmarshal([]byte(`{"type":49,"appMessageType":24,`+tc.fields+`}`), &m); err != nil {
			t.Fatal(err)
		}
		text := m.resolvedText()
		if !strings.HasSuffix(text, tc.suffix) || strings.Contains(text, "ignored") || strings.Contains(text, "[Note]") || strings.Count(text, "标题") > 1 {
			t.Fatal(tc, text)
		}
		m.Recall = &struct{}{}
		if m.resolvedText() != "" {
			t.Fatal("recalled note exposed")
		}
		m.Recall, m.Deleted = nil, true
		if m.resolvedText() != "" {
			t.Fatal("deleted note exposed")
		}
		m.Deleted, m.AppMessageType, m.Body = false, 5, "link"
		if m.kind() != channel.KindOther || m.resolvedText() != "link" {
			t.Fatal("unrelated app message treated as a note")
		}
	}
}

func TestContactNameResolvesDirectoryDisplayName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/a/contacts/c1" {
			io.WriteString(w, `{"id":"c1","displayName":"陈小雨","nickname":"rain","roomDisplayName":""}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{Enabled: true, AccountID: "a", BaseURL: srv.URL}})
	if got := a.ContactName(t.Context(), "c1"); got != "陈小雨" {
		t.Fatalf("unexpected name: %q", got)
	}
	if got := a.ContactName(t.Context(), "missing"); got != "" {
		t.Fatalf("unknown contact should be empty, got %q", got)
	}
}
