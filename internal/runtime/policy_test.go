package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/store"
)

func TestIsAdmin(t *testing.T) {
	admins := config.AdminsConfig{
		NativeIDs:   []string{"wxid_admin_1"},
		WeixinOCIDs: []string{"oc_admin_1"},
	}

	if !IsAdmin(admins, "native", "wxid_admin_1", false) {
		t.Fatal("native administrator DM must be admin")
	}
	if !IsAdmin(admins, "weixinoc", "oc_admin_1", false) {
		t.Fatal("weixinoc administrator DM must be admin")
	}
	if !IsAdmin(admins, "native", "wxid_admin_1", true) {
		t.Fatal("native administrator inside a group must be admin")
	}
	if IsAdmin(admins, "native", "wxid_friend", false) {
		t.Fatal("non-admin DM must not be admin")
	}
}

func TestWeixinOCPrivateOwner(t *testing.T) {
	for _, tc := range []struct {
		owners []string
		sender string
		group  bool
	}{
		{nil, "stranger", false},
		{[]string{"owner"}, "stranger", false},
		{[]string{"owner"}, "owner", true},
		{[]string{"owner", "other"}, "owner", false},
		{[]string{"group@chatroom"}, "group@chatroom", false},
	} {
		if IsAdmin(config.AdminsConfig{WeixinOCIDs: tc.owners}, "weixinoc", tc.sender, tc.group) {
			t.Fatalf("unexpected admin identity for %+v", tc)
		}
	}
}

func TestPolicyEngineIdentityDenylistSandboxAndRateLimit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	defer st.Close()

	sandboxDir := filepath.Join(t.TempDir(), "sandbox")
	if err := os.MkdirAll(sandboxDir, 0o750); err != nil {
		t.Fatalf("mkdir sandbox: %v", err)
	}
	allowedFile := filepath.Join(sandboxDir, "photo.jpg")
	if err := os.WriteFile(allowedFile, []byte("img"), 0o600); err != nil {
		t.Fatalf("write sandbox file: %v", err)
	}

	sec := config.SecurityConfig{
		ImageGenRateLimitPerHour: 2,
	}
	engine := NewPolicyEngine(sec, st)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	engine.SetClock(func() time.Time { return now })

	// 1. Public sessions deny shell/write/browser/subagent/wechat_list_chats/unknown.
	for _, tc := range []struct {
		name string
		kind string
	}{
		{"run_command", "execute"},
		{"write_file", "edit"},
		{"edit_file", "edit"},
		{"browser", ""},
		{"invoke_subagent", ""},
		{"mcp__wxagd__wechat_list_chats", ""},
		{"unknown_custom_tool", ""},
	} {
		dec := engine.Evaluate(ctx, PermissionRequest{
			Channel: "native", ChatID: "friend1", SenderID: "friend1",
			Admin: false, Engine: "agy",
			ToolName: tc.name, ToolKind: tc.kind, MediaSandboxDir: sandboxDir,
		})
		if dec.Allowed {
			t.Fatalf("public sessions must deny %s, got allowed (%s)", tc.name, dec.Reason)
		}
	}

	// 2. Public sessions allow search_web and approved MCP tools.
	for _, name := range []string{"search_web", "mcp__wxagd__wechat_send_text", "memory_search"} {
		dec := engine.Evaluate(ctx, PermissionRequest{
			Channel: "native", ChatID: "friend1", SenderID: "friend1",
			Admin: false, Engine: "agy",
			ToolName: name, MediaSandboxDir: sandboxDir,
		})
		if !dec.Allowed {
			t.Fatalf("public sessions should allow %s, denied: %s", name, dec.Reason)
		}
	}

	// 3. Public read_file is restricted strictly to MediaSandboxDir.
	dec := engine.Evaluate(ctx, PermissionRequest{
		Channel: "native", ChatID: "friend1", SenderID: "friend1",
		Admin: false, Engine: "agy",
		ToolName: "read_file", MediaSandboxDir: sandboxDir,
		Args: map[string]any{"Path": allowedFile},
	})
	if !dec.Allowed {
		t.Fatalf("expected read_file inside sandbox allowed, got %s", dec.Reason)
	}

	for _, badPath := range []string{
		filepath.Join(sandboxDir, "..", "escape.txt"),
		"/etc/passwd",
		"/opt/wechat-native/token.json",
		"/root/.gemini/wxagd-admin/antigravity-oauth-token-unified",
	} {
		dec := engine.Evaluate(ctx, PermissionRequest{
			Channel: "native", ChatID: "friend1", SenderID: "friend1",
			Admin: false, Engine: "agy",
			ToolName: "read_file", MediaSandboxDir: sandboxDir,
			Args: map[string]any{"Path": badPath},
		})
		if dec.Allowed {
			t.Fatalf("expected read_file(%q) denied, got allowed", badPath)
		}
	}

	// 4. Public image-generator hourly rate limit.
	for i := 0; i < 2; i++ {
		dec := engine.Evaluate(ctx, PermissionRequest{
			Channel: "native", ChatID: "friend1", SenderID: "friend1",
			Admin: false, Engine: "agy", ToolName: "image-generator",
		})
		if !dec.Allowed {
			t.Fatalf("expected image-generator #%d allowed, got %s", i+1, dec.Reason)
		}
	}
	decLimited := engine.Evaluate(ctx, PermissionRequest{
		Channel: "native", ChatID: "friend1", SenderID: "friend1",
		Admin: false, Engine: "agy", ToolName: "image-generator",
	})
	if decLimited.Allowed || decLimited.Reason != "image_gen_rate_limited" {
		t.Fatalf("expected image_gen_rate_limited on 3rd call, got %+v", decLimited)
	}

	// 5. Hard denylist blocks financial and destructive ops even for administrators.
	for _, forbidden := range []string{
		"wechat_open_red_packet",
		"transfer_accept",
		"logout",
		"forget_credentials",
		"daemon_shutdown",
	} {
		for _, admin := range []bool{false, true} {
			dec := engine.Evaluate(ctx, PermissionRequest{
				Channel: "native", ChatID: "adm", SenderID: "adm",
				Admin: admin, Engine: "agy", ToolName: forbidden,
			})
			if dec.Allowed {
				t.Fatalf("admin=%v must deny hard-denylisted tool %s", admin, forbidden)
			}
		}
	}

	// 6. Administrators may use full Antigravity tools directly.
	for _, name := range []string{"run_command", "write_file", "browser", "wechat_list_chats"} {
		dec := engine.Evaluate(ctx, PermissionRequest{
			Channel: "native", ChatID: "adm", SenderID: "adm",
			Admin: true, Engine: "agy", ToolName: name, ToolKind: "execute",
		})
		if !dec.Allowed {
			t.Fatalf("administrator should allow %s, denied: %s", name, dec.Reason)
		}
	}

	// 7. Audit logs written for both allowed and denied decisions.
	deniedLogs, err := st.ListAuditLogs(ctx, 100, "denied")
	if err != nil || len(deniedLogs) == 0 {
		t.Fatalf("expected denied audit logs, got len=%d err=%v", len(deniedLogs), err)
	}
	allowedLogs, err := st.ListAuditLogs(ctx, 100, "allowed")
	if err != nil || len(allowedLogs) == 0 {
		t.Fatalf("expected allowed audit logs, got len=%d err=%v", len(allowedLogs), err)
	}
}

