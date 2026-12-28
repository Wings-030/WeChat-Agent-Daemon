package weixinoc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/store"
)

func TestAES128ECBCryptoAndKeyFormats(t *testing.T) {
	key := []byte("0123456789abcdef")
	plain := []byte("hello weixin_oc encrypted media payload!")

	cipherBytes, err := encryptAES128ECB(plain, key)
	if err != nil {
		t.Fatalf("encryptAES128ECB failed: %v", err)
	}
	got, err := decryptAES128ECB(cipherBytes, key)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("decryptAES128ECB mismatch: got=%q err=%v", got, err)
	}

	// Raw 16-byte base64 key.
	k1, err := parseInboundAESKey("", base64.StdEncoding.EncodeToString(key))
	if err != nil || !bytes.Equal(k1, key) {
		t.Fatalf("parse raw 16B b64 key failed: %v", err)
	}
	// 32-byte ASCII hex base64 key.
	hexStr := hex.EncodeToString(key)
	k2, err := parseInboundAESKey("", base64.StdEncoding.EncodeToString([]byte(hexStr)))
	if err != nil || !bytes.Equal(k2, key) {
		t.Fatalf("parse 32B hex b64 key failed: %v", err)
	}
	// Direct hex key (image_item.aeskey).
	k3, err := parseInboundAESKey(hexStr, "")
	if err != nil || !bytes.Equal(k3, key) {
		t.Fatalf("parse direct hex key failed: %v", err)
	}
}

