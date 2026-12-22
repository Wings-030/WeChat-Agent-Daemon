package memory

import (
	"errors"
	"testing"
)

func TestCorrection(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "alice", Window: "group", Group: true, Source: "one"}
	old, err := s.Record(ctx, a, "同事上海", "relationship", "bob", 1)
	if err != nil {
		t.Fatal(err)
	}
	a.Source = "two"
	other := a
	other.Person = "bob"
	if _, err = s.Correct(ctx, other, old.ID, "同事北京"); !errors.Is(err, ErrScopeForbidden) {
		t.Fatal(err)
	}
	next, err := s.Correct(ctx, a, old.ID, "同事杭州")
	if err != nil || next.Category != "relationship" {
		t.Fatal(next, err)
	}
	a.Source = "three"
	if _, err = s.Correct(ctx, a, old.ID, "同事南京"); !errors.Is(err, ErrScopeForbidden) {
		t.Fatal(err)
	}
	for history, id := range map[bool]string{false: next.ID, true: old.ID} {
		r, err := s.Search(ctx, a.Access(), SearchRequest{Query: "同事", HistoryOnly: history})
		if err != nil || len(r.Hits) != 1 || r.Hits[0].Memory.ID != id {
			t.Fatal(r, err)
		}
	}
}

func TestForgetChainAfterRestart(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/memory.db"
	open := func() *Store {
		s, err := Open(ctx, path, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	a := Audience{Person: "alice", Window: "room", Group: true, Source: "one"}
	save := func(body string) Memory {
		m, err := s.Remember(ctx, a, body)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	old := save("地点上海")
	save("地点派生")
	a.Source = "two"
	next, err := s.Correct(ctx, a, old.ID, "地点杭州")
	if err != nil {
		t.Fatal(err)
	}
	a.Source = "three"
	save("地点保留")
	other := a
	other.Person = "bob"
	if err = s.Delete(ctx, other.Access(), old.ID, "alice"); !errors.Is(err, ErrScopeForbidden) {
		t.Fatal(err)
	}
	if err = s.Delete(ctx, a.Access(), next.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.Close()
	for _, source := range []string{"one", "two"} {
		a.Source = source
		if blocked, err := s.Forgotten(ctx, a.Window, source); err != nil || !blocked {
			t.Fatal(source, err)
		}
		if _, err = s.Remember(ctx, a, "改写后重放"); !errors.Is(err, ErrScopeForbidden) {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"memories", "memories_fts", "evidence"} {
		var count int
		if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil || count != 1 {
			t.Fatal(table, count, err)
		}
	}
	a.Window = "elsewhere"
	save("其他群同消息编号")
}

func TestOppositePreference(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "a", Group: true, Window: "g", Source: "1", Text: "我喜欢红茶。"}
	old, err := s.Remember(ctx, a, a.Text)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []Audience{{Person: "b", Group: true, Window: "g", Source: "2", Text: "我不喜欢红茶"}, {Person: "a", Group: true, Window: "h", Source: "3", Text: "我不喜欢红茶"}} {
		if _, err = s.Remember(ctx, b, b.Text); err != nil {
			t.Fatal(err)
		}
	}
	a.Source = "4"
	a.Text = "我不喜欢红茶"
	pending, err := s.Record(ctx, a, a.Text, "person", "", 0.7)
	if !errors.Is(err, ErrPendingConfirmation) || pending.ID != old.ID {
		t.Fatal(pending, err)
	}
	r, err := s.Search(ctx, a.Access(), SearchRequest{Query: "红茶"})
	if err != nil || len(r.Hits) != 1 || r.Hits[0].Memory.Content != a.Text {
		t.Fatal(r, err)
	}
	if blocked, err := s.BlockedSource(ctx, a.Window, a.Source); err != nil || !blocked {
		t.Fatal(blocked, err)
	}
}

func TestDerivedForget(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "a", Window: "dm", Source: "1"}
	first, err := s.Remember(ctx, a, "旅行上海")
	if err != nil {
		t.Fatal(err)
	}
	a.Source = "2"
	keep, err := s.Remember(ctx, a, "旅行杭州")
	if err != nil {
		t.Fatal(err)
	}
	a.Source = "3"
	other := a
	other.Person = "b"
	if _, err = s.Derive(ctx, other, "旅行摘要", []string{first.ID}); !errors.Is(err, ErrScopeForbidden) {
		t.Fatal(err)
	}
	summary, err := s.Derive(ctx, a, "旅行摘要", []string{first.ID, keep.ID})
	if err != nil {
		t.Fatal(err)
	}
	a.Source = "4"
	if _, err = s.Derive(ctx, a, "旅行计划", []string{summary.ID}); err != nil {
		t.Fatal(err)
	}
	a.Source = "5"
	if _, err = s.Correct(ctx, a, first.ID, "旅行北京"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Search(ctx, a.Access(), SearchRequest{Query: "旅行"})
	if err != nil || len(r.Hits) != 2 {
		t.Fatal(r, err)
	}
	if err = s.Delete(ctx, a.Access(), first.ID, a.Person); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"1", "3", "4", "5"} {
		if ok, err := s.Forgotten(ctx, a.Window, source); !ok || err != nil {
			t.Fatal(source, err)
		}
	}
	r, err = s.Search(ctx, a.Access(), SearchRequest{Query: "旅行"})
	if err != nil || len(r.Hits) != 1 || r.Hits[0].Memory.ID != keep.ID {
		t.Fatal(r, err)
	}
}

func TestDailyPreferenceReview(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Simulate historical evidence predating the write-time conflict check.
	for i, item := range []struct{ person, body string }{{"a", "我喜欢红茶。"}, {"a", "我不喜欢红茶"}, {"b", "我喜欢红茶"}} {
		a := Audience{Person: item.person, Window: "g", Group: true, Source: string(rune('a' + i)), Text: "旧记录"}
		m, err := s.Record(ctx, a, item.body, "person", "", 0.7)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.ExecContext(ctx, "UPDATE evidence SET source_text=? WHERE memory_id=?", item.body, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err = s.FinishDailyReview(ctx, "2026-12-21"); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b", "c"} {
		blocked, err := s.BlockedSource(ctx, "g", id)
		if err != nil || blocked != (id != "c") {
			t.Fatal(id, blocked, err)
		}
	}
}

func TestLinkedVersionOwnership(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := Identity{"native", "acc", "one"}
	o := Identity{"weixinoc", "bot", "two"}
	pair := Pair(n, o)
	old := Audience{Person: n.ID(), Window: "native", Source: "original", Admin: true}
	first, err := s.Remember(ctx, old, "orchid blue")
	if err != nil {
		t.Fatal(err)
	}
	linked := Audience{Person: pair.Shared, Pair: pair, Window: "oc", Admin: true, Source: "correction"}
	next, err := s.Correct(ctx, linked, first.ID, "orchid red")
	if err != nil || next.Scope != first.Scope {
		t.Fatal(next, err)
	}
	linked.Source = "summary"
	summary, err := s.Derive(ctx, linked, "orchid summary", []string{next.ID})
	if err != nil || summary.Scope != first.Scope {
		t.Fatal(summary, err)
	}
	r, err := s.Search(ctx, old.Access(), SearchRequest{Query: "orchid"})
	if err != nil || len(r.Hits) != 2 {
		t.Fatal(r, err)
	}
	group := linked
	group.Group = true
	group.Admin = false
	if err = s.Delete(ctx, group.Access(), next.ID, group.Person); !errors.Is(err, ErrScopeForbidden) {
		t.Fatal(err)
	}
	if err = s.Delete(ctx, linked.Access(), next.ID, linked.Person); err != nil {
		t.Fatal(err)
	}
	if r, err = s.Search(ctx, old.Access(), SearchRequest{Query: "orchid"}); err != nil || len(r.Hits) != 0 {
		t.Fatal(r, err)
	}
}
func TestPairedPreferenceConflict(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := Identity{"native", "a", "u"}
	pair := Pair(n, Identity{"weixinoc", "b", "v"})
	a := Audience{Person: n.ID(), Window: "n", Admin: true, Source: "one", Text: "我喜欢红茶"}
	first, err := s.Remember(ctx, a, a.Text)
	if err != nil {
		t.Fatal(err)
	}
	a = Audience{Person: pair.Shared, Pair: pair, Window: "o", Admin: true, Source: "two", Text: "我不喜欢红茶"}
	m, err := s.Remember(ctx, a, a.Text)
	if !errors.Is(err, ErrPendingConfirmation) || m.ID != first.ID {
		t.Fatal(m, err)
	}
	a.Source = "three"
	if err = s.FlagConflict(ctx, a, first.ID, a.Text); err != nil {
		t.Fatal(err)
	}
}
