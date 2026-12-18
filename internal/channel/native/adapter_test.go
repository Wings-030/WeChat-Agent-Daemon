package native

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/store"
)

func TestNativeCatchUpSSEMediaSendAndCursorPersistence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu             sync.Mutex
		ackedCursors   []string
		seenIdempKeys  []string
		seenSendBodies []map[string]any
		sseServed      bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" && r.Header.Get("Authorization") != "Bearer native-tok-1" {
			http.Error(w, `{"error":{"code":"unauthorized","reason":"bad token"}}`, http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/v1/accounts/acc1/connect":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "op-1", "state": "succeeded"})

		case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc1/events":
			// Return one image message in catch-up pagination.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"cursor": "10",
						"kind":   "message.committed",
						"payload": map[string]any{
							"direction": "incoming",
							"messageId": "m-img-1",
							"threadId":  "group1@chatroom",
						},
					},
				},
				"nextCursor": "10",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc1/events/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			mu.Lock()
			already := sseServed
			sseServed = true
			mu.Unlock()
			if !already {
				fmt.Fprint(w, ": heartbeat\n\n")
				fmt.Fprint(w, "id: 11\nevent: message\ndata: {\"cursor\":\"11\",\"kind\":\"message.recalled\",\"payload\":{\"messageId\":\"m-img-1\",\"threadId\":\"group1@chatroom\"}}\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
			<-r.Context().Done()

		case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc1/messages/m-img-1":
			selfTrue := true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        "m-img-1",
				"threadId":  "group1@chatroom",
				"direction": "incoming",
				"senderId":  "wxid_alice",
				"type":      3,
				"body":      "",
				"mentions":  map[string]any{"self": &selfTrue},
				"quote":     map[string]any{"messageId": "q-1", "state": "recalled", "embeddedText": "should-be-dropped"},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc1/messages/m-img-1/media":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "asset-1", "kind": "image", "variant": "standard", "state": "available", "contentType": "image/png", "filename": "pic.png"},
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc1/media/asset-1/content":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("fake-png-bytes"))

		case r.Method == http.MethodPost && r.URL.Path == "/v1/accounts/acc1/consumers/wxagd/ack":
			var body struct {
				Cursor string `json:"cursor"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			ackedCursors = append(ackedCursors, body.Cursor)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/v1/accounts/acc1/uploads":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "up-1"})

		case r.Method == http.MethodPost && r.URL.Path == "/v1/accounts/acc1/sends":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			seenIdempKeys = append(seenIdempKeys, r.Header.Get("Idempotency-Key"))
			seenSendBodies = append(seenSendBodies, body)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "send-1", "state": "accepted"})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sb, err := media.NewSandbox(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewSandbox: %v", err)
	}

	adapter := New(Options{
		Config: config.NativeChannelConfig{
			Enabled:        true,
			BaseURL:        srv.URL,
			Token:          "native-tok-1",
			AccountID:      "acc1",
			ConsumerID:     "wxagd",
			SSEIdleTimeout: config.Duration(5 * time.Second),
			EventWindow:    config.Duration(24 * time.Hour),
		},
		Store:   st,
		Sandbox: sb,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	eventsCh := make(chan channel.InboundEvent, 4)
	if err := adapter.Start(ctx, func(_ context.Context, ev channel.InboundEvent) {
		eventsCh <- ev
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer adapter.Close()

	// Expect catch-up image message + SSE recall event.
	var gotMsg, gotRecall channel.InboundEvent
	for i := 0; i < 2; i++ {
		select {
		case ev := <-eventsCh:
			if ev.Type == channel.EventMessage {
				gotMsg = ev
			} else if ev.Type == channel.EventRecalled {
				gotRecall = ev
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for native events (received %d)", i)
		}
	}

	if gotMsg.MessageID != "m-img-1" || !gotMsg.MentionsSelf || !gotMsg.IsGroup {
		t.Fatalf("unexpected image message event: %+v", gotMsg)
	}
	if gotMsg.Quote == nil || !gotMsg.Quote.Recalled || gotMsg.Quote.Text != "" {
		t.Fatalf("expected recalled quote text stripped, got %+v", gotMsg.Quote)
	}
	if len(gotMsg.Attachments) != 1 || gotMsg.Attachments[0].LocalPath == "" {
		t.Fatalf("expected downloaded attachment in sandbox, got %+v", gotMsg.Attachments)
	}
	if gotRecall.MessageID != "m-img-1" {
		t.Fatalf("unexpected recall event: %+v", gotRecall)
	}

	// Verify cursor persisted to store.
	cur, err := st.GetCursor(ctx, "native", "acc1")
	if err != nil || cur.Cursor != "11" {
		t.Fatalf("expected persisted cursor 11, got %+v err=%v", cur, err)
	}

	// Test SendText & SendImage with Idempotency-Key.
	res, err := adapter.SendText(ctx, mcp.SendTextRequest{
		ChatID:         "group1@chatroom",
		Text:           "hello native",
		QuoteMessageID: "m-img-1",
	})
	if err != nil || res.Status != "accepted" {
		t.Fatalf("SendText failed: %+v err=%v", res, err)
	}

	tmpImg := filepath.Join(t.TempDir(), "out.png")
	_ = os.WriteFile(tmpImg, []byte("png"), 0o600)
	if _, err := adapter.SendImage(ctx, mcp.SendImageRequest{ChatID: "group1@chatroom", Path: tmpImg}); err != nil {
		t.Fatalf("SendImage failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenIdempKeys) != 2 || !strings.HasPrefix(seenIdempKeys[0], "wxagd-") || seenIdempKeys[0] == seenIdempKeys[1] {
		t.Fatalf("expected unique valid Idempotency-Key headers, got %v", seenIdempKeys)
	}
	if len(ackedCursors) == 0 {
		t.Fatalf("expected consumer ack calls")
	}
}

func TestNativeDoesNotAckUncommittedEvent(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	ack := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/ack") {
			select {
			case ack <- struct{}{}:
			default:
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/events") {
			fmt.Fprint(w, `{"items":[{"cursor":"2","kind":"message.committed","payload":{"messageId":"m2","threadId":"friend"}}],"nextCursor":"2"}`)
			return
		}
		fmt.Fprint(w, `{"id":"m2","threadId":"friend","senderId":"friend","text":"hello","direction":"incoming"}`)
	}))
	defer upstream.Close()
	a := New(Options{Config: config.NativeChannelConfig{BaseURL: upstream.URL, AccountID: "acc", ConsumerID: "wxagd"}, Store: db})
	cursor, err := a.catchUpEvents(ctx, "1", func(context.Context, channel.InboundEvent) { t.Error("uncommitted event dispatched") })
	if err == nil || cursor != "1" || len(ack) != 0 {
		t.Fatalf("cursor=%s err=%v acks=%d", cursor, err, len(ack))
	}
}

func TestMessageOwnership(t *testing.T) {
	for _, owner := range []string{"alice", "bob", ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "1", "threadId": owner, "text": "secret"})
		}))
		a := New(Options{Config: config.NativeChannelConfig{BaseURL: srv.URL, AccountID: "acc"}})
		msg, err := a.GetMessage(t.Context(), "alice", "1")
		srv.Close()
		if owner == "alice" && (err != nil || msg.Text != "secret") {
			t.Fatal("valid message rejected", err)
		}
		if owner != "alice" && (err == nil || msg.Text != "") {
			t.Fatal("ownership not enforced")
		}
	}
}

func TestNativeUnconfirmedDelivery(t *testing.T) {
	for _, raw := range []string{"{", "{}", `{"status":"failed","id":"t"}`, `{"status":"needs_review","id":"t"}`, `{"status":"queued","id":"t"}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				_, _ = io.WriteString(w, `{"id":"t","status":"failed"}`)
				return
			}
			_, _ = io.WriteString(w, raw)
		}))
		a := New(Options{Config: config.NativeChannelConfig{BaseURL: srv.URL, AccountID: "acc"}})
		res, err := a.SendText(t.Context(), mcp.SendTextRequest{ChatID: "a", Text: "msg"})
		srv.Close()
		if err == nil || res.Status == "queued" || res.IdempotencyKey == "" {
			t.Fatalf("response %s: %+v %v", raw, res, err)
		}
	}
}

