package ops

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/runtime"
)

func TestAlerts(t *testing.T) {
	states := []channel.HealthStatus{{Channel: "native", Connected: true}}
	m := runtime.Monitor{Buckets: []runtime.QuotaBucket{{Remaining: .15}}}
	if len(Alerts(states, m, true, true)) != 2 {
		t.Fatal("missing alert")
	}
	m.Buckets[0].Remaining = .16
	if len(Alerts(states, m, true, false)) != 0 {
		t.Fatal("false alert")
	}
	if Notify(t.Context(), "http://invalid", "test") == nil {
		t.Fatal("plaintext")
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("request")
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = old }()
	if err := Notify(t.Context(), srv.URL, "test"); err != nil {
		t.Fatal(err)
	}
}
