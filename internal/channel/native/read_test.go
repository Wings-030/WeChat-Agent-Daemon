package native

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"wechat-agent-daemon/internal/config"
)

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
