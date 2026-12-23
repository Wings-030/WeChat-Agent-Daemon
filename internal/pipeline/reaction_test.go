package pipeline

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"wechat-agent-daemon/internal/config"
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
		if got := rankStickers(items, p, recent, mcp.Reaction{Emotion: "happy", Category: "hello"}, nil, nil).Choose(p.Mode); got != "ok" {
			t.Fatal(mode, got)
		}
	}
	p.Mode = "semantic"
	if got := rankStickers(items, p, recent, mcp.Reaction{Emotion: "sad"}, nil, nil).Choose(p.Mode); got != "" {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		v    []float32
		want string
	}{{[]float32{1, 0}, "ok"}, {[]float32{0, 1}, ""}, {[]float32{0, 0}, ""}} {
		got := rankStickers(items, p, recent, mcp.Reaction{Emotion: "joy"}, []float32{1, 0}, map[string][]float32{"ok": tc.v}).Choose(p.Mode)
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

func TestStickerSearchService(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	x := store.Sticker{ID: "s", Weight: 1, Category: "开心", Description: "龙娘", Emotion: "得意"}
	if err = db.SyncSaved(ctx, "a", []store.Sticker{x}); err != nil {
		t.Fatal(err)
	}
	if err = db.Annotate(ctx, "a", []store.Sticker{x}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok/embeddings" {
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1]}]}`))
			return
		}
		w.WriteHeader(429)
	}))
	defer srv.Close()
	c := config.PeripheralHTTPConfig{Enabled: true, APIKey: "test", BaseURL: srv.URL, Model: "mock"}
	if err = db.SaveVector(ctx, "a", c.BaseURL+"#mock", x, []float32{1}); err != nil {
		t.Fatal(err)
	}
	result, err := SearchStickers(ctx, db, "a", c, store.StickerPolicy{Mode: "semantic"}, nil, mcp.Reaction{Emotion: "得意"})
	if err != nil || result.VectorStatus != "query_failed" || result.Choose("semantic") != "s" {
		t.Fatal(result, err)
	}
	c.BaseURL += "/ok"
	if err = db.SaveVector(ctx, "a", c.BaseURL+"#mock", x, []float32{1}); err != nil {
		t.Fatal(err)
	}
	result, err = SearchStickers(ctx, db, "a", c, store.StickerPolicy{Mode: "semantic"}, nil, mcp.Reaction{Emotion: "自豪"})
	if err != nil || result.VectorStatus != "ready" || result.Choose("semantic") != "s" {
		t.Fatal(result, err)
	}
	stats, err := db.StickerTotals(ctx, "a")
	if err != nil || len(stats) != 0 {
		t.Fatal(stats, err)
	}
}
