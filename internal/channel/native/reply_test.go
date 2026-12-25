package native

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/mcp"
)

func TestBatchTarget(t *testing.T) {
	a, _ := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/a/groups/g@chatroom/members/u":
			fmt.Fprint(w, `{"state":"present","groupId":"g@chatroom","member":{"id":"u"}}`)
		case "/v1/accounts/a/messages/old":
			fmt.Fprint(w, `{"id":"old","threadId":"g@chatroom","senderId":"u","serverId":"1","type":1,"direction":"incoming"}`)
		case "/v1/accounts/a/messages/new":
			fmt.Fprint(w, `{"id":"new","threadId":"g@chatroom","senderId":"u","serverId":"2","direction":"incoming","recall":{}}`)
		default:
			t.Error(r.URL.Path)
		}
	})
	for _, mode := range []string{"quote", "mention", "plain"} {
		req, e := a.GroupTarget(t.Context(), "a", "g@chatroom", "u", mode, []string{"old", "new"})
		if e != nil || req.ChatID != "g@chatroom" || (req.QuoteMessageID == "old") != (mode == "quote") || (len(req.MentionUserIDs) == 1) != (mode == "mention") {
			t.Fatal(req, e)
		}
	}
	if _, err := a.GroupTarget(t.Context(), "a", "g@chatroom", "u", "plain", []string{"new"}); err == nil {
		t.Fatal("plain reply to recalled message")
	}
}

func TestTextQuoteTargets(t *testing.T) {
	for _, typ := range []int{1, 3, 34, 42, 43, 47, 48} {
		if !(nativeMessage{Type: typ, ServerID: "42"}).canQuote() {
			t.Errorf("expected quotable type %d", typ)
		}
	}
	for _, sub := range []int{1, 3, 4, 5, 6, 8, 19, 51, 57, 87} {
		if !(nativeMessage{Type: 49, AppMessageType: sub, ServerID: "42"}).canQuote() {
			t.Errorf("expected quotable app message %d", sub)
		}
	}
	for _, id := range []string{"", "0", "01", "-1", "bad", "18446744073709551616"} {
		if (nativeMessage{Type: 1, ServerID: id}).canQuote() {
			t.Errorf("accepted invalid server ID %q", id)
		}
	}
}

func TestPatSenderAndReply(t *testing.T) {
	const pat = `{"id":"pat","threadId":"g@chatroom","direction":"incoming","serverId":"42","type":49,"appMessageType":62,"summary":{"kind":"pat","fromId":"u","pattedId":"me","targetsSelf":true}}`
	a, _ := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/a/groups/g@chatroom/members/u":
			fmt.Fprint(w, `{"state":"present","groupId":"g@chatroom","member":{"id":"u"}}`)
		case "/v1/accounts/a/messages/pat":
			fmt.Fprint(w, pat)
		default:
			t.Error(r.URL.Path)
		}
	})
	var m nativeMessage
	if err := json.Unmarshal([]byte(pat), &m); err != nil {
		t.Fatal(err)
	}
	convert := func() channel.InboundEvent { return a.convertMessage(t.Context(), nativeEvent{}, m, "incoming") }
	ev := convert()
	if ev.Kind != channel.KindPat || !ev.MentionsSelf || ev.SenderID != "u" || ev.Text != "[Pat] Group member u patted you." {
		t.Fatal(ev)
	}
	for _, mode := range []string{"quote", "mention", "plain"} {
		req, err := a.GroupTarget(t.Context(), "a", "g@chatroom", "u", mode, []string{"pat"})
		if err != nil || req.ChatID != "g@chatroom" || req.QuoteMessageID != "" || len(req.MentionUserIDs) != 0 {
			t.Fatalf("%s: %+v, %v", mode, req, err)
		}
	}
	m.SenderID = "someone_else"
	if convert().MentionsSelf {
		t.Fatal("conflicting sender")
	}
	m.SenderID = ""
	m.Direction = "outgoing"
	if ev := convert(); !ev.IsFromSelf || ev.MentionsSelf {
		t.Fatal(ev)
	}
	m.Direction = "incoming"
	m.Summary.TargetsSelf = false
	m.Body = "Gemini 拍了拍你"
	if convert().MentionsSelf {
		t.Fatal("peer pat woke bot")
	}
	m.Summary = nil
	if convert().MentionsSelf {
		t.Fatal("missing target")
	}
	m.Type = 1
	if ev := convert(); ev.MentionsSelf || ev.Kind != channel.KindText {
		t.Fatal(ev)
	}
}

func TestDirectPatTarget(t *testing.T) {
	a := &Adapter{}
	var m nativeMessage
	if err := json.Unmarshal([]byte(`{"threadId":"peer","senderId":"peer","type":49,"appMessageType":62,"body":"nickname patted me","summary":{"kind":"pat","fromId":"peer","pattedId":"me","targetsSelf":true}}`), &m); err != nil {
		t.Fatal(err)
	}
	convert := func() channel.InboundEvent { return a.convertMessage(t.Context(), nativeEvent{}, m, "incoming") }
	if ev := convert(); !ev.MentionsSelf || ev.IsGroup || ev.SenderID != "peer" || ev.Text != m.Body {
		t.Fatal(ev)
	}
	m.Direction = "outgoing"
	if convert().MentionsSelf {
		t.Fatal("outgoing pat")
	}
	m.Direction = "incoming"
	m.Summary.TargetsSelf = false
	if convert().MentionsSelf {
		t.Fatal("wrong target")
	}
	m.Summary.TargetsSelf = true
	m.ThreadID = "another"
	if convert().MentionsSelf {
		t.Fatal("wrong DM")
	}
	m.ThreadID = "peer"
	m.Summary = nil
	if convert().MentionsSelf {
		t.Fatal("unverified pat")
	}
}

func TestGroupPatMembershipBeforeSend(t *testing.T) {
	sends := 0
	a, _ := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/a/groups/g@chatroom/members/u":
			fmt.Fprint(w, `{"state":"present","groupId":"g@chatroom","member":{"id":"u"}}`)
		case "/v1/accounts/a/groups/g@chatroom/members/v":
			fmt.Fprint(w, `{"state":"absent","groupId":"g@chatroom"}`)
		case "/v1/accounts/a/sends":
			sends++
			fmt.Fprint(w, `{"id":"x","status":"accepted"}`)
		default:
			t.Error(r.URL.Path)
		}
	})
	for _, id := range []string{"v", "u"} {
		_, err := a.NativeAction(t.Context(), mcp.NativeRequest{Tool: "wechat_pat", Chat: "g@chatroom", Body: map[string]string{"threadId": "g@chatroom", "kind": "pat", "userId": id}, Valid: func() bool { return true }})
		if (err == nil) != (id == "u") {
			t.Fatal(id, err)
		}
	}
	if sends != 1 {
		t.Fatal(sends)
	}
}
