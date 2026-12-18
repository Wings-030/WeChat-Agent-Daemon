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
