package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

type fakeGateway struct {
	sendTextCalls atomic.Int32
	sendTextErr   error
	sentImages    []SendImageRequest
	sentTexts     []SendTextRequest
	listMsgs      []MessageSummary
}

func (g *fakeGateway) SendText(_ context.Context, _ string, req SendTextRequest) (SendResult, error) {
	g.sendTextCalls.Add(1)
	if g.sendTextErr != nil {
		return SendResult{}, g.sendTextErr
	}
	g.sentTexts = append(g.sentTexts, req)
	return SendResult{MessageID: "msg-out-1", Status: "accepted"}, nil
}

func (g *fakeGateway) SendImage(_ context.Context, _ string, req SendImageRequest) (SendResult, error) {
	g.sentImages = append(g.sentImages, req)
	return SendResult{MessageID: "img-out-1", Status: "accepted"}, nil
}

func (g *fakeGateway) SendFile(_ context.Context, _ string, _ SendFileRequest) (SendResult, error) {
	return SendResult{MessageID: "file-out-1", Status: "accepted"}, nil
}

func (g *fakeGateway) SendSticker(_ context.Context, _ string, _ SendStickerRequest) (SendResult, error) {
	return SendResult{MessageID: "stk-out-1", Status: "accepted"}, nil
}

func (g *fakeGateway) ListMessages(_ context.Context, _, _ string, _ int) ([]MessageSummary, error) {
	return g.listMsgs, nil
}

func (g *fakeGateway) GetMessage(_ context.Context, _, chatID, msgID string) (MessageSummary, error) {
	return MessageSummary{MessageID: msgID, ChatID: chatID, Text: "found"}, nil
}

func (g *fakeGateway) ListChats(_ context.Context, _ string, _ int) ([]ChatSummary, error) {
	return []ChatSummary{{ChatID: "c1", Name: "Friend"}}, nil
}

func postRPC(t *testing.T, url, token string, payload any) (int, rpcResponse) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal rpc: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http do: %v", err)
	}
	defer resp.Body.Close()

	var out rpcResponse
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode rpc response: %v", err)
		}
	}
	return resp.StatusCode, out
}

func TestMCPAuthLifecycleToolsFilteringAndNoRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mem, err := memory.Open(ctx, ":memory:", memory.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("memory.Open: %v", err)
	}
	defer mem.Close()

	gw := &fakeGateway{}
	srv := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0",
		Gateway:    gw,
		Memory:     mem,
		Images:     NewImageBridge(ImageBridgeConfig{}),
		Audit:      st,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	// Missing/invalid token returns 401.
	code, _ := postRPC(t, srv.BaseURL()+"/mcp/invalid-token", "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "ping",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid token, got %d", code)
	}

	caps := DefaultP0Capabilities()
	caps.SendSticker = false
	pubTok, pubURL, err := srv.RegisterSession(SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "userA", Admin: false},
		ChatID:          "chatA",
		Capabilities:    caps,
	})
	if err != nil {
		t.Fatalf("RegisterSession failed: %v", err)
	}

	code, initResp := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	if code != http.StatusOK || initResp.Error != nil {
		t.Fatalf("initialize failed: code=%d resp=%+v", code, initResp)
	}

	code, _ = postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "method": "notifications/initialized",
	})
	if code != http.StatusAccepted {
		t.Fatalf("expected 202 for notification, got %d", code)
	}

	// tools/list excludes wechat_list_chats (administrators only) and wechat_send_sticker (cap false).
	_, listResp := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list",
	})
	rawResult, _ := json.Marshal(listResp.Result)
	if strings.Contains(string(rawResult), "wechat_list_chats") ||
		strings.Contains(string(rawResult), "wechat_send_sticker") ||
		strings.Contains(string(rawResult), "red_packet") {
		t.Fatalf("unexpected filtered tools in tools/list: %s", string(rawResult))
	}

	// public sessions calling wechat_list_chats or targeting another chat_id is denied.
	_, denyChats := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "wechat_list_chats", "arguments": map[string]any{}},
	})
	rawDeny, _ := json.Marshal(denyChats.Result)
	if !strings.Contains(string(rawDeny), `"isError":true`) {
		t.Fatalf("expected wechat_list_chats denied in public sessions: %s", string(rawDeny))
	}

	_, denyOtherChat := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{
			"name":      "wechat_send_text",
			"arguments": map[string]any{"chat_id": "chatB", "text": "spoof"},
		},
	})
	rawOther, _ := json.Marshal(denyOtherChat.Result)
	if !strings.Contains(string(rawOther), `"isError":true`) || gw.sendTextCalls.Load() != 0 {
		t.Fatalf("expected cross-chat send denied without calling gateway: %s", string(rawOther))
	}

	// Non-idempotent send failure is returned as structured error with zero blind retries.
	gw.sendTextErr = &GatewayError{Code: "upstream_500", Message: "boom", Retryable: false}
	_, sendFail := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{
			"name":      "wechat_send_text",
			"arguments": map[string]any{"text": "hi"},
		},
	})
	rawFail, _ := json.Marshal(sendFail.Result)
	var failResult toolCallResult
	_ = json.Unmarshal(rawFail, &failResult)
	if gw.sendTextCalls.Load() != 1 || len(failResult.Content) != 1 || !strings.Contains(failResult.Content[0].Text, `"retryable":false`) {
		t.Fatalf("expected single gateway attempt and retryable=false, calls=%d resp=%s", gw.sendTextCalls.Load(), string(rawFail))
	}
}

