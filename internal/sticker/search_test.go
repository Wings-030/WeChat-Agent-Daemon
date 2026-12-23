package sticker

import "testing"

func TestHybridRanking(t *testing.T) {
	items := []Item{{ID: "cat", Emotion: "难过", Description: "哭泣的猫猫"}, {ID: "dragon", Emotion: "得意、自信", Category: "开心", Tags: "龙娘", Scene: "展示自己的能力"}}
	v := map[string][]float32{"cat": {0.7, 0.7}, "dragon": {0, 1}}
	r := Rank(items, "semantic", "得意", "得意傲娇猫猫", "", []float32{1, 0}, v)
	if r.Choose("semantic") != "dragon" {
		t.Fatal(r)
	}
	if Rank(items, "semantic", "", "得意傲娇猫猫", "", nil, nil).Choose("semantic") != "dragon" {
		t.Fatal("keyword fallback")
	}
	if Rank(items, "mixed", "震惊", "", "", nil, nil).Choose("mixed") != "" {
		t.Fatal("unrelated")
	}
	if Rank(items, "category", "", "", "开心", nil, nil).Choose("category") != "dragon" {
		t.Fatal("category")
	}
}

func TestMixedShortlist(t *testing.T) {
	var items []Item
	for i := range 10 {
		items = append(items, Item{ID: string(rune('a' + i)), Emotion: "开心", Weight: 1})
	}
	r := Rank(items, "mixed", "开心", "", "", nil, nil)
	for range 100 {
		if id := r.Choose("mixed"); id < "a" || id > "e" {
			t.Fatal(id)
		}
	}
}
