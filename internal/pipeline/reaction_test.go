package pipeline

import (
	"testing"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/store"
)

func TestStickerSelection(t *testing.T) {
	cats := []string{"hello"}
	p := store.StickerPolicy{Categories: &cats}
	items := []store.Sticker{
		{ID: "disabled", Disabled: true, Category: "hello"},
		{ID: "removed", Removed: true, Category: "hello"},
		{ID: "other", Category: "bye"},
		{ID: "used", Category: "hello"},
		{ID: "ok", Category: "hello", Tags: "happy"},
	}
	recent := map[string]bool{"used": true}
	for _, mode := range []string{"semantic", "mixed", "category", "random"} {
		p.Mode = mode
		if got := pickSticker(items, p, recent, mcp.Reaction{Emotion: "happy", Category: "hello"}, nil, nil); got != "ok" {
			t.Fatal(mode, got)
		}
	}
	p.Mode = "semantic"
	if got := pickSticker(items, p, recent, mcp.Reaction{Emotion: "sad"}, nil, nil); got != "" {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		v    []float32
		want string
	}{{[]float32{1, 0}, "ok"}, {[]float32{0, 1}, ""}, {[]float32{0, 0}, ""}} {
		got := pickSticker(items, p, recent, mcp.Reaction{Emotion: "joy"}, []float32{1, 0}, map[string][]float32{"ok": tc.v})
		if got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestAvailableCategories(t *testing.T) {
	cats := []string{"开心", "日常"}
	got := availableCategories([]store.Sticker{{ID: "1", Category: "开心"}, {ID: "2", Category: "日常", Disabled: true}, {ID: "3", Category: "日常"}, {Category: "其他"}}, store.StickerPolicy{Categories: &cats}, map[string]bool{"3": true})
	if len(got) != 1 || got[0] != "开心 (1)" {
		t.Fatal(got)
	}
}