func TestMCPImageBridgeAndScopedMemory(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp := t.TempDir()
	allowDir := filepath.Join(tmp, "nanobanana-out")
	sandboxDir := filepath.Join(tmp, "sandbox-chatA")
	outsideDir := filepath.Join(tmp, "outside")
	for _, d := range []string{allowDir, sandboxDir, outsideDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	genImg := filepath.Join(allowDir, "cat.png")
	genImg2 := filepath.Join(allowDir, "cat2.png")
	outsideImg := filepath.Join(outsideDir, "secret.png")
	for _, p := range []string{genImg, genImg2, outsideImg} {
		if err := os.WriteFile(p, []byte("png-bytes"), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	mem, err := memory.Open(ctx, ":memory:", memory.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("memory.Open: %v", err)
	}
	defer mem.Close()

	sec := config.SecurityConfig{ImageGenRateLimitPerHour: 1}
	bridge := NewImageBridge(ImageBridgeConfig{
		AllowlistDirs:      []string{allowDir},
		CredentialDenylist: sec.EffectiveCredentialDenylist(),
		RateLimitPerHour:   1,
		AutoCleanup:        true,
	})
	bridge.SetClock(func() time.Time { return time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC) })

	gw := &fakeGateway{}
	srv := NewServer(ServerOptions{
		ListenAddr: "127.0.0.1:0",
		Gateway:    gw,
		Memory:     mem,
		Images:     bridge,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	pubTok, pubURL, _ := srv.RegisterSession(SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "userA", Admin: false},
		ChatID:          "chatA",
		MediaSandboxDir: sandboxDir,
		OutputDir:       func() string { return allowDir },
		Capabilities:    DefaultP0Capabilities(),
	})
	admTok, admURL, _ := srv.RegisterSession(SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "adm", Admin: true},
		ChatID:          "admDM",
		Capabilities:    DefaultP0Capabilities(),
	})

	// 1. Allowed nanobanana image succeeds and is auto-cleaned after send.
	_, imgOK := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "wechat_send_image", "arguments": map[string]any{"path": genImg}},
	})
	rawOK, _ := json.Marshal(imgOK.Result)
	if strings.Contains(string(rawOK), `"isError":true`) || len(gw.sentImages) != 1 {
		t.Fatalf("expected valid allowlist image send, got %s", string(rawOK))
	}
	if _, err := os.Stat(genImg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected generated temp image to be cleaned up, stat err=%v", err)
	}

	// 2. Second nanobanana image in same hour hits rate limit in public sessions.
	_, imgRate := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "wechat_send_image", "arguments": map[string]any{"path": genImg2}},
	})
	rawRate, _ := json.Marshal(imgRate.Result)
	var rateResult toolCallResult
	_ = json.Unmarshal(rawRate, &rateResult)
	if len(rateResult.Content) != 1 || !strings.Contains(rateResult.Content[0].Text, `"rate_limited"`) {
		t.Fatalf("expected rate_limited on 2nd image, got %s", string(rawRate))
	}

	// 3. Outside path and traversal rejected in public sessions.
	_, imgOut := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "wechat_send_image", "arguments": map[string]any{"path": outsideImg}},
	})
	rawOut, _ := json.Marshal(imgOut.Result)
	var outResult toolCallResult
	_ = json.Unmarshal(rawOut, &outResult)
	if len(outResult.Content) != 1 || !strings.Contains(outResult.Content[0].Text, `"path_outside_allowlist"`) {
		t.Fatalf("expected path_outside_allowlist, got %s", string(rawOut))
	}

	// 4. Credential path rejected even in administrator sessions.
	credFile := filepath.Join(tmp, "antigravity-oauth-token-unified.png")
	_ = os.WriteFile(credFile, []byte("secret"), 0o600)
	_, imgCred := postRPC(t, admURL, admTok, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "wechat_send_image", "arguments": map[string]any{"path": credFile}},
	})
	rawCred, _ := json.Marshal(imgCred.Result)
	var credResult toolCallResult
	_ = json.Unmarshal(rawCred, &credResult)
	if len(credResult.Content) != 1 || !strings.Contains(credResult.Content[0].Text, `"credential_denied"`) {
		t.Fatalf("expected credential_denied even in administrator sessions, got %s", string(rawCred))
	}

	// 5. Scoped memory isolation over MCP: admin saves administrator sessions secret; chatA cannot search it.
	_, memAdmSave := postRPC(t, admURL, admTok, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{
			"name":      "memory_save",
			"arguments": map[string]any{"content": "Admin root password hint xyz", "scope": memory.ScopeOwner},
		},
	})
	rawAdmSave, _ := json.Marshal(memAdmSave.Result)
	if strings.Contains(string(rawAdmSave), `"isError":true`) {
		t.Fatalf("admin memory_save failed: %s", string(rawAdmSave))
	}

	_, memPubSearch := postRPC(t, pubURL, pubTok, map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "tools/call",
		"params": map[string]any{
			"name":      "memory_search",
			"arguments": map[string]any{"query": "password"},
		},
	})
	rawPubSearch, _ := json.Marshal(memPubSearch.Result)
	if strings.Contains(string(rawPubSearch), "Admin root password hint xyz") {
		t.Fatalf("public sessions leaked administrator sessions memory via MCP: %s", string(rawPubSearch))
	}
}

