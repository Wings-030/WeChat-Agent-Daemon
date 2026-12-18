package native

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestForwardLostResponse(t *testing.T) {
	var submissions atomic.Int32
	a, auth := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1/accounts/a/") {
		case "threads/to":
			fmt.Fprint(w, `{"id":"to"}`)
		case "messages/media":
			fmt.Fprint(w, `{"id":"media","threadId":"from","type":47}`)
		case "messages/media/media":
			fmt.Fprint(w, `[{"id":"asset"}]`)
		case "forwards":
			submissions.Add(1)
			w.WriteHeader(502)
		case "forwards/by-idempotency-key":
			if r.URL.Query().Get("key") != "forward-test-1" {
				t.Error("wrong key")
			}
			fmt.Fprint(w, `{"id":"remote","accountId":"a","state":"succeeded"}`)
		default:
			t.Error(r.URL.Path)
		}
	})
	q := ManagementRequest{Account: "a", Action: "forward", ID: "to", RequestID: "forward-test-1", Data: json.RawMessage(`{"sourceThreadId":"from","destination":"to","mode":"separate","messageIds":["media"]}`)}
	auth.Allowed = Read | Send
	if _, e := a.Manage(t.Context(), auth, q); e != denied {
		t.Fatal(e)
	}
	auth.Allowed |= Media
	if _, e := a.Manage(t.Context(), auth, q); e != unconfirmed {
		t.Fatal(e)
	}
	out, e := a.Manage(t.Context(), auth, q)
	if e != nil || out.Operation.State != "succeeded" || submissions.Load() != 1 {
		t.Fatal(out, e)
	}
}
func TestForwardBounds(t *testing.T) {
	a, auth := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/threads/") {
			fmt.Fprint(w, `{"id":"to"}`)
			return
		}
		if r.Method == "POST" {
			fmt.Fprint(w, `{"id":"op","accountId":"a","state":"queued"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%q,"threadId":"from","type":1}`, strings.TrimPrefix(r.URL.Path, "/v1/accounts/a/messages/"))
	})
	f := Forward{Source: "from", Destination: "to", Mode: "combine"}
	for i := range 101 {
		f.IDs = append(f.IDs, fmt.Sprint(i))
	}
	for _, n := range []int{101, 100} {
		f.IDs = f.IDs[:n]
		data, _ := json.Marshal(f)
		_, err := a.Manage(t.Context(), auth, ManagementRequest{Action: "forward", RequestID: "forward-bounds", Account: "a", ID: "to", Data: data})
		if (err == nil) != (n == 100) {
			t.Fatal(n, err)
		}
	}
}

func TestForwardMediaTokenDenied(t *testing.T) {
	a, auth := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/a/threads/to":
			fmt.Fprint(w, `{"id":"to"}`)
		case "/v1/accounts/a/messages/id":
			fmt.Fprint(w, `{"id":"id","threadId":"from","type":3}`)
		case "/v1/accounts/a/messages/id/media":
			w.WriteHeader(403)
		default:
			t.Error("unexpected submission")
		}
	})
	_, e := a.Manage(t.Context(), auth, ManagementRequest{Account: "a", Action: "forward", ID: "to", RequestID: "blocked-forward", Data: json.RawMessage(`{"sourceThreadId":"from","destination":"to","mode":"separate","messageIds":["id"]}`)})
	if e != denied {
		t.Fatal(e)
	}
}
