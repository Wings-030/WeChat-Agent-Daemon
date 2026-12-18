package memory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestGraphIncludesContactsGroupsAndVersionEdges(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "mem.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Contact L3 DM memory and L2 group memory should be visible to the admin WebUI graph,
	// while runtime chat-time search remains isolated.
	contact := Audience{Person: "contact-1", Window: "dm-contact", Source: "s1"}
	if err := st.Observe(ctx, Identity{Channel: "native", Account: "bot", User: "u2"}, "contact-1", "u2", "陈小雨"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Remember(ctx, contact, "陈小雨喜欢打羽毛球"); err != nil {
		t.Fatal(err)
	}
	group := Audience{Person: "contact-1", Window: "room-1", Source: "g1", Group: true}
	if _, err := st.Remember(ctx, group, "周末桌游群每周五晚开局"); err != nil {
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
	center, err := st.Inspect(ctx, owner, "平时喝拿铁", 0)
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
	var hasContact, hasGroup, hasEvolved bool
	for _, n := range g.Nodes {
		if strings.Contains(n.Content, "陈小雨喜欢打羽毛球") && n.Level == 3 && n.PersonName == "陈小雨" {
			hasContact = true
		}
		if strings.Contains(n.Content, "周末桌游群每周五晚开局") && n.Level == 2 {
			hasGroup = true
		}
	}
	for _, e := range g.Edges {
		if e.Kind == "evolved" {
			hasEvolved = true
		}
	}
	if !hasContact || !hasGroup || !hasEvolved {
		t.Fatalf("expected contact=%v group=%v evolved=%v", hasContact, hasGroup, hasEvolved)
	}
}