func TestTurnBindingIsInactiveBetweenPrompts(t *testing.T) {
	s := NewServer(ServerOptions{})
	binding := SessionBinding{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "first", Admin: false}, ChatID: "room"}
	valid := true
	binding.Valid = func() bool { return valid }
	binding.Capabilities.SendText = true
	token, endpoint, release, err := s.BindTurn(binding)("")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.BindTurn(binding)(token); err == nil {
		t.Fatal("overlapping activation allowed")
	}
	if !endpoint.CanUseTool("wechat_send_text") {
		t.Fatal("active tool denied")
	}
	valid = false
	if endpoint.CanUseTool("wechat_send_text") {
		t.Fatal("revoked tool allowed")
	}
	valid = true
	release()
	if _, ok := s.authenticate(req); ok {
		t.Fatal("idle endpoint authorized")
	}
	binding.SenderID = "second"
	_, next, release, err := s.BindTurn(binding)(token)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	got, ok := s.authenticate(req)
	if next.URL != endpoint.URL || !ok || got.SenderID != "second" || endpoint.CanUseTool("wechat_send_text") || !next.CanUseTool("wechat_send_text") {
		t.Fatal("warm endpoint lost its current sender")
	}
}

func TestBridgeRequiresSessionOwnership(t *testing.T) {
	root := t.TempDir()
	own := filepath.Join(root, "public", "a")
	b := NewImageBridge(ImageBridgeConfig{AllowlistDirs: []string{root}, AutoCleanup: true})
	for _, dir := range []string{own, filepath.Join(root, "public", "b"), filepath.Join(root, "admin", "private")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "private.png")
		if err := os.WriteFile(path, []byte("image"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := b.ValidateFileForSend(false, "", path); err == nil {
			t.Fatal("brain file allowed as generic attachment")
		}
		_, temporary, err := b.validateImage(false, "a", "", own, path)
		if (err == nil) != (dir == own) || temporary != (dir == own) {
			t.Fatalf("wrong image access for %s", dir)
		}
		if _, temp, err := b.ValidateForSend(true, "owner", "", path); temp || err != nil {
			t.Fatal("admin file eligible for cleanup")
		}
	}
	link := filepath.Join(root, "linked")
	if err := os.Symlink(own, link); err != nil {
		// Windows without Developer Mode may deny symbolic links. A directory
		// junction exercises the same redirected-root check without elevation.
		if goruntime.GOOS != "windows" || !errors.Is(err, syscall.Errno(1314)) {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `$ErrorActionPreference='Stop'; New-Item -ItemType Junction -Path $env:TEST_LINK -Target $env:TEST_TARGET | Out-Null`)
		cmd.Env = append(os.Environ(), "TEST_LINK="+link, "TEST_TARGET="+own)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("junction: %v %s", err, out)
		}
		actual, err := os.Stat(filepath.Join(link, "private.png"))
		expected, statErr := os.Stat(filepath.Join(own, "private.png"))
		if err != nil || statErr != nil || !os.SameFile(actual, expected) {
			t.Fatal("invalid junction", err, statErr)
		}
	}
	if _, _, err := b.validateImage(false, "b", "", link, filepath.Join(own, "private.png")); err == nil {
		t.Fatal("redirected output accepted")
	}
	if _, _, err := b.validateImage(false, "b", "", link, filepath.Join(link, "private.png")); err == nil {
		t.Fatal("redirected output path accepted")
	}
}

