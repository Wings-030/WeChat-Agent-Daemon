package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wechat-agent-daemon/internal/backup"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/pipeline"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func TestQRBindsWeixinOCPrivateOwner(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "confirmed", "bot_token": "test-private-token", "ilink_bot_id": "bot",
			"ilink_user_id": r.URL.Query().Get("qrcode"),
		})
	}))
	defer upstream.Close()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("channels:\n  weixinoc:\n    base_url: "+upstream.URL+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mgr, err := config.NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Options{ConfigManager: mgr})
	for _, owner := range []string{"first", "second", "group@chatroom"} {
		rec := httptest.NewRecorder()
		srv.handleWeixinOCQRPoll(rec, httptest.NewRequest(http.MethodGet, "/api/channels/weixinoc/qr/"+owner, nil))
		if strings.Contains(rec.Body.String(), "test-private-token") {
			t.Fatal("response contains bot credential")
		}
		if owner == "group@chatroom" {
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("unexpected group status %d", rec.Code)
			}
			break
		}
		ids := mgr.Get().Admins.WeixinOCIDs
		if rec.Code != http.StatusOK || len(ids) != 1 || ids[0] != owner {
			t.Fatalf("owner not bound: %v (%d)", ids, rec.Code)
		}
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.DetermineProfile(saved.Admins, "weixinoc", "second", false) != runtime.ProfileAdminPrivate {
		t.Fatal("owner was not persisted")
	}
}

type stubProactiveRuntime struct{}

func (stubProactiveRuntime) Draft(context.Context, string, string, string) (string, error) {
	return "草稿", nil
}
func (stubProactiveRuntime) Name() string { return "stub" }
func (stubProactiveRuntime) RunTurn(_ context.Context, _ runtime.SessionSpec, _ runtime.PromptInput, _ func(runtime.TurnEvent)) (runtime.TurnResult, error) {
	return runtime.TurnResult{
		SessionID:  "pro-sess-1",
		Text:       "早安呀！记得喝水哦。",
		StopReason: "end_turn",
	}, nil
}
func (stubProactiveRuntime) ResetSession(context.Context, string, string) error { return nil }
func (stubProactiveRuntime) CancelTurn(context.Context, string, string) error   { return nil }
func (stubProactiveRuntime) Close() error                                       { return nil }

type proactiveChannel struct {
	channel.Channel
	sent []mcp.SendTextRequest
}

func (*proactiveChannel) Name() string                   { return "native" }
func (*proactiveChannel) Capabilities() mcp.Capabilities { return mcp.Capabilities{} }
func (*proactiveChannel) Status() channel.HealthStatus {
	return channel.HealthStatus{Channel: "native"}
}
func (c *proactiveChannel) SendText(_ context.Context, req mcp.SendTextRequest) (mcp.SendResult, error) {
	c.sent = append(c.sent, req)
	return mcp.SendResult{Status: "sent"}, nil
}

