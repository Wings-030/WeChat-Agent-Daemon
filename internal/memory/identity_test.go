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
