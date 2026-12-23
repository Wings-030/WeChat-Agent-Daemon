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
	p := StickerSettings{Days: 1, Global: 3, Daily: 1}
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
		if e != nil || why != []string{"", "", "global"}[i] {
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

func TestFrequentStickersWindowsAndThresholds(t *testing.T) {
	ctx := t.Context()
	db, e := Open(ctx, ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	p := StickerSettings{Days: 1, Global: 3, Daily: 10}
	now := time.Now().Unix()
	seq := 0
	add := func(hash, content string, at int64, chats ...string) {
		for _, chat := range chats {
			seq++
			h := StickerHit{Account: "a", Chat: chat, Hash: hash, Content: content,
				Message: string(rune('a' + seq)), At: at}
			if ok, e := db.CountSticker(ctx, h, p); e != nil || !ok {
				t.Fatal(e)
			}
		}
	}
	add("hash-global", "content-global", now, "one", "two", "three")
	add("hash-chat", "content-chat", now-1, "one", "one", "one")
	add("hash-low", "content-low", now, "one", "one")
	for _, chat := range []string{"one", "two", "three"} {
		seq++
		if _, e := db.db.ExecContext(ctx, "INSERT INTO sticker_hits(account,message,chat,asset,hash,content,at) VALUES(?,?,?,?,?,?,?)",
			"a", string(rune('a'+seq)), chat, "asset", "hash-old", "content-old", now-48*60*60); e != nil {
			t.Fatal(e)
		}
	}

	// Removed and unsaved hits outrank both visible stickers.
	add("removed", "gone", now, "a", "a", "a", "a")
	add("unsaved", "missing", now, "a", "a", "a", "a")
	if e := db.SyncSaved(ctx, "a", []Sticker{{ID: "gone"}}); e != nil {
		t.Fatal(e)
	}
	if e := db.SyncSaved(ctx, "a", []Sticker{{ID: "CONTENT-global"}, {ID: "hash-chat"}, {ID: "content-low"}, {ID: "content-old"}}); e != nil {
		t.Fatal(e)
	}
	got, e := db.FrequentSavedStickers(ctx, "a", p, 2)
	if e != nil || len(got) != 2 {
		t.Fatalf("FrequentStickers = %+v, %v", got, e)
	}
	if got[0].Hash != "hash-global" || got[0].Total != 3 || got[0].Content != "content-global" {
		t.Fatalf("global threshold result = %+v", got[0])
	}
	if got[1].Hash != "hash-chat" || got[1].Total != 3 {
		t.Fatalf("chat threshold result = %+v", got[1])
	}
	if one, e := db.FrequentSavedStickers(ctx, "a", p, 1); e != nil || len(one) != 1 {
		t.Fatalf("limit result = %+v, %v", one, e)
	}

	for range 102 {
		add("many", "content", now, "group@chatroom")
	}
	p.Global = 102
	src, why, err := db.StickerSources(ctx, StickerHit{Account: "a", Hash: "many"}, p)
	if err != nil || why != "global" || len(src) != 100 {
		t.Fatal(err, why, len(src))
	}
}

func TestPruneStickerHitsInactiveAccounts(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	for _, a := range []string{"short", "default"} {
		p, err := db.StickerSettings(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		if a == "short" {
			p.Days = 1
			if err = db.SetStickerSettings(ctx, a, p); err != nil {
				t.Fatal(err)
			}
		}
		if ok, err := db.CountSticker(ctx, StickerHit{Account: a, Message: "m", At: now.Unix()}, p); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	for _, days := range []int{1, 2, 7, 8} {
		want := 2
		if days > 1 {
			want--
		}
		if days > 7 {
			want--
		}
		if err = db.PruneStickerHits(ctx, now.AddDate(0, 0, days)); err != nil {
			t.Fatal(err)
		}
		var n int
		if err = db.db.QueryRow("SELECT count(*) FROM sticker_hits").Scan(&n); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
}

func TestPictureCanUndoLegacyExclusion(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.StickerSettings(ctx, "a")
	check(err)
	p.Exclude = []string{"hash", "unmatched"}
	check(s.SetStickerSettings(ctx, "a", p))
	_, err = s.CountSticker(ctx, StickerHit{Account: "a", Hash: "hash", Content: "alias", At: time.Now().Unix(), Message: "m"}, p)
	check(err)
	snapshot := []Sticker{{ID: "ALIAS"}}
	check(s.SyncSaved(ctx, "a", snapshot))
	items, err := s.Saved(ctx, "a")
	check(err)
	if len(items) != 1 || !items[0].Excluded {
		t.Fatal(items)
	}
	items[0].Excluded = false
	check(s.Annotate(ctx, "a", items))
	check(s.SyncSaved(ctx, "a", snapshot))
	items, err = s.Saved(ctx, "a")
	check(err)
	p, err = s.StickerSettings(ctx, "a")
	check(err)
	if items[0].Excluded || len(p.Exclude) != 1 || p.Exclude[0] != "unmatched" {
		t.Fatal(items, p)
	}
}

func TestCollectionRetryRequiresDefinitiveFailure(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := StickerHit{Account: "a", Hash: "hash"}
	claim := func(key string, want bool) {
		t.Helper()
		ok, e := db.ClaimCollection(ctx, h, "global", key, 1)
		if e != nil || ok != want {
			t.Fatal(key, ok, e)
		}
	}
	claim("first", true)
	if err = db.ReleaseUnsubmittedCollection(ctx, h, "first"); err != nil {
		t.Fatal(err)
	}
	claim("second", true)
	op, _, err := db.ReserveNativeOperation(ctx, NativeOperation{Account: "a", Action: "sticker_add", RequestID: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.ReleaseUnsubmittedCollection(ctx, h, "second"); err != nil {
		t.Fatal(err)
	}
	claim("unknown", false)
	op.State = "failed"
	if _, err = db.UpdateNativeOperation(ctx, op); err != nil {
		t.Fatal(err)
	}
	claim("third", true)
	claim("duplicate", false)
}