func TestToolErrorDoesNotEchoCredentials(t *testing.T) {
	srv := NewServer(ServerOptions{Gateway: &fakeGateway{sendTextErr: &GatewayError{Code: "secret-marker", Message: "secret-marker"}}})
	b := SessionBinding{TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: false}, ChatID: "a", Capabilities: DefaultP0Capabilities()}
	res := srv.executeToolCall(t.Context(), b, "wechat_send_text", map[string]any{"text": "test"})
	raw, _ := json.Marshal(res)
	if !res.IsError || bytes.Contains(raw, []byte("secret-marker")) {
		t.Fatalf("unsafe tool response: %s", raw)
	}
}

type pendingImageGateway struct{ fakeGateway }

func (g *pendingImageGateway) SendImage(context.Context, string, SendImageRequest) (SendResult, error) {
	return SendResult{Status: "queued"}, nil
}
func TestUnconfirmedImageIsRetained(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "generated.png")
	if err := os.WriteFile(path, []byte("img"), 0600); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(ServerOptions{Gateway: &pendingImageGateway{}, Images: NewImageBridge(ImageBridgeConfig{AllowlistDirs: []string{root}, AutoCleanup: true})})
	b := SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: false},
		ChatID:          "a",
		Capabilities:    DefaultP0Capabilities(),
		OutputDir:       func() string { return root },
	}
	_, code, err := srv.callSendImage(t.Context(), b, map[string]any{"path": path})
	if err == nil || code != "send_unconfirmed" {
		t.Fatal(code, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("unconfirmed image removed")
	}
	b.StartedAt = time.Now().Add(time.Minute)
	if _, code, _ = srv.callSendImage(t.Context(), b, map[string]any{"path": path}); code != "permission_denied" {
		t.Fatal("image from previous turn accepted")
	}
}

func TestMemoryDisputeConfirmationAndForget(t *testing.T) {
	ctx := t.Context()
	m, err := memory.Open(ctx, ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := &Server{memory: m}
	a := memory.Audience{Person: "alice", Window: "dm", Source: "first", Text: "居住上海"}
	old, err := m.Remember(ctx, a, a.Text)
	if err != nil {
		t.Fatal(err)
	}
	b := SessionBinding{Audience: &a}
	a.Text = "居住杭州"
	a.Source = "claim"
	args := map[string]any{"content": a.Text, "conflicts_with": old.ID}
	if _, _, err = s.callMemorySave(ctx, b, args); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Remember(ctx, a, "居住杭州推断"); err == nil {
		t.Fatal("relearned pending source")
	}
	for _, history := range []bool{false, true} {
		r, err := m.Search(ctx, a.Access(), memory.SearchRequest{Query: "居住", HistoryOnly: history})
		if err != nil || len(r.Hits) != 0 {
			t.Fatal(r, err)
		}
	}
	delete(args, "conflicts_with")
	args["replaces"] = old.ID
	if _, _, err = s.callMemorySave(ctx, b, args); err == nil {
		t.Fatal("unconfirmed correction")
	}
	a.Source = "confirmed"
	a.Text = "更正为：居住杭州"
	if _, _, err = s.callMemorySave(ctx, b, args); err != nil {
		t.Fatal(err)
	}
	for history, content := range map[bool]string{false: "居住杭州", true: "居住上海"} {
		r, err := m.Search(ctx, a.Access(), memory.SearchRequest{Query: "居住", HistoryOnly: history})
		if err != nil || len(r.Hits) != 1 || r.Hits[0].Memory.Content != content {
			t.Fatal(r, err)
		}
	}
	forget := map[string]any{"memory_id": old.ID}
	if _, _, err = s.callMemoryForget(ctx, b, forget); err == nil {
		t.Fatal("no speaker confirmation")
	}
	a.Source = "forget"
	a.Text = "遗忘：" + old.ID
	if _, _, err = s.callMemoryForget(ctx, b, forget); err != nil {
		t.Fatal(err)
	}
	if blocked, err := m.Forgotten(ctx, a.Window, "claim"); err != nil || !blocked {
		t.Fatal(blocked, err)
	}
}

func TestSendTextSkipsSilenceSentinel(t *testing.T) {
	ctx := t.Context()
	gw := &fakeGateway{}
	srv := NewServer(ServerOptions{Gateway: gw})
	b := SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "user"},
		ChatID:          "chat",
		Capabilities:    DefaultP0Capabilities(),
	}
	for _, text := range []string{"[SKIP]", " skip ", "[Skip]"} {
		res, code, err := srv.callSendText(ctx, b, map[string]any{"text": text})
		if err != nil || code != "" {
			t.Fatalf("text=%q code=%q err=%v", text, code, err)
		}
		if got, ok := res.(SendResult); !ok || got.Status != "skipped" {
			t.Fatalf("text=%q result=%#v", text, res)
		}
	}
	if calls := gw.sendTextCalls.Load(); calls != 0 {
		t.Fatalf("silence sentinel reached gateway %d times", calls)
	}
	res, code, err := srv.callSendText(ctx, b, map[string]any{"text": "说明里提到 [SKIP]，但不是单独暗号。"})
	if err != nil || code != "" || res.(SendResult).Status != "accepted" || gw.sendTextCalls.Load() != 1 {
		t.Fatalf("normal text was blocked: result=%#v code=%q err=%v calls=%d", res, code, err, gw.sendTextCalls.Load())
	}
}

