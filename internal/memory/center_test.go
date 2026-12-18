package memory

import "testing"

func TestInspectOwner(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, a := range []Audience{{Person: "owner", Window: "dm", Admin: true}, {Person: "other", Window: "dm2", Admin: true}, {Person: "owner", Window: "room", Group: true}} {
		if _, err := s.Remember(ctx, a, "记录"+a.Window); err != nil {
			t.Fatal(err)
		}
	}
	c, err := s.Inspect(ctx, "owner", "记录", 0)
	if err != nil || len(c.Entries) != 1 || c.Entries[0].Content != "记录dm" || c.Entries[0].Level != 4 {
		t.Fatal(c, err)
	}
	c, err = s.Inspect(ctx, "", "", 0)
	if err != nil || len(c.Entries) != 0 {
		t.Fatal(c, err)
	}
}

func TestChangePrivate(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	change := CenterChange{Action: "create", Content: "测试记录"}
	if s.ChangePrivate(ctx, "", change) == nil {
		t.Fatal("unverified")
	}
	if err = s.ChangePrivate(ctx, "a", change); err != nil {
		t.Fatal(err)
	}
	c, err := s.Inspect(ctx, "a", "", 0)
	if err != nil || len(c.Entries) != 1 {
		t.Fatal(c, err)
	}
	id := c.Entries[0].ID
	change = CenterChange{Action: "correct", ID: id, Content: "更新记录"}
	if s.ChangePrivate(ctx, "b", change) == nil {
		t.Fatal("foreign edit")
	}
	if err = s.ChangePrivate(ctx, "a", change); err != nil {
		t.Fatal(err)
	}
	if s.ChangePrivate(ctx, "a", change) == nil {
		t.Fatal("stale edit")
	}
	change = CenterChange{Action: "forget", ID: id}
	if s.ChangePrivate(ctx, "a", change) == nil {
		t.Fatal("missing confirmation")
	}
	change.Confirm = id
	if s.ChangePrivate(ctx, "b", change) == nil {
		t.Fatal("foreign delete")
	}
	if err = s.ChangePrivate(ctx, "a", change); err != nil {
		t.Fatal(err)
	}
	c, err = s.Inspect(ctx, "a", "", 0)
	if err != nil || len(c.Entries) != 0 || c.PendingResets != 0 {
		t.Fatal(c, err)
	}
}
