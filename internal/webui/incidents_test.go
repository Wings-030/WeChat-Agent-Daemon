package webui

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"wechat-agent-daemon/internal/store"
)

func TestIncidentAPIExcludesCredentials(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := NewServer(Options{Store: db})
	req := httptest.NewRequest("POST", "/api/auth/login?token=private", strings.NewReader("private"))
	s.routes().ServeHTTP(httptest.NewRecorder(), req)
	rows, err := db.Incidents(t.Context(), 0, "auth", "", "http")
	if err != nil || len(rows) != 1 || strings.Contains(fmt.Sprint(rows), "private") || rows[0].Code != 400 {
		t.Fatal(err, rows)
	}
}