func TestWeixinOCPollCDNDownloadSendAndSessionTimeoutMinus14(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	key := []byte("fedcba9876543210")
	keyHex := hex.EncodeToString(key)
	imgCipher, err := encryptAES128ECB([]byte("decrypted-image-bytes"), key)
	if err != nil {
		t.Fatalf("encrypt fixture: %v", err)
	}

	var (
		pollCount     atomic.Int32
		mu            sync.Mutex
		sentBodies    []map[string]any
		uploadedBytes []byte
		srvURL        string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ilink/bot/getupdates":
			if r.Header.Get("Authorization") != "Bearer oc-bot-token" || r.Header.Get("AuthorizationType") != "ilink_bot_token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			n := pollCount.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ret":             0,
					"get_updates_buf": "buf-step-1",
					"msgs": []map[string]any{
						{
							"msg_id":         "oc-msg-1",
							"from_user_id":   "oc_user_1",
							"message_type":   1,
							"create_time_ms": time.Now().UTC().UnixMilli(),
							"context_token":  "ctx-token-1",
							"item_list": []map[string]any{
								{"type": 1, "text_item": map[string]any{"text": "看看这张图"}, "ref_msg": map[string]any{
									"message_item": map[string]any{"type": 2, "image_item": map[string]any{
										"aeskey": keyHex, "media": map[string]any{"encrypt_query_param": "dl-param-1"},
									}},
								}},
								{
									"type": 2,
									"image_item": map[string]any{
										"aeskey": keyHex,
										"media": map[string]any{
											"encrypt_query_param": "dl-param-1",
											"aes_key":             base64.StdEncoding.EncodeToString([]byte(keyHex)),
										},
									},
								},
							},
						},
					},
				})
				return
			}
			if n == 2 {
				// Simulate -14 session timeout to verify sync_buf & context_token clearing.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ret":    -14,
					"errmsg": "session expired",
				})
				return
			}
			<-r.Context().Done()

		case "/c2c/download":
			_, _ = w.Write(imgCipher)

		case "/ilink/bot/getuploadurl":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"upload_full_url": srvURL + "/c2c/upload",
			})

		case "/c2c/upload":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			uploadedBytes = b
			mu.Unlock()
			w.Header().Set("x-encrypted-param", "enc-handle-99")
			w.WriteHeader(http.StatusOK)

		case "/ilink/bot/sendmessage":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sentBodies = append(sentBodies, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ret": 0})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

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
		Config: config.WeixinOCChannelConfig{
			Enabled:     true,
			BaseURL:     srv.URL,
			CDNBaseURL:  srv.URL + "/c2c",
			BotToken:    "oc-bot-token",
			BotID:       "bot-1",
			PollTimeout: config.Duration(35 * time.Second),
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

	// Receive message from poll #1.
	var ev channel.InboundEvent
	select {
	case ev = <-eventsCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for weixinoc message")
	}

	if ev.MessageID != "oc-msg-1" || ev.Text != "看看这张图" || len(ev.Attachments) != 1 {
		t.Fatalf("unexpected inbound weixinoc event: %+v", ev)
	}
	if ev.Quote == nil || ev.Quote.ImagePath == "" {
		t.Fatal("missing quoted image")
	}
	decrypted, err := os.ReadFile(ev.Attachments[0].LocalPath)
	if err != nil || string(decrypted) != "decrypted-image-bytes" {
		t.Fatalf("unexpected decrypted CDN attachment: %q err=%v", decrypted, err)
	}

	// Wait until poll #2 (-14) clears sync_buf and context_token.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := st.GetContextToken(ctx, "weixinoc", "bot-1", "oc_user_1"); errors.Is(err, store.ErrNotFound) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := st.GetContextToken(ctx, "weixinoc", "bot-1", "oc_user_1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected context_token cleared on -14, got err=%v", err)
	}
	cur, err := st.GetCursor(ctx, "weixinoc", "bot-1")
	if err != nil || cur.SyncBuf != "" {
		t.Fatalf("expected sync_buf cleared on -14, got %+v err=%v", cur, err)
	}

	// Stop poller before testing outbound SendText + SendImage.
	_ = adapter.Close()

	// Persist fresh context_token and test SendText & SendImage.
	if err := st.SaveContextToken(ctx, "weixinoc", "bot-1", "oc_user_1", "fresh-ctx-tok"); err != nil {
		t.Fatalf("SaveContextToken: %v", err)
	}
	if _, err := adapter.SendText(ctx, mcp.SendTextRequest{ChatID: "oc_user_1", Text: "你好"}); err != nil {
		t.Fatalf("SendText failed: %v", err)
	}

	outImg := filepath.Join(t.TempDir(), "reply.png")
	_ = os.WriteFile(outImg, []byte("plain-png-payload"), 0o600)
	if _, err := adapter.SendImage(ctx, mcp.SendImageRequest{ChatID: "oc_user_1", Path: outImg}); err != nil {
		t.Fatalf("SendImage failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sentBodies) != 2 || len(uploadedBytes) == 0 {
		t.Fatalf("expected 2 sendmessage calls and encrypted CDN upload, got sends=%d uploadLen=%d", len(sentBodies), len(uploadedBytes))
	}
}

func TestOCDeferredImageDownloads(t *testing.T) {
	key := []byte("0123456789abcdef")
	image := []byte("\x89PNG\r\n\x1a\nimage-data")
	encrypted, err := encryptAES128ECB(image, key)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := media.NewSandbox(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, full, param string
		plain             bool
		calls             int32
	}{
		{"prefer signed URL", "/signed", "unused", false, 1},
		{"plain image", "/plain", "", true, 1},
		{"expired URL", "/expired", "a+b/c=", false, 2},
		{"untrusted URL", "https://example.invalid/download", "a+b/c=", false, 1},
		{"temporary failure", "/transient", "", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
					t.Error("unexpected authenticated or non-GET download")
				}
				switch r.URL.Path {
				case "/c2c/signed":
				case "/c2c/plain":
					_, _ = w.Write(image)
					return
				case "/c2c/expired":
					w.WriteHeader(http.StatusForbidden)
					return
				case "/c2c/transient":
					if n == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				case "/c2c/download":
					if r.URL.Query().Get("encrypted_query_param") != "a+b/c=" {
						t.Error("unexpected fallback")
					}
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				_, _ = w.Write(encrypted)
			}))
			defer srv.Close()
			base := srv.URL + "/c2c"
			full := tc.full
			if strings.HasPrefix(full, "/") {
				full = base + full
			}
			a := New(Options{Sandbox: sb, DeferMedia: true, Config: config.WeixinOCChannelConfig{BotID: "bot", CDNBaseURL: base, BotToken: "secret"}})
			var msg ocMessage
			raw := `{"from_user_id":"peer","item_list":[{"type":2,"image_item":{"media":{"full_url":"` + full + `","encrypt_query_param":"` + tc.param + `"}}}]}`
			if err := json.Unmarshal([]byte(raw), &msg); err != nil {
				t.Fatal(err)
			}
			if !tc.plain {
				msg.ItemList[0].ImageItem.AESKey = hex.EncodeToString(key)
			}
			ev := a.convertMessage(t.Context(), msg)
			if calls.Load() != 0 {
				t.Fatal("fetched before admission")
			}
			a.ResolveMedia(t.Context(), &ev)
			if calls.Load() != tc.calls || len(ev.Attachments) != 1 || ev.Attachments[0].MimeType != "image/png" {
				t.Fatalf("calls=%d attachments=%+v", calls.Load(), ev.Attachments)
			}
			data, err := os.ReadFile(ev.Attachments[0].LocalPath)
			if err != nil || !bytes.Equal(data, image) {
				t.Fatalf("unexpected image %q, err=%v", data, err)
			}
		})
	}
}

