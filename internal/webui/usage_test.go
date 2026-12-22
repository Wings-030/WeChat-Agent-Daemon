package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"wechat-agent-daemon/internal/store"
	"wechat-agent-daemon/internal/usage"
)

func TestUsageAPI(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := usage.Turn{ID: "one", Model: "=formula", Purpose: "dm", Started: time.Now().UnixMilli(), Counts: usage.Counts{Total: new(int64(15))}}
	r2 := r
	r2.ID = "two"
	r2.Purpose = "group"
	if err = db.SaveUsage(t.Context(), []usage.Turn{r, r2}); err != nil {
		t.Fatal(err)
	}
	s := NewServer(Options{Store: db})
	s.sessions["test"] = adminSession{expiresAt: time.Now().Add(time.Minute)}
	h := s.routes()
	for _, tc := range []struct {
		path   string
		status int
		want   string
	}{
		{"summary", 401, "unauthorized"}, {"summary?purpose=dm", 200, `"totalTokens":15`},
		{"trend?granularity=hour", 200, `"totalTokens":30`}, {"heatmap", 200, `"Calls":2`},
		{"breakdown?group_by=bad", 400, ""}, {"turns?limit=1", 200, `"next":2`},
		{"turns?cursor=2", 200, `"ID":"one"`}, {"turns/one", 200, `"Purpose":"dm"`}, {"turns/x", 404, ""},
		{"summary?from=no", 400, ""}, {"turns?limit=500", 400, ""}, {"export", 200, "'=formula"},
	} {
		req := httptest.NewRequest("GET", "/api/usage/"+tc.path, nil)
		if tc.status != 401 {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "test"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatal(tc.path, w.Code, w.Body.String())
		}
	}
}