func TestDeferredQuotedImage(t *testing.T) {
	sb, err := media.NewSandbox(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{Sandbox: sb, DeferMedia: true})
	var msg nativeMessage
	if err = json.Unmarshal([]byte(`{"id":"m","threadId":"a","type":49,"appMessageType":57,"quote":{"state":"embedded","type":3,"embeddedImage":"iVBORw0KGgo="}}`), &msg); err != nil {
		t.Fatal(err)
	}
	ev := a.convertMessage(t.Context(), nativeEvent{}, msg, "incoming")
	if ev.Quote == nil || ev.Quote.ImagePath != "" {
		t.Fatal("premature media handling")
	}
	a.ResolveMedia(t.Context(), &ev)
	data, err := os.ReadFile(ev.Quote.ImagePath)
	if err != nil || http.DetectContentType(data) != "image/png" {
		t.Fatal(err)
	}
	msg.Quote.State = "recalled"
	ev = a.convertMessage(t.Context(), nativeEvent{}, msg, "incoming")
	a.ResolveMedia(t.Context(), &ev)
	if ev.Quote.ImagePath != "" {
		t.Fatal("recalled image included")
	}
}

func TestNativeVoiceUpload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/acc/uploads":
			f, header, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			defer f.Close()
			audio, _ := io.ReadAll(f)
			if header.Filename != "voice.mp3" || string(audio) != "ID3mock" {
				t.Error("wrong audio")
			}
			io.WriteString(w, `{"id":"upload"}`)
		case "/v1/accounts/acc/sends":
			var req map[string]string
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["kind"] != "voice" || req["sourceId"] != "upload" || req["threadId"] != "chat" {
				t.Error(req)
			}
			io.WriteString(w, `{"id":"sent-id","status":"sent"}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{BaseURL: srv.URL, AccountID: "acc"}})
	_, err := a.SendVoice(t.Context(), "chat", []byte("ID3mock"), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
}

func TestDownloadMessageMediaUsesUpstreamAssetContract(t *testing.T) {
	t.Run("available asset is fetched without transfer", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/accounts/acc/messages/m1/media":
				_, _ = io.WriteString(w, `{"items":[
					{"id":"thumb-1","kind":"image","variant":"thumbnail","state":"pending"},
					{"id":"std-1","kind":"image","variant":"standard","state":"available","contentType":"image/png","filename":"pic.png"}
				]}`)
			case "/v1/accounts/acc/media/std-1/content":
				w.Header().Set("Content-Type", "image/png")
				_, _ = io.WriteString(w, "png-bytes")
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		sb, err := media.NewSandbox(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		a := New(Options{Config: config.NativeChannelConfig{BaseURL: srv.URL, Token: "tok", AccountID: "acc"}, Sandbox: sb})
		att := a.downloadMessageMedia(t.Context(), "m1", "chat", channel.KindImage, 0)
		if att.DownloadErr != "" || att.LocalPath == "" {
			t.Fatalf("download failed: %+v", att)
		}
		if att.MimeType != "image/png" || att.Filename != "pic.png" {
			t.Fatalf("asset metadata not mapped: %+v", att)
		}
		data, err := os.ReadFile(att.LocalPath)
		if err != nil || string(data) != "png-bytes" {
			t.Fatalf("unexpected downloaded bytes: %q err=%v", data, err)
		}
	})

	t.Run("pending asset is transferred and polled by state", func(t *testing.T) {
		var (
			mu          sync.Mutex
			transfers   int
			polls       int
			transferReq map[string]any
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc/messages/m1/media":
				_, _ = io.WriteString(w, `{"items":[{"id":"asset-1","kind":"image","variant":"original","state":"pending","contentType":null}]}`)
			case r.Method == http.MethodPost && r.URL.Path == "/v1/accounts/acc/messages/m1/media-transfers":
				mu.Lock()
				transfers++
				_ = json.NewDecoder(r.Body).Decode(&transferReq)
				mu.Unlock()
				w.WriteHeader(http.StatusAccepted)
				_, _ = io.WriteString(w, `{"id":"job-1","accountId":"acc","kind":"download","state":"queued","phase":"queued"}`)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc/media-jobs/job-1":
				mu.Lock()
				polls++
				n := polls
				mu.Unlock()
				if n == 1 {
					_, _ = io.WriteString(w, `{"id":"job-1","state":"running","reason":null}`)
					return
				}
				_, _ = io.WriteString(w, `{"id":"job-1","state":"available","reason":null}`)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc/media/asset-1/content":
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = io.WriteString(w, "fresh-jpg")
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		sb, err := media.NewSandbox(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		a := New(Options{Config: config.NativeChannelConfig{BaseURL: srv.URL, Token: "tok", AccountID: "acc"}, Sandbox: sb})
		att := a.downloadMessageMedia(t.Context(), "m1", "chat", channel.KindImage, 0)
		if att.DownloadErr != "" || att.LocalPath == "" {
			t.Fatalf("download failed: %+v", att)
		}
		mu.Lock()
		defer mu.Unlock()
		if transfers != 1 || polls != 2 {
			t.Fatalf("transfers=%d polls=%d", transfers, polls)
		}
		if transferReq["messageId"] != "m1" || transferReq["assetId"] != "asset-1" || transferReq["quality"] != "best" {
			t.Fatalf("unexpected transfer request: %v", transferReq)
		}
	})

	t.Run("failed job reports upstream reason", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc/messages/m1/media":
				_, _ = io.WriteString(w, `{"items":[{"id":"asset-2","kind":"file","variant":"original","state":"pending"}]}`)
			case r.Method == http.MethodPost && r.URL.Path == "/v1/accounts/acc/messages/m1/media-transfers":
				w.WriteHeader(http.StatusAccepted)
				_, _ = io.WriteString(w, `{"id":"job-2","state":"queued"}`)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/acc/media-jobs/job-2":
				_, _ = io.WriteString(w, `{"id":"job-2","state":"failed","reason":"media_expired"}`)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		sb, err := media.NewSandbox(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		a := New(Options{Config: config.NativeChannelConfig{BaseURL: srv.URL, Token: "tok", AccountID: "acc"}, Sandbox: sb})
		att := a.downloadMessageMedia(t.Context(), "m1", "chat", channel.KindFile, 0)
		if att.DownloadErr == "" || !strings.Contains(att.DownloadErr, "media_expired") {
			t.Fatalf("expected failure reason, got %+v", att)
		}
	})
}
