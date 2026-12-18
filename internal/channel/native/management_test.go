package native

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/store"
)

func managementFixture(t *testing.T, h http.HandlerFunc) (*Adapter, Authority) {
	t.Helper()
	db, e := store.Open(t.Context(), ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); db.Close() })
	return New(Options{Store: db, Config: config.NativeChannelConfig{Enabled: true, BaseURL: srv.URL, AccountID: "a"}}), Authority{"a", "owner", "webui", Read | Admin | Send | Media, func() bool { return true }}
}

func TestContactManagement(t *testing.T) {
	a, auth := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/a/contact-requests/r":
			fmt.Fprint(w, `{"id":"r","direction":"incoming","version":"current","actionable":true}`)
		case "/v1/accounts/a/contact-requests/r/accept":
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("missing key")
			}
			fmt.Fprint(w, `{"accountId":"a","id":"op","state":"queued"}`)
		default:
			t.Error(r.URL.Path)
		}
	})
	q := ManagementRequest{Action: "accept", Account: "a", RequestID: "accept-request", ID: "r", Version: "old"}
	if _, e := a.Manage(t.Context(), auth, q); e == nil {
		t.Fatal("stale version")
	}
	q.Version = "current"
	res, e := a.Manage(t.Context(), auth, q)
	if e != nil || res.Operation.State != "queued" {
		t.Fatal(res, e)
	}
	q.Action = "update_contact"
	q.Data = json.RawMessage(`{"remark":"x","blocked":true}`)
	q.RequestID = "change-request"
	if _, e = a.Manage(t.Context(), auth, q); e == nil {
		t.Fatal("multiple edits")
	}
	auth.Entry = "mcp"
	q.Action = "profile"
	if _, e = a.Manage(t.Context(), auth, q); e != denied {
		t.Fatal(e)
	}
	auth.Entry = "webui"
	auth.Account = "b"
	if _, e = a.Manage(t.Context(), auth, q); e != denied {
		t.Fatal(e)
	}
}