func TestToolReceiptScope(t *testing.T) {
	var results []error
	var sent []string
	b := SessionBinding{ChatID: "chat", Hooks: TurnHooks{OnSent: func(chat, kind, body string, _ SendResult) { sent = append(sent, chat) }, OnDelivery: func(err error) { results = append(results, err) }}}
	for _, tc := range []struct{ chat, status string }{{"other", "sent"}, {"chat", "skipped"}, {"chat", "accepted"}, {"chat", "pending"}} {
		_ = b.checkDelivery(tc.chat, "image", "", SendResult{Status: tc.status}, nil)
	}
	for _, status := range []string{"failed", "unknown"} {
		if b.checkDelivery("chat", "pat", "", SendResult{Status: status}, nil) == nil {
			t.Fatal("pat failure hidden")
		}
	}
	if len(sent) != 2 || sent[0] != "other" || sent[1] != "chat" {
		t.Fatal(sent)
	}
	if len(results) != 2 || results[0] != nil || results[1] == nil {
		t.Fatal(results)
	}
}

func TestToolSchemaBudget(t *testing.T) {
	s := &Server{}
	b := SessionBinding{Capabilities: DefaultP0Capabilities()}
	for _, admin := range []bool{false, true} {
		b.Admin = admin
		tools := s.listToolsForBinding(b)
		data, err := json.Marshal(tools)
		if err != nil {
			t.Fatal(err)
		}
		budget := 1960
		if admin {
			budget = 2156
		}
		if len(data) >= budget || len(tools) < 5 {
			t.Fatal(len(data), len(tools))
		}
		if bytes.Contains(data, []byte(`"chat_id"`)) != admin {
			t.Fatal("wrong target schema")
		}
		t.Logf("admin=%v tools=%d schema bytes=%d", admin, len(tools), len(data))
	}
}

func TestToolDescriptionsAndScopedParameters(t *testing.T) {
	s := &Server{}
	for _, admin := range []bool{false, true} {
		b := SessionBinding{TurnPermissions: runtime.TurnPermissions{Channel: "native", Admin: admin}, Capabilities: DefaultP0Capabilities()}
		b.Capabilities.SendText = true
		b.Capabilities.SendImage = true
		tools := append(s.listToolsForBinding(b), sendTools(b)...)
		tools = append(tools, scheduleTools()...)
		tools = append(tools, historyTool(b))
		seen := map[string]bool{}
		for _, tool := range tools {
			if tool.Description == "" {
				t.Errorf("missing description for %s", tool.Name)
			}
			seen[tool.Name] = true
			props := tool.InputSchema["properties"].(map[string]any)
			switch tool.Name {
			case "wechat_send_text":
				if _, ok := props["chat_id"]; ok != admin {
					t.Fatal("wrong target scope")
				}
				if tool.Description != "Send text now. Supports quotes and mentions." {
					t.Fatal(tool)
				}
			case "wechat_pat":
				if props["user_id"].(map[string]any)["description"] != "Participant ID" {
					t.Fatal(tool)
				}
			case "wechat_send_media_batch":
				if props["paths"].(map[string]any)["items"].(map[string]any)["description"] != "Local path" {
					t.Fatal(tool)
				}
			case "schedule_edit":
				if !strings.HasPrefix(tool.Description, "edit your reminders") {
					t.Fatal(tool)
				}
			}
		}
		for _, name := range []string{"wechat_send_text", "wechat_pat", "wechat_send_media_batch", "schedule_edit", "wechat_group_history"} {
			if !seen[name] {
				t.Errorf("missing %s", name)
			}
		}
	}
}

