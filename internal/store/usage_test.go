package store

import (
	"testing"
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
