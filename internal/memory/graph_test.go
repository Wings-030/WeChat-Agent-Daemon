package memory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestGraphIsolatesStrangerAndIncludesVersionEdges(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "mem.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Stranger private memory must never appear in owner's graph.
	stranger := Audience{Person: "stranger-1", Window: "dm-stranger", Source: "s1"}
	if _, err := st.Remember(ctx, stranger, "stranger-secret-fact"); err != nil {
		t.Fatal(err)
	}

	// Verified owner private memory + correction version chain.
	owner := "verified-owner-1"
	if err := st.Observe(ctx, Identity{Channel: "native", Account: "bot", User: "u1"}, owner, "u1", "林晚星"); err != nil {
		t.Fatal(err)
	}
	if err := st.ChangePrivate(ctx, owner, CenterChange{Action: "create", Content: "平时喝拿铁偏爱标准糖。"}); err != nil {
		t.Fatal(err)
	}
	center, err := st.Inspect(ctx, owner, "", 0)
	if err != nil || len(center.Entries) != 1 {
		t.Fatalf("inspect failed: %v %+v", err, center)
	}
	if err := st.ChangePrivate(ctx, owner, CenterChange{Action: "correct", ID: center.Entries[0].ID, Content: "现在控糖了，咖啡只喝无糖美式。"}); err != nil {
		t.Fatal(err)
	}

	g, err := st.Graph(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !g.Bound {
		t.Fatal("expected bound graph")
	}
	hasEvolved := false
	for _, n := range g.Nodes {
		if strings.Contains(n.Content, "stranger-secret-fact") {
			t.Fatal("leaked stranger fact into owner graph")
		}
	}
	for _, e := range g.Edges {
		if e.Kind == "evolved" {
			hasEvolved = true
		}
	}
	if !hasEvolved {
		t.Fatalf("expected evolved edge between corrected versions, got edges=%+v", g.Edges)
	}
}