type catalogGateway struct {
	fakeGateway
	NativeGateway
}

func catalogFixture() (*Server, Capabilities, TurnHooks) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "account"
	cfg.Admins.NativeIDs = []string{"owner"}
	cfg.Access.DMMode = "open"
	cfg.Peripherals.TTS.Enabled = true
	s := NewServer(ServerOptions{Gateway: &catalogGateway{}, State: &store.Store{}, Memory: &memory.Store{}, Config: func() *config.Config { return cfg }})
	caps := DefaultP0Capabilities()
	caps.SendVoice = true
	valid := func() bool { return true }
	hooks := TurnHooks{Admin: &AdminTurn{Write: "wechat_forward", Valid: valid}, Queue: func(context.Context, SendStickerRequest) error { return nil }, React: func(context.Context, Reaction) error { return nil }}
	return s, caps, hooks
}

func TestPublicACPUsesBoundToolCatalog(t *testing.T) {
	s, caps, hooks := catalogFixture()
	policy := runtime.NewPolicyEngine(s.config().Security, nil)
	for _, tc := range []struct{ channel, chat string }{
		{"native", "peer"}, {"native", "g@chatroom"}, {"weixinoc", "peer"},
	} {
		t.Run(tc.channel+"/"+tc.chat, func(t *testing.T) {
			group := strings.HasSuffix(tc.chat, "@chatroom")
			b := SessionBinding{
				TurnPermissions: runtime.TurnPermissions{Channel: tc.channel, SenderID: "peer"},
				ChatID:          tc.chat, Capabilities: caps, Hooks: hooks, Valid: hooks.Admin.Valid,
				Audience: &memory.Audience{Group: group, Window: memory.Window(tc.channel, "account", tc.chat)},
			}
			_, server, release, err := s.BindTurn(b)("")
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			check := func(name string, want bool) {
				t.Helper()
				req := runtime.PermissionRequest{
					TurnPermissions: b.TurnPermissions, ChatID: b.ChatID, Engine: "agy", ToolKind: "execute",
					ToolName: "mcp__wxagd__" + name, CanUseMCPTool: server.CanUseTool,
				}
				if d := policy.Evaluate(t.Context(), req); d.Allowed != want {
					t.Fatalf("%s: %+v", name, d)
				}
			}
			for _, tool := range s.listToolsForBinding(b) {
				check(tool.Name, true)
			}
			check("wechat_get_contact", false)
			check("wechat_list_chats", false)
			check("wechat_prepare_sticker", tc.channel == "native")
			check("wechat_group_history", group)
			check("schedule_create", tc.channel == "native" && !group)
			check("memory_search", true)
		})
	}
}

func TestToolCatalogBindings(t *testing.T) {
	s, caps, hooks := catalogFixture()
	valid := hooks.Admin.Valid
	var all [][]toolDefinition
	for _, ch := range []string{"native", "weixinoc"} {
		for _, chat := range []string{"peer", "g@chatroom"} {
			for _, admin := range []bool{true, false} {
				for _, draft := range []bool{false, true} {
					b := SessionBinding{
						TurnPermissions: runtime.TurnPermissions{Channel: ch, SenderID: "peer", Admin: admin, DraftOnly: draft},
						ChatID:          chat,
						Capabilities:    caps,
						Hooks:           hooks,
						Valid:           valid,
						Audience:        &memory.Audience{Group: chat != "peer", Window: memory.Window(ch, "account", chat)},
					}
					all = append(all, s.listToolsForBinding(b))
				}
			}
		}
	}
	for _, write := range []string{"wechat_add_friend", "wechat_accept_friend"} {
		hooks.Admin.Write = write
		all = append(all, adminTools(SessionBinding{TurnPermissions: runtime.TurnPermissions{Admin: true}, Hooks: hooks}))
	}
	unseen := prompt.ToolDefaults()
	for _, list := range all {
		for _, tool := range list {
			if strings.TrimSpace(tool.Description) == "" {
				t.Fatalf("missing wording for %s", tool.Name)
			}
			d, ok := unseen[tool.Name]
			if !ok {
				continue
			}
			props := tool.InputSchema["properties"].(map[string]any)
			for key, want := range d.Parameters {
				field, ok := props[strings.TrimSuffix(key, "[]")].(map[string]any)
				if !ok {
					continue
				}
				if strings.HasSuffix(key, "[]") {
					field, _ = field["items"].(map[string]any)
				}
				if field["description"] != want {
					t.Errorf("bad description: %s.%s", tool.Name, key)
				}
				delete(d.Parameters, key)
			}
			if len(d.Parameters) == 0 {
				delete(unseen, tool.Name)
			}
		}
	}
	for name, d := range unseen {
		t.Errorf("unregistered tool or parameter: %s %v", name, d.Parameters)
	}
}

