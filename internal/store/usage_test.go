package store

import (
	"testing"
	"time"
	"wechat-agent-daemon/internal/usage"
)

func TestUsagePersistence(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := usage.Turn{ID: "turn", Mode: "persistent", Engine: "agy", Session: "sid", Cursor: &usage.Cursor{Offset: 9}, Steps: []usage.Step{{Index: 3}}}
	if err = db.SaveUsage(ctx, []usage.Turn{r, r}); err != nil {
		t.Fatal(err)
	}
	c, err := db.UsageCursor(ctx, "agy", "sid")
	if err != nil || c.Offset != 9 {
		t.Fatal(c, err)
	}
	r.ID = "bad"
	r.Cursor.Offset = 10
	if db.SaveUsage(ctx, []usage.Turn{r}) == nil {
		t.Fatal("duplicate step")
	}
	c, err = db.UsageCursor(ctx, "agy", "sid")
	if err != nil || c.Offset != 9 {
		t.Fatal("cursor advanced on rollback", c, err)
	}
	var n int
	if err = db.db.QueryRow("SELECT COUNT(*) FROM usage_turns WHERE total IS NULL").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestUsageArchive(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	old := now.AddDate(0, 0, -100).UnixMilli()
	n, zero := int64(5), int64(0)
	r := usage.Turn{ID: "one", Started: old, Session: "test", Target: usage.Target{Chat: "alice", Account: "a"}, Status: "success", Counts: usage.Counts{Input: &n, Output: &zero, Read: &n, Write: &zero, Total: new(int64(10))}, Steps: []usage.Step{{Index: 1}}}
	if err = db.SaveUsage(ctx, []usage.Turn{r}); err != nil {
		t.Fatal(err)
	}
	q := UsageFilter{To: now.UnixMilli() + 1, Limit: 20}
	for i := range 3 {
		for _, g := range []string{"summary", "day", "month", "model", "chat", "account"} {
			rows, err := db.UsageStats(ctx, q, g)
			if err != nil || len(rows) != 1 || rows[0].Total == nil || *rows[0].Total != int64(10*(1+i/2)) || rows[0].HitRate == nil || *rows[0].HitRate != 0.5 {
				t.Fatal(i, g, rows, err)
			}
		}
		turns, err := db.UsageTurns(ctx, q, "one")
		if err != nil || i == 0 && (len(turns) != 1 || len(turns[0].Steps) != 1) || i > 0 && len(turns) > 0 {
			t.Fatal(turns, err)
		}
		if i == 1 {
			r.ID = "late"
			if err = db.SaveUsage(ctx, []usage.Turn{r}); err != nil {
				t.Fatal(err)
			}
		}
		if err = db.PruneUsage(ctx, now, 90, 30); err != nil {
			t.Fatal(err)
		}
	}
}