func TestPromptHelpersOmitEmptySections(t *testing.T) {
	sys := BuildSystemPrompt("你是测试助手", false)
	if !strings.Contains(sys, "scoped memory_*") || !strings.Contains(sys, "[SKIP]") {
		t.Fatalf("unexpected system prompt: %s", sys)
	}

	if got := FormatColdStartHistory(nil); got != "" {
		t.Fatalf("expected empty cold start history, got %q", got)
	}
	hist := FormatColdStartHistory([]store.ChatLog{
		{SenderID: "u1", SenderName: "Alice", Content: "hi"},
		{SenderID: "u2", Content: "yo"},
	})
	if hist != "Alice: hi\nu2: yo" {
		t.Fatalf("unexpected formatted history: %q", hist)
	}

	turn := BuildTurnPrompt(PromptInput{Text: "hello"})
	if turn != "hello" {
		t.Fatalf("expected no empty context blocks, got %q", turn)
	}
	fullTurn := BuildTurnPrompt(PromptInput{
		MemoryContext: "- [global/fact] likes tea",
		Text:          "reply",
	})
	if !strings.Contains(fullTurn, "reply") || !strings.Contains(fullTurn, "[Memory]") {
		t.Fatalf("expected both context headers, got %q", fullTurn)
	}
}

func TestAuditNeverIncludesNestedSecrets(t *testing.T) {
	summary := sanitizeArgsSummary(map[string]any{"body": "private-text", "nested": []any{map[string]any{"token": "private-token"}}})
	if strings.Contains(summary, "private") {
		t.Fatal(summary)
	}
}

func TestPatPermission(t *testing.T) {
	p := NewPolicyEngine(config.Default().Security, nil)
	req := PermissionRequest{Channel: "native", Engine: "agy", ToolKind: "execute", ToolName: "call_mcp_tool"}
	for _, tc := range []struct {
		server, tool string
		allow        bool
	}{
		{"wxagd", "wechat_pat", true}, {`"wxagd"`, `"wechat_pat"`, true}, {"other", "wechat_pat", false}, {"wxagd", "wechat_send_text", false}, {"", "", false},
	} {
		req.Args = map[string]any{"ServerName": tc.server, "ToolName": tc.tool, "Arguments": "{}"}
		if d := p.Evaluate(t.Context(), req); d.Allowed != tc.allow {
			t.Fatal(tc, d)
		}
	}
	req.ToolName = "mcp__wxagd__wechat_pat"
	if !p.Evaluate(t.Context(), req).Allowed {
		t.Fatal("direct pat denied")
	}
	req.ToolName = "run_command"
	req.Args = map[string]any{"ServerName": "wxagd", "ToolName": "wechat_pat"}
	if p.Evaluate(t.Context(), req).Allowed {
		t.Fatal("command allowed")
	}
}
