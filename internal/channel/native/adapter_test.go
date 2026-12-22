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
	if err := st.SaveCursor(ctx, store.ChannelCursor{Channel: "native", AccountID: "acc1", Cursor: "9"}); err != nil {
		t.Fatalf("SaveCursor: %v", err)
	}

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

func TestNativeEventCursorStartsAtNewestOnFreshStore(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	streamed := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts":
			io.WriteString(w, `{"items":[{"id":"acc1","authenticated":true,"connection":"online"}]}`)
		case "/v1/accounts/acc1/events":
			q := r.URL.Query()
			if q.Get("after") == "" {
				if q.Get("newest") != "true" || q.Get("limit") != "1" {
					t.Errorf("fresh start must read the newest boundary, got query %s", r.URL.RawQuery)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				io.WriteString(w, `{"items":[],"nextCursor":"50"}`)
				return
			}
			if q.Get("after") != "50" {
				t.Errorf("unexpected catch-up cursor %q", q.Get("after"))
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			io.WriteString(w, `{"items":[],"nextCursor":"50"}`)
		case "/v1/accounts/acc1/events/stream":
			if r.URL.Query().Get("after") != "50" {
				t.Errorf("unexpected stream cursor %q", r.URL.Query().Get("after"))
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, ": connected\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case streamed <- r.URL.Query().Get("after"):
			default:
			}
			<-r.Context().Done()
		case "/v1/accounts/acc1/consumers/wxagd/ack":
			io.WriteString(w, `{"cursor":"","messageReadStateChanged":false}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := New(Options{
		Config: config.NativeChannelConfig{
			Enabled:        true,
			BaseURL:        srv.URL,
			Token:          "tok",
			AccountID:      "acc1",
			ConsumerID:     "wxagd",
			SSEIdleTimeout: config.Duration(5 * time.Second),
			EventWindow:    config.Duration(24 * time.Hour),
		},
		Store:  db,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := a.Start(ctx, func(context.Context, channel.InboundEvent) {}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = a.Close()
	}()
	select {
	case got := <-streamed:
		if got != "50" {
			t.Fatalf("stream started at %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stream after newest boundary")
	}
	cur, err := db.GetCursor(context.Background(), "native", "acc1")
	if err != nil || cur.Cursor != "50" {
		t.Fatalf("expected persisted boundary 50, got %+v err=%v", cur, err)
	}
}

func TestNativeEventCursorExpiryMovesToNewest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveCursor(ctx, store.ChannelCursor{Channel: "native", AccountID: "acc1", Cursor: "5"}); err != nil {
		t.Fatal(err)
	}
	streamed := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts":
			io.WriteString(w, `{"items":[{"id":"acc1","authenticated":true,"connection":"online"}]}`)
		case "/v1/accounts/acc1/events":
			q := r.URL.Query()
			switch q.Get("after") {
			case "5":
				w.WriteHeader(http.StatusGone)
				io.WriteString(w, `{"error":{"code":"event_cursor_expired","reason":"cursor expired"}}`)
				return
			case "":
				if q.Get("newest") != "true" {
					t.Errorf("missing newest boundary request: %s", r.URL.RawQuery)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				io.WriteString(w, `{"items":[{"cursor":"90","kind":"message.committed","data":{}}],"nextCursor":"90"}`)
				return
			case "90":
				io.WriteString(w, `{"items":[],"nextCursor":"90"}`)
				return
			default:
				t.Errorf("unexpected after=%q", q.Get("after"))
				http.Error(w, "bad request", http.StatusBadRequest)
			}
		case "/v1/accounts/acc1/events/stream":
			if r.URL.Query().Get("after") != "90" {
				t.Errorf("unexpected stream cursor %q", r.URL.Query().Get("after"))
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, ": connected\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case streamed <- r.URL.Query().Get("after"):
			default:
			}
			<-r.Context().Done()
		case "/v1/accounts/acc1/consumers/wxagd/ack":
			io.WriteString(w, `{"cursor":"","messageReadStateChanged":false}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := New(Options{
		Config: config.NativeChannelConfig{
			Enabled:        true,
			BaseURL:        srv.URL,
			Token:          "tok",
			AccountID:      "acc1",
			ConsumerID:     "wxagd",
			SSEIdleTimeout: config.Duration(5 * time.Second),
			EventWindow:    config.Duration(24 * time.Hour),
		},
		Store:  db,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := a.Start(ctx, func(context.Context, channel.InboundEvent) {}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = a.Close()
	}()
	select {
	case got := <-streamed:
		if got != "90" {
			t.Fatalf("stream started at %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stream after cursor reset")
	}
	cur, err := db.GetCursor(context.Background(), "native", "acc1")
	if err != nil || cur.Cursor != "90" {
		t.Fatalf("expected persisted boundary 90, got %+v err=%v", cur, err)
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

func TestListChatsMapsUpstreamThreadFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/accounts/acc/threads" || r.URL.Query().Get("limit") != "7" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"items":[
			{"id":"alice","accountId":"acc","peerId":"alice","kind":"direct","displayName":"Alice",
			 "lastMessage":{"id":"m1","senderId":"alice","senderName":"Alice","direction":"incoming","type":1,"text":"hi","createdAt":"2026-12-18T10:00:00Z"}},
			{"id":"room@chatroom","accountId":"acc","peerId":"room@chatroom","kind":"group","displayName":"Room","lastMessage":null},
			{"id":"gone","deleted":true,"version":"v"}
		],"nextCursor":""}`)
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{BaseURL: srv.URL, Token: "tok", AccountID: "acc"}})
	chats, err := a.ListChats(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 {
		t.Fatalf("got %d chats", len(chats))
	}
	if chats[0].ChatID != "alice" || chats[0].Name != "Alice" || chats[0].IsGroup {
		t.Fatalf("unexpected direct chat: %+v", chats[0])
	}
	want, _ := time.Parse(time.RFC3339, "2026-12-18T10:00:00Z")
	if !chats[0].LastActive.Equal(want) {
		t.Fatalf("last active = %v, want %v", chats[0].LastActive, want)
	}
	if chats[1].ChatID != "room@chatroom" || chats[1].Name != "Room" || !chats[1].IsGroup || !chats[1].LastActive.IsZero() {
		t.Fatalf("unexpected group chat: %+v", chats[1])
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
	requestedMedia := make(chan string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/accounts/acc/messages/reply-1/media":
			requestedMedia <- r.URL.Path
			_, _ = io.WriteString(w, `{"items":[{"id":"asset-q","kind":"image","variant":"standard","state":"available","contentType":"image/png","filename":"quote.png"}]}`)
		case "/v1/accounts/acc/media/asset-q/content":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nquoted"))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := New(Options{Sandbox: sb, DeferMedia: true, Config: config.NativeChannelConfig{BaseURL: srv.URL, Token: "tok", AccountID: "acc"}})
	var msg nativeMessage
	if err = json.Unmarshal([]byte(`{"id":"reply-1","threadId":"chat","type":49,"appMessageType":57,"body":"reply","quote":{"serverId":"42","type":3,"state":"embedded","embeddedText":"quoted","embeddedImage":true}}`), &msg); err != nil {
		t.Fatal(err)
	}
	ev := a.convertMessage(t.Context(), nativeEvent{}, msg, "incoming")
	if ev.Quote == nil || ev.Quote.ImagePath != "" {
		t.Fatal("premature media handling")
	}
	a.ResolveMedia(t.Context(), &ev)
	if ev.Quote.ImagePath == "" {
		t.Fatalf("quoted image was not resolved: %+v", ev.Quote)
	}
	data, err := os.ReadFile(ev.Quote.ImagePath)
	if err != nil || http.DetectContentType(data) != "image/png" {
		t.Fatal(err)
	}
	select {
	case path := <-requestedMedia:
		if path != "/v1/accounts/acc/messages/reply-1/media" {
			t.Fatalf("quoted image fetched from %s", path)
		}
	default:
		t.Fatal("reply media route was not used")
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

func TestStickerSendAvailableJobIsConfirmed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/accounts/a/sends":
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("missing idempotency key")
			}
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"id":"job-s","state":"queued"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/a/sends/job-s":
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":{"code":"not_found"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/a/media-jobs/job-s":
			io.WriteString(w, `{"id":"job-s","accountId":"a","kind":"sticker_send","state":"available","result":{"messageId":"m-1","serverAcceptance":"accepted"}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := New(Options{Config: config.NativeChannelConfig{Enabled: true, AccountID: "a", BaseURL: srv.URL}})
	res, err := a.SendSticker(t.Context(), mcp.SendStickerRequest{ChatID: "wxid_x", SourceKind: "saved", StickerID: "s1"})
	if err != nil || res.Status != "succeeded" || res.MessageID != "m-1" {
		t.Fatalf("sticker send: %+v %v", res, err)
	}
}

func TestSendConfirmationWindowIsConfigurable(t *testing.T) {
	run := func(t *testing.T, window config.Duration, pollsBeforeAccept int) (mcp.SendResult, error) {
		t.Helper()
		polls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/accounts/a/sends":
				if r.Header.Get("Idempotency-Key") == "" {
					t.Error("missing idempotency key")
				}
				io.WriteString(w, `{"id":"job-t","state":"queued"}`)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/accounts/a/sends/job-t":
				polls++
				if polls < pollsBeforeAccept {
					io.WriteString(w, `{"id":"job-t","state":"running"}`)
					return
				}
				io.WriteString(w, `{"id":"job-t","state":"accepted"}`)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		a := New(Options{Config: config.NativeChannelConfig{Enabled: true, AccountID: "a", BaseURL: srv.URL, SendConfirmTimeout: window}})
		return a.SendText(t.Context(), mcp.SendTextRequest{ChatID: "wxid_x", Text: "hi"})
	}
	t.Run("slow acknowledgement within the window is confirmed", func(t *testing.T) {
		start := time.Now()
		res, err := run(t, config.Duration(3*time.Second), 4)
		if err != nil || res.Status != "accepted" || res.TaskID != "job-t" {
			t.Fatalf("send should be confirmed: %+v %v", res, err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("confirmation took too long: %v", elapsed)
		}
	})
	t.Run("acknowledgement outside the window stays unconfirmed", func(t *testing.T) {
		start := time.Now()
		_, err := run(t, config.Duration(300*time.Millisecond), 1<<30)
		if err == nil {
			t.Fatal("expected an unconfirmed send error")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("the configured window was not honoured: %v", elapsed)
		}
	})
}

func TestPatRejectionBeforeQueue(t *testing.T) {
	for _, status := range []int{409, 502} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":{"code":"pat_reference_unavailable","reason":"private"}}`)
		}))
		a := New(Options{Config: config.NativeChannelConfig{Enabled: true, AccountID: "a", BaseURL: srv.URL}})
		res, err := a.submitSend(t.Context(), map[string]any{"kind": "pat"}, "pat")
		srv.Close()
		want, code := "failed", "pat_reference_unavailable"
		if status == 502 {
			want, code = "unknown", "send_unconfirmed"
		}
		if calls != 1 || res.Status != want || err == nil || !strings.HasPrefix(err.Error(), code) || strings.Contains(err.Error(), "private") {
			t.Fatal(calls, res, err)
		}
	}
}

func TestPatSummaryResolvesActor(t *testing.T) {
	var msg nativeMessage
	if err := json.Unmarshal([]byte(`{"type":49,"appMessageType":62,"summary":{"kind":"pat","fromId":"owner","pattedId":"bot"}}`), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.toSummary().SenderID != "owner" {
		t.Fatal(msg)
	}
}