func TestOCMediaFailures(t *testing.T) {
	dir := t.TempDir()
	sb, err := media.NewSandbox(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Block the channel directory to exercise sandbox write failures.
	if err := os.WriteFile(filepath.Join(dir, channelName), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/forbidden", http.StatusFound)
		case "/oversize":
			w.Header().Set("Content-Length", strconv.Itoa(defaultMaxDownloadLen+1))
		case "/busy":
			http.Error(w, "private-body", http.StatusServiceUnavailable)
		case "/slow":
			<-r.Context().Done()
		case "/broken":
			_, _ = io.WriteString(w, "not an image")
		case "/valid":
			_, _ = io.WriteString(w, "\x89PNG\r\n\x1a\nimage-data")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a := New(Options{Sandbox: sb, Logger: logger, Config: config.WeixinOCChannelConfig{CDNBaseURL: srv.URL}})
	if !a.trustedCDNURL("https://novac2c.cdn.weixin.qq.com/c2c/download?sig=abc") {
		t.Fatal("rejected Weixin CDN")
	}
	for _, raw := range []string{"https://novac2c.cdn.weixin.qq.com.invalid/", "https://user@novac2c.cdn.weixin.qq.com/", "http://novac2c.cdn.weixin.qq.com/", "https://novac2c.cdn.weixin.qq.com:444/", "http://127.0.0.1/"} {
		if a.trustedCDNURL(raw) {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, tc := range []struct {
		path, key, reason string
		calls             int32
	}{
		{"/redirect", "", "http_302", 1},
		{"/oversize", "", "too_large", 1},
		{"/busy", "", "http_503", 2},
		{"/slow", "", "timeout", 1},
		{"/broken", "", "invalid_plain_image", 1},
		{"/broken", "private-key", "invalid_key", 1},
		{"/broken", "0123456789abcdef0123456789abcdef", "decrypt_failed", 1},
		{"/valid", "", "save_failed", 1},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			logs.Reset()
			calls.Store(0)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			ref := &ocMediaRef{FullURL: srv.URL + tc.path + "?sig=private-token"}
			att := a.downloadCDNMedia(ctx, "private-chat", channel.KindImage, ref, tc.key, ".jpg", 0)
			if att.LocalPath != "" || att.DownloadErr != tc.reason || calls.Load() != tc.calls {
				t.Fatalf("calls=%d, attachment=%+v", calls.Load(), att)
			}
			if !strings.Contains(logs.String(), "class="+tc.reason) || strings.Contains(logs.String(), "private-") || strings.Contains(logs.String(), srv.URL) || strings.Contains(logs.String(), dir) {
				t.Fatalf("unsafe or missing diagnostic: %s", logs.String())
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	calls.Store(0)
	att := a.downloadCDNMedia(ctx, "peer", channel.KindImage, &ocMediaRef{FullURL: srv.URL + "/busy"}, "", ".jpg", 0)
	if calls.Load() != 0 || att.DownloadErr != "cancelled" {
		t.Fatalf("cancelled download: calls=%d, err=%s", calls.Load(), att.DownloadErr)
	}
}

func TestOCSendReceipts(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.SaveContextToken(t.Context(), channelName, "bot", "peer", "context"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body, wantID, wantError string
	}{
		{`{"message_id":18446744073709551615}`, "18446744073709551615", ""},
		{`{"message_id":"9223372036854775809"}`, "9223372036854775809", ""},
		{`{"message_id":42,"ret":0}`, "42", ""},
		{`{"ret":0}`, "", ""},
		{`{"errcode":0}`, "", ""},
		{`{"ret":0,"errcode":3}`, "", "weixinoc_err_3"},
		{`{"message_id":42,"ret":-1}`, "", "weixinoc_err_-1"},
		{`{"message_id":42,"errcode":-14}`, "", "weixinoc_err_-14"},
		{`{"message_id":0}`, "", "send_unconfirmed"},
		{`{"message_id":18446744073709551616}`, "", "send_unconfirmed"},
		{`{"message_id":-1}`, "", "send_unconfirmed"},
		{`{"message_id":1.5}`, "", "send_unconfirmed"},
		{`{"message_id":"bad"}`, "", "send_unconfirmed"},
		{`{"message_id":null}`, "", "send_unconfirmed"},
		{"{}", "", "send_unconfirmed"},
		{"null", "", "send_unconfirmed"},
		{"{", "", "send_unconfirmed"},
		{"", "", "send_unconfirmed"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, tc.body) }))
		a := New(Options{Store: db, Config: config.WeixinOCChannelConfig{BaseURL: srv.URL, BotID: "bot"}})
		res, err := a.SendText(t.Context(), mcp.SendTextRequest{ChatID: "peer", Text: "test"})
		srv.Close()
		if tc.wantError != "" {
			var gateway *mcp.GatewayError
			if !errors.As(err, &gateway) || gateway.Code != tc.wantError || gateway.Retryable || res.Check() == nil {
				t.Fatalf("response %q: result=%+v err=%v, want %s", tc.body, res, err, tc.wantError)
			}
		} else if err != nil || res.Status != "sent" || res.MessageID == "" || (tc.wantID != "" && res.MessageID != tc.wantID) {
			t.Fatalf("response %q: result=%+v err=%v, want success with ID %q", tc.body, res, err, tc.wantID)
		}
	}
}

func TestPollPageReplayIdentity(t *testing.T) {
	a := New(Options{Config: config.WeixinOCChannelConfig{BotID: "bot"}, DeferMedia: true})
	msg := ocMessage{FromUserID: "peer", ContextToken: "token"}
	page := []ocMessage{msg, msg, {FromUserID: "peer", ContextToken: "next", ClientID: "client"}}
	first, tokens, cur := a.convertPage(t.Context(), "old", "new", page)
	again, _, same := a.convertPage(t.Context(), "old", "old", page)
	if len(first) != 3 || len(again) != 3 || first[0].MessageID == first[1].MessageID || first[2].MessageID != "client" {
		t.Fatal(first, again)
	}
	for i, ev := range first {
		if ev.MessageID == "" || ev.MessageID != again[i].MessageID {
			t.Fatal("unstable replay", i)
		}
	}
	if cur.SyncBuf != "new" || cur.AccountID != "bot" || same.SyncBuf != "" || tokens["peer"] != "next" {
		t.Fatal(cur, same, tokens)
	}
	_, _, empty := a.convertPage(t.Context(), "old", "new", nil)
	if empty != cur {
		t.Fatal(empty)
	}
}
