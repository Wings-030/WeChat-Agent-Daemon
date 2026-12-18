package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/pipeline"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

type stubProactiveRuntime struct{}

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
daemon:
  data_dir: ` + filepath.ToSlash(dir) + `
peripherals:
  stt:
    enabled: false
    api_key: super-secret-stt-key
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

	// 4. GET /api/config must NEVER leak raw secrets.
	resp, err = client.Get(srv.BaseURL() + "/api/config")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/config failed: %v", err)
	}
	cfgBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(cfgBody), "super-secret-stt-key") || strings.Contains(string(cfgBody), "admin-secret-token-123") {
		t.Fatalf("GET /api/config leaked secrets: %s", string(cfgBody))
	}

	// 5. PUT /api/config preserves blank secrets and hot-reloads persona.
	var cfgResp struct {
		Config map[string]any `json:"config"`
	}
	_ = json.Unmarshal(cfgBody, &cfgResp)
	cfgResp.Config["persona"] = map[string]any{"system_prompt": "更新后的单一 Gemini 人格"}
	putBytes, _ := json.Marshal(map[string]any{"config": cfgResp.Config})
	putReq, _ := http.NewRequest(http.MethodPut, srv.BaseURL()+"/api/config", bytes.NewReader(putBytes))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := client.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(putResp.Body)
		t.Fatalf("PUT /api/config failed: status=%d body=%s err=%v", putResp.StatusCode, string(b), err)
	}
	putResp.Body.Close()

	if cfgMgr.Get().Persona.SystemPrompt != "更新后的单一 Gemini 人格" {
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

	// 8. Logout invalidates session cookie.
	resp, _ = client.Post(srv.BaseURL()+"/api/auth/logout", "application/json", nil)
	resp.Body.Close()
	resp, _ = client.Get(srv.BaseURL() + "/api/overview")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}
