package store

import (
	"strings"
	"testing"
	"time"
)

func TestIncidentFiltersAndPrune(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetIncidentRedactor(func(s string) string { return strings.ReplaceAll(s, "sensitive", "masked") })
	now := time.Now()
	db.RecordIncident(Incident{When: now.Add(-31 * 24 * time.Hour), Feature: "old"})
	db.RecordIncident(Incident{Feature: "draft", Model: "a", Category: "permission", Reason: "sensitive", Tool: "private text or args"})
	for range 101 {
		db.RecordIncident(Incident{Feature: "group", Category: "quota", Model: "b"})
	}
	if err := db.PruneIncidents(ctx, now); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Incidents(ctx, now.Add(-time.Hour).UnixMilli(), "draft", "a", "permission")
	if err != nil || len(rows) != 1 || rows[0].Tool != "redacted" || rows[0].Reason != "masked" {
		t.Fatal(err, rows)
	}
	filters, err := db.IncidentFilters(ctx)
	if err != nil || len(filters["feature"]) != 2 {
		t.Fatal(err, filters)
	}
	rows, err = db.Incidents(ctx, 0, "", "", "")
	if err != nil || len(rows) != 100 {
		t.Fatal(err, len(rows))
	}
}