func TestWebUIAuthConfigHotReloadPauseAndProactive(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	initialYAML := `
channels:
  native:
    enabled: true
    account_id: test
    token: mock
daemon:
  data_dir: ` + filepath.ToSlash(dir) + `
peripherals:
  stt:
    enabled: false
    api_key: super-secret-stt-key
  tts:
    api_key: super-secret-tts-key
webui:
  enabled: true
  listen_addr: 127.0.0.1:0
  admin_token: admin-secret-token-123
`
	if err := os.WriteFile(cfgPath, []byte(initialYAML), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfgMgr, err := config.NewManager(cfgPath)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	st, err := store.Open(ctx, cfgMgr.Get().Daemon.DBPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mem, err := memory.Open(ctx, cfgMgr.Get().Daemon.MemoryDBPath, memory.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("memory.Open: %v", err)
	}
	defer mem.Close()

	reg := channel.NewRegistry()
	eng := pipeline.NewEngine(pipeline.Options{
		Config:   cfgMgr.Get,
		Store:    st,
		Memory:   mem,
		Runtime:  stubProactiveRuntime{},
		Channels: reg,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	defer eng.Close()

	srv := NewServer(Options{
		ListenAddr:    "127.0.0.1:0",
		AdminToken:    cfgMgr.Get().WebUI.AdminToken,
		Version:       "test",
		Backups:       &backup.Manager{Root: filepath.Join(dir, "backups"), Paths: [3]string{cfgMgr.Get().Daemon.DBPath, cfgMgr.Get().Daemon.MemoryDBPath, cfgPath}},
		ConfigManager: cfgMgr,
		Store:         st,
		Memory:        mem,
		Pipeline:      eng,
		Channels:      reg,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// 1. Static index.html is embedded and served at /.
	resp, err := client.Get(srv.BaseURL() + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / failed: resp=%v err=%v", resp, err)
	}
	indexBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(indexBytes), "WeChat-Agent-Daemon") {
		t.Fatalf("unexpected embedded index.html")
	}

	// 2. Unauthenticated API calls must return 401.
	resp, _ = client.Get(srv.BaseURL() + "/api/overview")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /api/overview, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 3. Wrong token rejected; valid token sets HttpOnly cookie.
	resp, _ = client.Post(srv.BaseURL()+"/api/auth/login", "application/json", strings.NewReader(`{"token":"wrong"}`))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong login token, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp, err = client.Post(srv.BaseURL()+"/api/auth/login", "application/json", strings.NewReader(`{"token":"admin-secret-token-123"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("valid login failed: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	a := memory.Audience{Person: "stranger", Window: "dm", Source: "1"}
	if _, err := mem.Remember(ctx, a, "contact-dm-body"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		client   *http.Client
		body     string
		code     int
		wantBody bool
	}{{http.DefaultClient, "{}", 401, false}, {client, `{"person":"stranger"}`, 400, false}, {client, "{}", 200, true}} {
		resp, err = tc.client.Post(srv.BaseURL()+"/api/memory", "application/json", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.code || strings.Contains(string(data), "contact-dm-body") != tc.wantBody {
			t.Fatal(resp.StatusCode, string(data))
		}
	}
	for _, view := range []string{"memory", "tools", "denied"} {
		resp, err = client.Get(srv.BaseURL() + "/api/activity?view=" + view)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || strings.Contains(string(raw), "contact-dm-body") || strings.Contains(string(raw), "ArgsSummary") {
			t.Fatal(view, resp.StatusCode)
		}
	}
	for _, authorized := range []bool{false, true} {
		req, err := http.NewRequest("POST", srv.BaseURL()+"/api/tasks", strings.NewReader(`{"action":"list"}`))
		if err != nil {
			t.Fatal(err)
		}
		if authorized {
			req.Header.Set("X-Wxagd-Action", "admin")
		}
		result, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		result.Body.Close()
		if (result.StatusCode == 200) != authorized {
			t.Fatal(result.StatusCode)
		}
	}
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"memory/export", "{}", 200},
		{"memory/export", `{"owner":"stranger"}`, 400},
		{"memory/export", "{}{}", 400},
		{"memory/pair", `{"action":"link","pair":["x","y","a","b"]}`, 409},
		{"backups", `{"action":"interval","interval":"30m"}`, 400},
		{"backups", `{"action":"interval","interval":"90m"}`, 200},
		{"backups", `{"action":"interval","interval":"0s"}`, 200},
		{"backups", `{"action":"create"}`, 200},
		{"backups", `{"action":"list"}`, 200},
		{"backups", `{"action":"verify","id":"../"}`, 409},
		{"backups", `{"action":"restore"}`, 400},
	} {
		req, err := http.NewRequest("POST", srv.BaseURL()+"/api/"+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Wxagd-Action", "admin")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != tc.status || strings.Contains(string(data), "private-body") || strings.Contains(string(data), "super-secret") || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatal(tc, res.StatusCode, err)
		}
	}
	// 4. GET /api/config must NEVER leak raw secrets.
	resp, err = client.Get(srv.BaseURL() + "/api/config")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/config failed: %v", err)
	}
	cfgBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(cfgBody), "super-secret-tts-key") || strings.Contains(string(cfgBody), "super-secret-stt-key") || strings.Contains(string(cfgBody), "admin-secret-token-123") {
		t.Fatalf("GET /api/config leaked secrets: %s", string(cfgBody))
	}

	// 5. PUT /api/config preserves blank secrets and hot-reloads persona.
	var cfgResp struct {
		Config map[string]any `json:"config"`
	}
	_ = json.Unmarshal(cfgBody, &cfgResp)
	cfgResp.Config["persona"] = map[string]any{"system_prompt": "更新后的 Agent 人格"}
	peripherals := cfgResp.Config["peripherals"].(map[string]any)
	tts := peripherals["tts"].(map[string]any)
	tts["enabled"] = true
	tts["reference_id"] = "voice-id"
	peripherals["stt"].(map[string]any)["base_url"] = "https://voice.example/v1"
	peripherals["embedding"].(map[string]any)["base_url"] = "https://memory.example/v1"
	putBytes, _ := json.Marshal(map[string]any{"config": cfgResp.Config})
	putReq, _ := http.NewRequest(http.MethodPut, srv.BaseURL()+"/api/config", bytes.NewReader(putBytes))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := client.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(putResp.Body)
		t.Fatalf("PUT /api/config failed: status=%d body=%s err=%v", putResp.StatusCode, string(b), err)
	}
	putResp.Body.Close()
	if c := cfgMgr.Get().Peripherals.TTS; !c.Enabled || c.ReferenceID != "voice-id" || c.APIKey != "super-secret-tts-key" {
		t.Fatal("TTS reload failed")
	}

	if p := cfgMgr.Get().Peripherals; p.STT.BaseURL != "https://voice.example/v1" || p.Embedding.BaseURL != "https://memory.example/v1" {
		t.Fatal("peripheral base URLs were not saved")
	}
	if cfgMgr.Get().Persona.SystemPrompt != "更新后的 Agent 人格" {
		t.Fatalf("expected hot-reloaded persona, got %q", cfgMgr.Get().Persona.SystemPrompt)
	}
	if cfgMgr.Get().Peripherals.STT.APIKey != "super-secret-stt-key" {
		t.Fatalf("expected untouched STT API key preserved after blank submit")
	}

	// 6. Emergency pause / resume toggles pipeline state.
	resp, _ = client.Post(srv.BaseURL()+"/api/control/pause", "application/json", nil)
	resp.Body.Close()
	if !eng.IsPaused() {
		t.Fatalf("expected engine paused")
	}
	resp, _ = client.Post(srv.BaseURL()+"/api/control/resume", "application/json", nil)
	resp.Body.Close()
	if eng.IsPaused() {
		t.Fatalf("expected engine resumed")
	}

	// 7. Manual proactive sends reach the selected channel.
	out := &proactiveChannel{}
	reg.Register(out)
	resp, err = client.Post(srv.BaseURL()+"/api/proactive/send", "application/json",
		strings.NewReader(`{"channel":"native","chatId":"wxid_friend","prompt":"早安问候"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/proactive/send failed: %v", err)
	}
	var proRes pipeline.ProactiveResult
	_ = json.NewDecoder(resp.Body).Decode(&proRes)
	resp.Body.Close()
	if len(out.sent) != 2 || len(proRes.Bubbles) != 2 {
		t.Fatalf("unexpected proactive result: %+v", proRes)
	}

	req := pipeline.ProactiveRequest{Channel: "native", ChatID: "wxid_friend", Mode: "draft", Prompt: "生成问候"}
	draft, err := eng.TriggerProactive(ctx, req)
	if err != nil || draft.Ticket == "" || len(out.sent) != 2 {
		t.Fatal(draft, err)
	}
	req.Mode, req.Ticket, req.Prompt = "confirm", draft.Ticket, "最终正文"
	if _, err = eng.TriggerProactive(ctx, req); err != nil || len(out.sent) != 3 || out.sent[2].Text != req.Prompt {
		t.Fatal(err, out.sent)
	}
	if _, err = eng.TriggerProactive(ctx, req); err == nil || len(out.sent) != 3 {
		t.Fatal("ticket reused")
	}

	// 8. Logout invalidates session cookie.
	resp, _ = client.Post(srv.BaseURL()+"/api/auth/logout", "application/json", nil)
	resp.Body.Close()
	resp, _ = client.Get(srv.BaseURL() + "/api/overview")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestTokenRotationRevokesCookie(t *testing.T) {
	s := NewServer(Options{AdminToken: "first"})
	r := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"token":"first"}`))
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	for _, cookie := range w.Result().Cookies() {
		r.AddCookie(cookie)
	}
	s.UpdateAdminToken("first")
	if !s.isAuthenticated(r) {
		t.Fatal("same token revoked session")
	}
	s.UpdateAdminToken("second")
	if s.isAuthenticated(r) || s.verifyToken("first") || !s.verifyToken("second") {
		t.Fatal("rotation failed")
	}
	s.UpdateAdminToken("")
	if s.verifyToken("second") || !s.TokenWasGenerated() {
		t.Fatal("removed token accepted")
	}
}
