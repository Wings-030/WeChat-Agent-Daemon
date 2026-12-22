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
	if err := st.ChangePrivate(ctx, OwnerPair{Shared: owner}, CenterChange{Action: "create", Content: "平时喝拿铁偏爱标准糖。"}); err != nil {
		t.Fatal(err)
	}
	center, err := st.Inspect(ctx, OwnerPair{Shared: owner}, "平时喝拿铁", 0)
	if err != nil || len(center.Entries) != 1 {
		t.Fatalf("inspect failed: %v %+v", err, center)
	}
	if err := st.ChangePrivate(ctx, OwnerPair{Shared: owner}, CenterChange{Action: "correct", ID: center.Entries[0].ID, Content: "现在控糖了，咖啡只喝无糖美式。"}); err != nil {
		t.Fatal(err)
	}

	g, err := st.Graph(ctx, OwnerPair{Shared: owner})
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

func TestLinkedGraphUsesSingleOwnerWithoutRewritingEvidence(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := Identity{"native", "a", "u"}
	o := Identity{"weixinoc", "b", "v"}
	pair := Pair(n, o)
	if err = s.Observe(ctx, n, pair.Shared, n.User, "Nevermind"); err != nil {
		t.Fatal(err)
	}
	if err = s.Observe(ctx, o, o.ID(), o.User, "OC alias"); err != nil {
		t.Fatal(err)
	}
	old := Audience{Person: n.ID(), Window: "native", Source: "n1", Admin: true}
	m, err := s.Remember(ctx, old, "orchid")
	if err != nil {
		t.Fatal(err)
	}
	old.Person = o.ID()
	old.Window = "oc"
	old.Source = "o1"
	old.Admin = false
	if _, err = s.Remember(ctx, old, "teapot"); err != nil {
		t.Fatal(err)
	}
	g, err := s.Graph(ctx, pair)
	if err != nil {
		t.Fatal(err)
	}
	people, facts := 0, 0
	for _, node := range g.Nodes {
		switch node.Kind {
		case "person":
			people++
			if node.ID != "person:owner" || node.Label != "Nevermind" {
				t.Fatal(node)
			}
		case "memory":
			facts++
			if !node.IsOwner || node.Person != pair.Shared || node.PersonName != "Nevermind" {
				t.Fatal(node)
			}
		}
	}
	if people != 1 || facts != 2 {
		t.Fatal(g)
	}
	c, err := s.Inspect(ctx, pair, "OC alias", 0)
	if err != nil || len(c.Entries) != 2 || !c.Entries[0].IsOwner {
		t.Fatal(c, err)
	}
	if err = s.ChangePrivate(ctx, pair, CenterChange{Action: "correct", ID: m.ID, Content: "violet"}); err != nil {
		t.Fatal(err)
	}
	c, err = s.Inspect(ctx, OwnerPair{}, "violet", 0)
	if err != nil || len(c.Entries) != 1 || c.Entries[0].Person != n.ID() || c.Entries[0].Scope != m.Scope || c.Entries[0].IsOwner {
		t.Fatal(c, err)
	}
	if err = s.ChangePrivate(ctx, pair, CenterChange{Action: "forget", ID: m.ID, Confirm: m.ID}); err != nil {
		t.Fatal(err)
	}
}
