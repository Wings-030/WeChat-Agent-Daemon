package store

import (
	"testing"
	"time"
)

func TestStickerFrequency(t *testing.T) {
	ctx := t.Context()
	db, e := Open(ctx, ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	p := StickerSettings{Days: 1, Global: 3, PerChat: 2, Daily: 1}
	h := StickerHit{Account: "a", Hash: "hash", At: time.Now().Unix()}
	for i, chat := range []string{"one", "one", "two"} {
		h.Chat, h.Message = chat, string(rune('a'+i))
		if ok, e := db.CountSticker(ctx, h, p); e != nil || !ok {
			t.Fatal(e)
		}
		if ok, e := db.CountSticker(ctx, h, p); e != nil || ok {
			t.Fatal(e)
		}
		_, why, e := db.StickerSources(ctx, h, p)
		if e != nil || why != []string{"", "chat", "both"}[i] {
			t.Fatal(e, why)
		}
	}
	if e = db.ForgetStickerHit(ctx, "a", "a"); e != nil {
		t.Fatal(e)
	}
	if _, why, e := db.StickerSources(ctx, h, p); e != nil || why != "" {
		t.Fatal(e, why)
	}
	if ok, e := db.ClaimCollection(ctx, h, "global", "key", 1); !ok || e != nil {
		t.Fatal(e)
	}
	h.Hash = "other"
	if ok, e := db.ClaimCollection(ctx, h, "global", "key2", 1); ok || e != nil {
		t.Fatal(e)
	}
}
