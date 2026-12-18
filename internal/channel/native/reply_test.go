package native

import (
	"fmt"
	"net/http"
	"testing"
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
	for _, mode := range []string{"quote", "mention"} {
		req, e := a.GroupTarget(t.Context(), "a", "g@chatroom", "u", mode, []string{"old", "new"})
		if e != nil || (req.QuoteMessageID == "old") != (mode == "quote") || (len(req.MentionUserIDs) == 1) != (mode == "mention") {
			t.Fatal(req, e)
		}
	}
}
