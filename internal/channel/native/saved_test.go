package native

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/store"
)

func TestSavedRevision(t *testing.T) {
	a, auth := managementFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Match") != `"rev"` || r.Header.Get("Idempotency-Key") == "" || r.Method != "PATCH" {
			t.Error(r.Method)
		}
		var body struct{ Position struct{ AfterID string } }
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Position.AfterID != "prior" {
			t.Error("position")
		}
		fmt.Fprint(w, `{"accountId":"a","state":"available","id":"job"}`)
	})
	q := ManagementRequest{Action: "sticker_move", Account: "a", ID: "saved", RequestID: "move-request", Data: json.RawMessage(`{"afterId":"prior"}`)}
	if _, err := a.Manage(t.Context(), auth, q); err == nil {
		t.Fatal("missing revision")
	}
	q.Version = "rev"
	out, err := a.Manage(t.Context(), auth, q)
	if err != nil || out.Operation.State != "available" {
		t.Fatal(err)
	}
}

func TestStickerSyncDownloadsPendingOriginals(t *testing.T) {
	var (
		mu            sync.Mutex
		syncPolls     int
		downloadPolls int
		downloadPosts int
		downloadKeys  []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/v1/accounts/a/")
		switch {
		case r.Method == http.MethodPost && path == "sticker-syncs":
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("sticker sync without idempotency key")
			}
			io.WriteString(w, `{"id":"job-sync","accountId":"a","state":"queued"}`)
		case r.Method == http.MethodGet && path == "media-jobs/job-sync":
			syncPolls++
			if syncPolls < 2 {
				io.WriteString(w, `{"id":"job-sync","accountId":"a","state":"running"}`)
				return
			}
			io.WriteString(w, `{"id":"job-sync","accountId":"a","state":"succeeded"}`)
		case r.Method == http.MethodGet && path == "custom-stickers":
			io.WriteString(w, `{"revision":"v1","items":[{"id":"s1","original":null},{"id":"s2","original":null}]}`)
		case r.Method == http.MethodGet && path == "custom-stickers/s1":
			io.WriteString(w, `{"id":"s1","original":{"id":"m1","state":"available"}}`)
		case r.Method == http.MethodGet && path == "custom-stickers/s2":
			io.WriteString(w, `{"id":"s2","original":{"id":"m2","state":"pending"}}`)
		case r.Method == http.MethodPost && path == "sticker-downloads":
			downloadPosts++
			downloadKeys = append(downloadKeys, r.Header.Get("Idempotency-Key"))
			var body struct{ StickerID string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.StickerID != "s2" {
				t.Error("unexpected download body")
			}
			io.WriteString(w, `{"id":"job-dl","accountId":"a","state":"queued"}`)
		case r.Method == http.MethodGet && path == "media-jobs/job-dl":
			downloadPolls++
			if downloadPolls < 2 {
				io.WriteString(w, `{"id":"job-dl","accountId":"a","state":"running"}`)
				return
			}
			io.WriteString(w, `{"id":"job-dl","accountId":"a","state":"available"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "native.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := New(Options{Config: config.NativeChannelConfig{Enabled: true, AccountID: "a", BaseURL: srv.URL}, Store: db})
	auth := Authority{Actor: "admin", Entry: "webui", Account: "a", Allowed: Read | Send | Media | Admin, Valid: func() bool { return true }}
	out, err := a.Manage(t.Context(), auth, ManagementRequest{Action: "sticker_sync", Account: "a", RequestID: "sync-request-0001"})
	if err != nil || out.Operation == nil || out.Operation.State != "running" {
		t.Fatalf("start sync: %+v %v", out.Operation, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var op store.NativeOperation
	for {
		op, err = db.NativeOperation(t.Context(), "a", "sync-request-0001")
		if err != nil {
			t.Fatal(err)
		}
		if op.State != "queued" && op.State != "running" && op.State != "pending" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sync did not finish: %+v", op)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if op.State != "available" || op.UpstreamID != "job-sync" {
		t.Fatalf("sync result: %+v", op)
	}
	mu.Lock()
	if downloadPosts != 1 || len(downloadKeys) != 1 || len(downloadKeys[0]) < 12 {
		t.Fatalf("downloads: %d %v", downloadPosts, downloadKeys)
	}
	mu.Unlock()
	res, err := a.Manage(t.Context(), auth, ManagementRequest{Action: "poll", Account: "a", RequestID: "sync-request-0001"})
	if err != nil || res.Operation == nil || res.Operation.State != "available" {
		t.Fatalf("poll after completion: %+v %v", res.Operation, err)
	}
}

func TestObserveStickerWaitsForOriginal(t *testing.T) {
	for _, existing := range []bool{false, true} {
		ctx := t.Context()
		var gets, posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch strings.TrimPrefix(r.URL.Path, "/v1/accounts/a/") {
			case "messages/m/media":
				if gets.Add(1) == 1 {
					job := ""
					if existing {
						job = "job"
					}
					fmt.Fprintf(w, `{"items":[{"id":"asset","kind":"sticker","accountId":"a","messageId":"m","variant":"original","state":"pending","jobId":%q}]}`, job)
				} else {
					fmt.Fprintf(w, `{"items":[{"id":"asset","kind":"sticker","accountId":"a","messageId":"m","variant":"original","state":"available","sha256":"%x"}]}`, sha256.Sum256([]byte("original")))
				}
			case "messages/m/media-transfers":
				posts.Add(1)
				io.WriteString(w, `{"id":"job","state":"available"}`)
			case "media-jobs/job":
				io.WriteString(w, `{"id":"job","state":"available"}`)
			case "media/asset/content":
				io.WriteString(w, "original")
			default:
				t.Error(r.URL)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		db, err := store.Open(ctx, ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		settings, err := db.StickerSettings(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}
		settings.AutoSave = true
		if err = db.SetStickerSettings(ctx, "a", settings); err != nil {
			t.Fatal(err)
		}
		a := New(Options{Config: config.NativeChannelConfig{Enabled: true, AccountID: "a", BaseURL: srv.URL}, Store: db})
		h := store.StickerHit{Account: "a", Message: "m", Chat: "c", At: time.Now().Unix()}
		a.ObserveSticker(ctx, h, func() bool { return true })
		h.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte("original")))
		settings.Global = 1
		hits, _, err := db.StickerSources(ctx, h, settings)
		if err != nil || len(hits) != 1 || gets.Load() != 2 || existing && posts.Load() != 0 || !existing && posts.Load() != 1 {
			t.Fatal(existing, hits, err, posts.Load())
		}
	}
}

func TestStickerSyncStopsOnUpstreamFailure(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sticker-syncs") {
			t.Error("read stale snapshot", r.URL)
		}
		io.WriteString(w, `{"id":"job","accountId":"a","state":"failed"}`)
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{Enabled: true, AccountID: "a", BaseURL: srv.URL}, Store: db})
	op, _, err := db.ReserveNativeOperation(ctx, store.NativeOperation{Account: "a", Action: "sticker_sync", RequestID: "sync-test"})
	if err != nil {
		t.Fatal(err)
	}
	a.runStickerSync(ctx, op)
	op, err = db.NativeOperation(ctx, "a", "sync-test")
	if err != nil || op.State != "failed" {
		t.Fatal(op, err)
	}
}
