package memory

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"
)

func TestForgetDerivedAfterReindex(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "new", "memory.db")
	open := func() *Store {
		s, err := Open(ctx, path, Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := open()
	a := Audience{Person: "owner", Window: "native", Admin: true, Source: "1"}
	old, err := s.Record(ctx, a, "同事上海", "relationship", "bob", 1)
	if err != nil {
		t.Fatal(err)
	}
	a.Window = "oc"
	a.Source = "2"
	next, err := s.Correct(ctx, a, old.ID, "同事杭州")
	if err != nil {
		t.Fatal(err)
	}
	a.Source = "3"
	if _, err = s.Derive(ctx, a, "同事摘要", []string{next.ID}); err != nil {
		t.Fatal(err)
	}
	a.Source = "4"
	keep, err := s.Remember(ctx, a, "同事保留")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Delete(ctx, a.Access(), old.ID, a.Person); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	if _, err = s.db.ExecContext(ctx, `DELETE FROM memories_fts;
 INSERT INTO memories_fts(memory_id,scope,search_tokens) SELECT id,scope,search_tokens FROM memories;
 INSERT INTO memories_fts(memories_fts) VALUES('rebuild');`); err != nil {
		t.Fatal(err)
	}
	for source, window := range map[string]string{"1": "native", "2": "oc", "3": "oc"} {
		a.Source = source
		a.Window = window
		if _, err = s.Remember(ctx, a, "同事重放"); !errors.Is(err, ErrScopeForbidden) {
			t.Fatal(source, err)
		}
		if token, err := s.PendingReset(ctx, window); err != nil || token == "" {
			t.Fatal(window, err)
		}
	}
	for history, n := range map[bool]int{false: 1, true: 0} {
		r, err := s.Search(ctx, a.Access(), SearchRequest{Query: "同事", HistoryOnly: history})
		if err != nil || len(r.Hits) != n || n == 1 && r.Hits[0].Memory.ID != keep.ID {
			t.Fatal(r, err)
		}
	}
}

func BenchmarkScopedRecall(b *testing.B) {
	ctx := b.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	a := Audience{Window: "dm", Person: "reader"}
	for i := range 1000 {
		a.Source = strconv.Itoa(i)
		if _, err = s.Remember(ctx, a, "旅行计划"+a.Source); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		r, err := s.Search(ctx, a.Access(), SearchRequest{Query: "旅行计划", Limit: 5})
		if err != nil || len(r.Hits) != 5 {
			b.Fatal(err)
		}
	}
}
