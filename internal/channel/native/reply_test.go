package native

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"wechat-agent-daemon/internal/channel"
)

func TestBatchTarget(t *testing.T) {
	a, _ := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/a/groups/g@chatroom/members/u":
			fmt.Fprint(w, `{"state":"present","groupId":"g@chatroom","member":{"id":"u"}}`)
		case "/v1/accounts/a/messages/old":
			fmt.Fprint(w, `{"id":"old","threadId":"g@chatroom","senderId":"u","serverId":"1","direction":"incoming"}`)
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
	req, err := a.GroupTarget(t.Context(), "a", "g@chatroom", "u", "quote", []string{"pat"})
	if err != nil || req.QuoteMessageID != "" || len(req.MentionUserIDs) != 1 || req.MentionUserIDs[0] != "u" {
		t.Fatal(req, err)
	}
	req, err = a.GroupTarget(t.Context(), "a", "g@chatroom", "u", "plain", []string{"pat"})
	if err != nil || req.ChatID != "g@chatroom" || req.QuoteMessageID != "" || len(req.MentionUserIDs) != 0 {
		t.Fatal(req, err)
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
