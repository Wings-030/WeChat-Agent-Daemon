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
