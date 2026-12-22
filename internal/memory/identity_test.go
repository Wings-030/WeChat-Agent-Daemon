package memory

import "testing"

func TestOwnerMapping(t *testing.T) {
	n := Identity{"native", "a", "u"}
	o := Identity{"weixinoc", "b", "v"}
	if n.Person(n, o) != o.Person(n, o) || n.ID() == o.ID() {
		t.Fatal("pair")
	}
	other := Identity{"native", "c", "u"}
	if other.Person(n, o) == n.Person(n, o) {
		t.Fatal("account overlap")
	}
}
func TestAudienceRecall(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "a", Window: "dm", Text: "我喜欢抹茶 可以公开"}
	m, err := s.Remember(ctx, a, "我喜欢抹茶")
	if err != nil {
		t.Fatal(err)
	}
	a.Text = "严格保密"
	private, err := s.Remember(ctx, a, "私人抹茶")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"room1", "room2"} {
		g := Audience{Person: "a", Window: w, Group: true}
		r, err := s.Search(ctx, g.Access(), SearchRequest{Query: "抹茶"})
		if err != nil || len(r.Hits) != 1 || r.Hits[0].Memory.ID != m.ID || g.Access().CanRead(private.Scope) {
			t.Fatalf("%+v %v", r, err)
		}
		g.Person = "b"
		if g.Access().CanRead(m.Scope) {
			t.Fatal("other speaker")
		}
	}
}

func TestForgetBetweenSearchAndExposure(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := Audience{Person: "alice", Window: Window("native", "a", "same"), Text: "coffee", Source: "one"}
	fact, err := s.Remember(ctx, a, "coffee")
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.Search(ctx, a.Access(), SearchRequest{Query: "coffee", Preview: true})
	if err != nil || len(result.Hits) != 1 {
		t.Fatal(result, err)
	}
	if err = s.Delete(ctx, a.Access(), fact.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if err = s.trackReads(ctx, Window("native", "b", "same"), result.Hits); err == nil {
		t.Fatal("released a deleted candidate")
	}
	token, err := s.PendingReset(ctx, a.Window)
	if err != nil || token == "" {
		t.Fatal(token, err)
	}
	if err = s.FinishReset(ctx, a.Window, "stale"); err == nil {
		t.Fatal("stale completion cleared reset")
	}
	if got, err := s.PendingReset(ctx, a.Window); err != nil || got != token {
		t.Fatal(got, err)
	}
	if err = s.FinishReset(ctx, a.Window, token); err != nil {
		t.Fatal(err)
	}
}

func TestPairScopesRespectAudience(t *testing.T) {
	n := Identity{"native", "a", "u"}
	o := Identity{"weixinoc", "b", "v"}
	pair := Pair(n, o)
	a := Audience{Person: pair.Shared, Pair: pair, Group: true, Window: "group"}
	group := a.Access()
	a.Group = false
	a.Admin = true
	a.Window = "dm"
	dm := a.Access()
	for _, id := range []string{n.ID(), o.ID()} {
		old := Audience{Person: id, Admin: true, Window: "else"}
		for _, level := range []int{1, 2, 3, 4} {
			sc := old.scope(level)
			if group.CanRead(sc) != (level == 1) || dm.CanRead(sc) != (level != 2) || dm.CanWrite(sc) || group.CanWrite(sc) {
				t.Fatal(level, sc)
			}
		}
	}
}

func TestLinkedDuplicatesStayIndependent(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pair := Pair(Identity{"native", "a", "u"}, Identity{"weixinoc", "b", "v"})
	a := Audience{Admin: true, Source: "one", Text: "orchid"}
	for _, id := range pair.endpoints {
		a.Person = id
		a.Window = id
		if _, err = s.Remember(ctx, a, a.Text); err != nil {
			t.Fatal(err)
		}
	}
	check := func(a Audience) {
		t.Helper()
		r, err := s.Search(ctx, a.Access(), SearchRequest{Query: "orchid"})
		if err != nil || len(r.Hits) != 1 {
			t.Fatal(r, err)
		}
	}
	check(Audience{Person: pair.Shared, Pair: pair, Admin: true, Window: "joined"})
	for _, id := range pair.endpoints {
		a.Person = id
		a.Window = id
		check(a)
	}
}