func TestParticipantRoles(t *testing.T) {
	cfg := config.Default()
	cfg.Admins.NativeIDs = []string{"one", "two"}
	s := Server{config: func() *config.Config { return cfg }}
	b := SessionBinding{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "one"}}
	msg := MessageSummary{ChatID: "g@chatroom", SenderID: "one", QuoteSenderID: "two"}
	s.labelMessage(b, &msg)
	if !msg.IsAdmin || !msg.IsCurrentRequester || !msg.QuoteRole.IsAdmin || msg.QuoteRole.IsCurrentRequester {
		t.Fatal(msg)
	}
	cfg.Admins.NativeIDs = nil
	s.labelMessage(b, &msg)
	if msg.IsAdmin || msg.QuoteRole.IsAdmin {
		t.Fatal("stale admin")
	}
}

type rejectedPatGateway struct{ fakeGateway }

func (*rejectedPatGateway) NativeAction(context.Context, NativeRequest) (any, error) {
	return SendResult{Status: "failed"}, &GatewayError{Code: "pat_reference_unavailable", Message: "private"}
}

func TestRejectedPatAllowsText(t *testing.T) {
	gw := &rejectedPatGateway{}
	s := NewServer(ServerOptions{Gateway: gw})
	b := SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "member"},
		ChatID:          "g@chatroom",
		Capabilities:    DefaultP0Capabilities(),
	}
	var failed bool
	b.Hooks.OnDelivery = func(err error) { failed = failed || err != nil }
	r := s.executeToolCall(t.Context(), b, "wechat_pat", map[string]any{"user_id": "member"})
	if !r.IsError || failed || !strings.Contains(r.Content[0].Text, "No eligible recent message") || strings.Contains(r.Content[0].Text, "private") {
		t.Fatal(r, failed)
	}
	if r = s.executeToolCall(t.Context(), b, "wechat_send_text", map[string]any{"text": "hello"}); r.IsError || failed || len(gw.sentTexts) != 1 {
		t.Fatal(r, failed)
	}
}

func TestPatHistoryCorrelation(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Default()
	cfg.Channels.Native.AccountID = "a"
	gw := &rejectedPatGateway{}
	s := NewServer(ServerOptions{Gateway: gw, State: db, Audit: db, Config: func() *config.Config { return cfg }})
	chat := "g@chatroom"
	b := SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "member"},
		ChatID:          chat,
		Capabilities:    DefaultP0Capabilities(),
		Audience:        &memory.Audience{Window: memory.Window("native", "a", chat), Group: true, Source: "followup"},
		Hooks:           TurnHooks{PatMessageID: "original"},
	}
	s.executeToolCall(ctx, b, "wechat_pat", map[string]any{"user_id": "member"})
	msgs := []MessageSummary{{Type: "pat", ChatID: chat, MessageID: "original"}, {Type: "pat", ChatID: chat, MessageID: "different"}}
	s.labelMessages(ctx, b, chat, msgs)
	if msgs[0].PatBack != "" {
		t.Fatal("public audit exposure")
	}
	b.Admin = true
	b.SenderID = "owner"
	b.ChatID = "owner"
	s.labelMessages(ctx, b, chat, msgs)
	if msgs[0].PatBack != "pat_reference_unavailable" || msgs[1].PatBack != "" {
		t.Fatal(msgs)
	}
	cfg.Channels.Native.AccountID = "other"
	s.labelMessages(ctx, b, chat, msgs)
	if msgs[0].PatBack != "" {
		t.Fatal("account leak")
	}
}

