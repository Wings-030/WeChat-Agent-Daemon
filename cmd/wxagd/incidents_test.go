package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"wechat-agent-daemon/internal/store"
)

func TestIncidentHandler(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	log, flush := incidentLogger(slog.New(slog.DiscardHandler), db)
	log = log.With("component", "memory", "chat_id", "private")
	log.Info("ignore")
	log.Warn("memory lookup failed", "error", errors.New("private"), "body", "private")
	flush()
	rows, err := db.Incidents(t.Context(), 0, "memory", "", "")
	if err != nil || len(rows) != 1 || strings.Contains(fmt.Sprint(rows), "private") || rows[0].Reason != "memory lookup failed" {
		t.Fatal(err, rows)
	}
}
