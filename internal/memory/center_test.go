package memory

import (
	"testing"
	"time"
)

func TestInspectOwner(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, a := range []Audience{{Person: "owner", Window: "dm", Admin: true}, {Person: "other", Window: "dm2"}, {Person: "owner", Window: "room", Group: true}} {
		if _, err := s.Remember(ctx, a, "记录"+a.Window); err != nil {
			t.Fatal(err)
		}
	}
	// Authenticated single-admin WebUI Inspect/Export displays all scopes (L4 owner, L3 contact, L2 group).
	data, err := s.Export(ctx, "owner")
	if err != nil || len(data) != 3 {
		t.Fatal(data, err)
	}
	c, err := s.Inspect(ctx, OwnerPair{Shared: "owner"}, "记录", 0)
	if err != nil || len(c.Entries) != 3 {
		t.Fatal(c, err)
	}
	// Runtime chat-time Search remains strictly isolated per audience.
	otherSearch, err := s.Search(ctx, Audience{Person: "other", Window: "dm2"}.Access(), SearchRequest{Query: "记录"})
	if err != nil || len(otherSearch.Hits) != 1 || otherSearch.Hits[0].Memory.Content != "记录dm2" {
		t.Fatalf("runtime chat isolation failed: %+v err=%v", otherSearch, err)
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
	if s.ChangePrivate(ctx, OwnerPair{Shared: ""}, change) == nil {
		t.Fatal("unverified")
	}
	if err = s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, change); err != nil {
		t.Fatal(err)
	}
	c, err := s.Inspect(ctx, OwnerPair{Shared: "a"}, "", 0)
	if err != nil || len(c.Entries) != 1 {
		t.Fatal(c, err)
	}
	id := c.Entries[0].ID
	change = CenterChange{Action: "correct", ID: id, Content: "更新记录"}
	if s.ChangePrivate(ctx, OwnerPair{Shared: "b"}, change) == nil {
		t.Fatal("foreign edit")
	}
	if err = s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, change); err != nil {
		t.Fatal(err)
	}
	if s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, change) == nil {
		t.Fatal("stale edit")
	}
	change = CenterChange{Action: "forget", ID: id}
	if s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, change) == nil {
		t.Fatal("missing confirmation")
	}
	change.Confirm = id
	if err = s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, change); err != nil {
		t.Fatal(err)
	}
	c, err = s.Inspect(ctx, OwnerPair{Shared: "a"}, "", 0)
	if err != nil || len(c.Entries) != 0 || c.PendingResets != 0 {
		t.Fatal(c, err)
	}
}

func TestExpiryAndDecay(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	m := Memory{UpdatedAt: now.AddDate(0, -6, 0), Importance: 0.5}
	base := m.retention(now)
	m.reads = 8
	if base >= m.retention(now) || m.retention(now) >= 1 {
		t.Fatal("frequency")
	}
	m.pinned = true
	if m.retention(now) != 1 {
		t.Fatal("pinned")
	}
	c := CenterChange{Action: "create", Content: "临时计划", Expires: now.Add(time.Hour).UnixMilli()}
	if err = s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, c); err != nil {
		t.Fatal(err)
	}
	a := Audience{Person: "a", Window: "dm", Admin: true}
	r, err := s.Search(ctx, a.Access(), SearchRequest{Query: "计划"})
	if err != nil || len(r.Hits) != 1 {
		t.Fatal(r, err)
	}
	if err = s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, CenterChange{Action: "correct", ID: r.Hits[0].Memory.ID, Content: "新计划"}); err != nil {
		t.Fatal(err)
	}
	result, err := s.Inspect(ctx, OwnerPair{Shared: "a"}, "新计划", 0)
	if err != nil || len(result.Entries) != 1 || result.Entries[0].Expires != c.Expires {
		t.Fatal(result, err)
	}
	if _, err = s.db.ExecContext(ctx, "UPDATE evidence SET expires=1"); err != nil {
		t.Fatal(err)
	}
	for history, n := range map[bool]int{true: 2, false: 0} {
		r, err = s.Search(ctx, a.Access(), SearchRequest{Query: "计划", HistoryOnly: history})
		if err != nil || len(r.Hits) != n {
			t.Fatal(r, err)
		}
	}
}

func TestIdleArchive(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "owner", Window: "dm", Admin: true}
	for _, id := range []string{"a", "b", "c"} {
		a.Source = id
		if _, err = s.Record(ctx, a, "同一条记录", "person", "", 0.7); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.ArchiveDuplicates(ctx); err != nil {
		t.Fatal(err)
	}
	data, err := s.Export(ctx, "owner")
	if err != nil || len(data) != 1 {
		t.Fatal(data, err)
	}
	c, err := s.Inspect(ctx, OwnerPair{Shared: "owner"}, "", 0)
	if err != nil || len(c.Entries) != 3 {
		t.Fatal(c, err)
	}
	if err = s.Delete(ctx, a.Access(), c.Entries[0].ID, "owner"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c"} {
		if blocked, err := s.BlockedSource(ctx, "dm", id); err != nil || !blocked {
			t.Fatal(id, err)
		}
	}
}

func TestOwnerAudience(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, body := range []string{"我喜欢红茶", "我喜欢保密"} {
		if err = s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, CenterChange{Action: "create", Content: body}); err != nil {
			t.Fatal(err)
		}
		data, err := s.Inspect(ctx, OwnerPair{Shared: "a"}, body, 0)
		if err != nil {
			t.Fatal(err)
		}
		id := data.Entries[0].ID
		q := CenterChange{Action: "share", ID: id, Confirm: id}
		if s.ChangePrivate(ctx, OwnerPair{Shared: "b"}, q) == nil {
			t.Fatal("wrong owner")
		}
		err = s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, q)
		if body == "我喜欢保密" {
			if err == nil {
				t.Fatal("private content")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		a := Audience{Person: "a", Group: true, Window: "room"}
		find := func() int {
			r, err := s.Search(ctx, a.Access(), SearchRequest{Query: "红茶"})
			if err != nil {
				t.Fatal(err)
			}
			return len(r.Hits)
		}
		if find() != 1 {
			t.Fatal("missing shared preference")
		}
		q.Action = "restrict"
		if err = s.ChangePrivate(ctx, OwnerPair{Shared: "a"}, q); err != nil || find() != 0 {
			t.Fatal("still shared", err)
		}
	}
}

func TestVerifiedPairChange(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v := [4]string{"a", "b", "c", "d"}
	if s.PreparePairChange(ctx, v, true) == nil {
		t.Fatal("unobserved")
	}
	for _, i := range []Identity{{"native", "a", "b"}, {"weixinoc", "c", "d"}} {
		if err = s.Observe(ctx, i, i.ID(), i.User, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.PreparePairChange(ctx, v, true); err != nil {
		t.Fatal(err)
	}
	if token, err := s.PendingReset(ctx, Window("native", "a", "b")); err != nil || token == "" {
		t.Fatal("missing invalidation", err)
	}
}