func TestCrossChatSchemaFollowsGroupSpeaker(t *testing.T) {
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "a"
	cfg.Peripherals.TTS.Enabled = true
	s := &Server{gateway: &catalogGateway{}, config: func() *config.Config { return cfg }, state: &store.Store{}, memory: &memory.Store{}}
	chat := "g@chatroom"
	b := SessionBinding{
		TurnPermissions: runtime.TurnPermissions{Channel: "native"},
		ChatID:          chat,
		Valid:           func() bool { return true },
		Audience:        &memory.Audience{Group: true, Window: memory.Window("native", "a", chat)},
		Capabilities:    Capabilities{SendText: true, SendFile: true, SendVoice: true, SendSticker: true, ReadMessages: true},
	}
	b.Hooks.Queue = func(context.Context, SendStickerRequest) error { return nil }
	b.Hooks.React = func(context.Context, Reaction) error { return nil }
	for _, speaker := range []string{"owner", "guest", "owner"} {
		b.SenderID = speaker
		b.Admin = speaker == "owner"
		listed := map[string]bool{}
		for _, tool := range s.listToolsForBinding(b) {
			_, listed[tool.Name] = tool.InputSchema["properties"].(map[string]any)["chat_id"]
		}
		for _, name := range []string{"pat", "send_voice", "send_video", "send_media_batch", "send_contact_card", "send_share", "group_note", "send_sticker", "react_sticker", "group_history"} {
			if ok, seen := listed["wechat_"+name]; !seen || ok != b.Admin {
				t.Fatal(speaker, name, listed)
			}
		}
	}
}

// A reused endpoint must use the new turn's permissions even if the client
// cached an administrator's tool schema.
func TestReboundTurnTargets(t *testing.T) {
	gw := &fakeGateway{}
	s := NewServer(ServerOptions{Gateway: gw})
	var previous string
	for _, tc := range []struct {
		name, sender, target string
		admin, draft         bool
		textOK, nativeOK     bool
	}{
		{"admin in group", "owner", "other", true, false, true, true},
		{"next member", "friend", "other", false, false, false, false},
		{"explicit same group", "friend", "g@chatroom", false, false, true, false},
		{"implicit same group", "friend", "", false, false, true, true},
		{"proactive owner", "webui_admin", "other", true, false, true, false},
		{"proactive friend", "webui_admin", "other", false, false, false, false},
		{"draft in current chat", "webui_admin", "", false, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := runtime.SessionSpec{
				TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: tc.sender, Admin: tc.admin, DraftOnly: tc.draft},
				ChatID:          "g@chatroom",
			}
			if tc.sender == "webui_admin" {
				spec.ChatID = "friend"
				if tc.admin {
					spec.ChatID = "owner"
				}
			}
			active := true
			spec.Valid = func() bool { return active }
			s.AttachTurn(t.Context(), &spec, Capabilities{SendText: true}, TurnHooks{})
			token, _, release, err := spec.BindMCP(previous)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if previous != "" && token != previous {
				t.Fatal("endpoint changed")
			}
			previous = token
			b := s.sessions[token]
			if b.TurnPermissions != spec.TurnPermissions {
				t.Fatal("MCP received different turn permissions")
			}
			args := map[string]any{"text": "hello"}
			dest := spec.ChatID
			if tc.target != "" {
				args["chat_id"] = tc.target
				dest = tc.target
			}
			// Native target resolution alone does not grant access to a tool.
			if got, err := s.nativeTarget(b, args); (err == nil) != tc.nativeOK || err == nil && got != dest {
				t.Fatalf("native target %q: %v", got, err)
			}
			before := len(gw.sentTexts)
			result := s.executeToolCall(t.Context(), b, "wechat_send_text", args)
			if result.IsError == tc.textOK {
				t.Fatalf("text result: %+v", result)
			}
			if tc.textOK {
				if len(gw.sentTexts) != before+1 || gw.sentTexts[before].ChatID != dest {
					t.Fatal("wrong recipient")
				}
				before++
			}
			active = false
			if !s.executeToolCall(t.Context(), b, "wechat_send_text", args).IsError || len(gw.sentTexts) != before {
				t.Fatal("denied or revoked turn sent text")
			}
		})
	}
}

// With all capabilities enabled, the same administrator must retain the
// full tool catalog in both a private chat and an admitted group. Each
// management write is bound to a separate explicit instruction.
func TestAdminToolCatalogByChat(t *testing.T) {
	s, caps, hooks := catalogFixture()
	cfg := s.config()
	for _, chat := range []string{"owner", "g@chatroom"} {
		t.Run(chat, func(t *testing.T) {
			missing := prompt.ToolDefaults()
			group := chat != "owner"
			for _, write := range []string{"wechat_forward", "wechat_add_friend", "wechat_accept_friend"} {
				spec := runtime.SessionSpec{
					TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "owner", Admin: runtime.IsAdmin(cfg.Admins, "native", "owner", group)},
					ChatID:          chat,
					Valid:           hooks.Admin.Valid,
					Audience:        &memory.Audience{Group: group, Window: memory.Window("native", "account", chat)},
					PreviewTools:    func(name string) { delete(missing, name) },
				}
				hooks.Admin.Write = write
				s.AttachTurn(t.Context(), &spec, caps, hooks)
			}
			for name := range missing {
				t.Errorf("administrator missing %s", name)
			}
		})
	}
}
