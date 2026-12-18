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
