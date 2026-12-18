package store

import "testing"

func TestSavedIsolationAndPolicy(t *testing.T) {
	ctx := t.Context()
	s, e := Open(ctx, ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.SyncSaved(ctx, "a", []Sticker{{ID: "one"}}); e != nil {
		t.Fatal(e)
	}
	if e = s.SyncSaved(ctx, "a", []Sticker{{ID: "bad"}, {ID: "bad"}}); e == nil {
		t.Fatal("partial snapshot")
	}
	items, e := s.Saved(ctx, "a")
	if e != nil || len(items) != 1 || items[0].Removed {
		t.Fatal(items, e)
	}
	items, e = s.Saved(ctx, "b")
	if e != nil || len(items) != 0 {
		t.Fatal(items, e)
	}
	enabled := false
	if e = s.SaveStickerPolicy(ctx, "a", "", StickerPolicy{Enabled: &enabled, Mode: "random"}); e != nil {
		t.Fatal(e)
	}
	if e = s.SaveStickerPolicy(ctx, "a", "g", StickerPolicy{Mode: "category"}); e != nil {
		t.Fatal(e)
	}
	effective, local, e := s.StickerPolicy(ctx, "a", "g")
	if e != nil || local.Enabled != nil || *effective.Enabled || effective.Mode != "category" {
		t.Fatal(effective, local, e)
	}
}
