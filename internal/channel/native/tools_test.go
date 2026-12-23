package native

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/store"
)

func TestStickerTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.RequestURI(), "/v1/accounts/a/") {
		case "sticker-packs?membership=added", "sticker-packs/p/stickers", "custom-stickers":
			io.WriteString(w, `{"items":[{"id":"s","original":{"path":"secret"}}]}`)
		case "sticker-preparations/j":
			io.WriteString(w, `{"id":"j","state":"succeeded","result":{"id":"prepared"}}`)
		case "sends":
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), `"preparationId":"prepared"`) {
				t.Error(string(data))
			}
			io.WriteString(w, `{"id":"m","state":"succeeded"}`)
		default:
			t.Error(r.URL)
		}
	}))
	defer srv.Close()
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SyncSaved(t.Context(), "a", []store.Sticker{{ID: "s"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.MergeDescription(t.Context(), "a", "s", store.Sticker{Description: "happy cat"}, false); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Store: db, Config: config.NativeChannelConfig{AccountID: "a", BaseURL: srv.URL}})
	for _, r := range []mcp.NativeRequest{{Tool: "wechat_list_stickers"}, {Tool: "wechat_list_stickers", Pack: "p"}, {Tool: "wechat_list_sticker_packs"}, {Tool: "wechat_prepare_sticker", Job: "j"}} {
		out, err := a.NativeAction(t.Context(), r)
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), "happy cat") != (r.Tool == "wechat_list_stickers" && r.Pack == "") {
			t.Fatal(string(raw))
		}
		if err != nil || strings.Contains(string(raw), "secret") {
			t.Fatal(out, err)
		}
	}
	if _, err := a.SendSticker(t.Context(), mcp.SendStickerRequest{ChatID: "chat", SourceKind: "prepared", PreparedID: "prepared"}); err != nil {
		t.Fatal(err)
	}
}

func TestScopedSearchAndRecall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1/accounts/a/") {
		case "threads/c/messages":
			if r.URL.Query().Get("search") != "a&b" {
				t.Error("query")
			}
			io.WriteString(w, `{"items":[{"id":"1","threadId":"c","body":"visible"},{"id":"2","threadId":"c","body":"hidden","recall":{}},{"id":"gone","deleted":true,"version":"v"}]}`)
		case "messages/m":
			io.WriteString(w, `{"id":"m","serverId":"42","threadId":"c","direction":"outgoing"}`)
		case "messages/in":
			io.WriteString(w, `{"id":"in","serverId":"42","threadId":"c","direction":"incoming"}`)
		case "messages/m/recall":
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get("Idempotency-Key") == "" || string(body) != `{"serverId":"42"}` {
				t.Error("recall")
			}
			io.WriteString(w, `{"id":"op","state":"succeeded"}`)
		default:
			t.Error(r.URL)
		}
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{AccountID: "a", BaseURL: srv.URL}})
	items, err := a.searchMessages(t.Context(), "c", 10, "a&b")
	if err != nil || len(items) != 1 || items[0].Text != "visible" {
		t.Fatal(items, err)
	}
	for _, tc := range []struct {
		chat, id string
		ok       bool
	}{{"other", "m", false}, {"c", "in", false}, {"c", "m", true}} {
		_, err := a.NativeAction(t.Context(), mcp.NativeRequest{Tool: "wechat_recall_message", Chat: tc.chat, ID: tc.id, Valid: func() bool { return true }})
		if (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}

func TestNativeAlbumAndSignals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jpg")
	if err := os.WriteFile(path, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1/accounts/a/") {
		case "uploads":
			io.WriteString(w, `{"id":"source"}`)
		case "sends":
			var body struct {
				Kind  string
				Items []map[string]string
				AsSet bool
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Kind != "media_batch" || len(body.Items) < 2 || body.AsSet != (len(body.Items) >= 3) {
				t.Error(body)
			}
			io.WriteString(w, `{"id":"job","state":"succeeded"}`)
		case "threads/c":
			io.WriteString(w, `{"id":"c","readStateVersion":"version"}`)
		case "threads/c/read-state", "threads/c/typing":
			body, _ := io.ReadAll(r.Body)
			if string(body) != `{"active":true}` && string(body) != `{"expectedVersion":"version"}` {
				t.Error(string(body))
			}
			io.WriteString(w, `{}`)
		default:
			t.Error(r.URL)
		}
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{AccountID: "a", BaseURL: srv.URL}})
	ctx := t.Context()
	if err := a.MarkRead(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if err := a.SendTyping(ctx, "c", true); err != nil {
		t.Fatal(err)
	}
	item := mcp.NativeMedia{Path: path, Kind: "image"}
	for _, n := range []int{2, 3} {
		req := mcp.NativeRequest{Chat: "c", Tool: "wechat_send_media_batch", Media: []mcp.NativeMedia{item, item, item}[:n], Valid: func() bool { return true }}
		if _, err := a.NativeAction(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecallPollsNativeOperationState(t *testing.T) {
	var (
		polls     int
		recallReq string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1/accounts/a/") {
		case "messages/m":
			io.WriteString(w, `{"id":"m","serverId":"42","threadId":"c","direction":"outgoing"}`)
		case "messages/m/recall":
			body, _ := io.ReadAll(r.Body)
			recallReq = string(body)
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"id":"op","accountId":"a","kind":"message_recall","state":"queued","result":{}}`)
		case "account-operations/op":
			polls++
			if polls == 1 {
				io.WriteString(w, `{"id":"op","state":"running"}`)
				return
			}
			io.WriteString(w, `{"id":"op","state":"succeeded"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{AccountID: "a", BaseURL: srv.URL}})
	out, err := a.NativeAction(t.Context(), mcp.NativeRequest{
		Tool: "wechat_recall_message", Chat: "c", ID: "m", Valid: func() bool { return true },
	})
	if err != nil {
		t.Fatalf("recall failed: %v", err)
	}
	raw, _ := json.Marshal(out)
	if !strings.Contains(string(raw), `"id":"op"`) || !strings.Contains(string(raw), `"state":"succeeded"`) {
		t.Fatalf("unexpected recall result: %s", raw)
	}
	if polls != 2 || recallReq != `{"serverId":"42"}` {
		t.Fatalf("polls=%d recallReq=%s", polls, recallReq)
	}

	// A terminal non-success state must not be reported as confirmed.
	srvFailed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1/accounts/a/") {
		case "messages/m":
			io.WriteString(w, `{"id":"m","serverId":"42","threadId":"c","direction":"outgoing"}`)
		case "messages/m/recall":
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"id":"op","state":"failed"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvFailed.Close()
	a = New(Options{Config: config.NativeChannelConfig{AccountID: "a", BaseURL: srvFailed.URL}})
	if _, err := a.NativeAction(t.Context(), mcp.NativeRequest{
		Tool: "wechat_recall_message", Chat: "c", ID: "m", Valid: func() bool { return true },
	}); err == nil {
		t.Fatal("failed recall reported as confirmed")
	}
}
