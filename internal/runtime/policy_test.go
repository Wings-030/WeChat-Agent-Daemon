package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/store"
)

func TestDetermineProfile(t *testing.T) {
	admins := config.AdminsConfig{
		NativeIDs:   []string{"wxid_admin_1"},
		WeixinOCIDs: []string{"oc_admin_1"},
	}

	if got := DetermineProfile(admins, "native", "wxid_admin_1", false); got != ProfileAdminPrivate {
		t.Fatalf("expected admin_private for native admin DM, got %s", got)
	}
	if got := DetermineProfile(admins, "weixinoc", "oc_admin_1", false); got != ProfileAdminPrivate {
		t.Fatalf("expected admin_private for weixinoc admin DM, got %s", got)
	}
	if got := DetermineProfile(admins, "native", "wxid_admin_1", true); got != ProfileChatPublic {
		t.Fatalf("expected chat_public for admin inside group chat, got %s", got)
	}
	if got := DetermineProfile(admins, "native", "wxid_friend", false); got != ProfileChatPublic {
		t.Fatalf("expected chat_public for non-admin DM, got %s", got)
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
		if DetermineProfile(config.AdminsConfig{WeixinOCIDs: tc.owners}, "weixinoc", tc.sender, tc.group) != ProfileChatPublic {
			t.Fatalf("unexpected admin profile for %+v", tc)
		}
	}
}

func TestPolicyEngineTwoProfilesDenylistSandboxAndRateLimit(t *testing.T) {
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

	// 1. chat_public denies shell/write/browser/subagent/wechat_list_chats/unknown.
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
			Profile: ProfileChatPublic, Engine: "agy",
			ToolName: tc.name, ToolKind: tc.kind, MediaSandboxDir: sandboxDir,
		})
		if dec.Allowed {
			t.Fatalf("chat_public must deny %s, got allowed (%s)", tc.name, dec.Reason)
		}
	}

	// 2. chat_public allows search_web and approved MCP tools.
	for _, name := range []string{"search_web", "mcp__wxagd__wechat_send_text", "memory_search"} {
		dec := engine.Evaluate(ctx, PermissionRequest{
			Channel: "native", ChatID: "friend1", SenderID: "friend1",
			Profile: ProfileChatPublic, Engine: "agy",
			ToolName: name, MediaSandboxDir: sandboxDir,
		})
		if !dec.Allowed {
			t.Fatalf("chat_public should allow %s, denied: %s", name, dec.Reason)
		}
	}

	// 3. chat_public read_file restricted strictly to MediaSandboxDir.
	dec := engine.Evaluate(ctx, PermissionRequest{
		Channel: "native", ChatID: "friend1", SenderID: "friend1",
		Profile: ProfileChatPublic, Engine: "agy",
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
			Profile: ProfileChatPublic, Engine: "agy",
			ToolName: "read_file", MediaSandboxDir: sandboxDir,
			Args: map[string]any{"Path": badPath},
		})
		if dec.Allowed {
			t.Fatalf("expected read_file(%q) denied, got allowed", badPath)
		}
	}

	// 4. chat_public image-generator hourly rate limit.
	for i := 0; i < 2; i++ {
		dec := engine.Evaluate(ctx, PermissionRequest{
			Channel: "native", ChatID: "friend1", SenderID: "friend1",
			Profile: ProfileChatPublic, Engine: "agy", ToolName: "image-generator",
		})
		if !dec.Allowed {
			t.Fatalf("expected image-generator #%d allowed, got %s", i+1, dec.Reason)
		}
	}
	decLimited := engine.Evaluate(ctx, PermissionRequest{
		Channel: "native", ChatID: "friend1", SenderID: "friend1",
		Profile: ProfileChatPublic, Engine: "agy", ToolName: "image-generator",
	})
	if decLimited.Allowed || decLimited.Reason != "image_gen_rate_limited" {
		t.Fatalf("expected image_gen_rate_limited on 3rd call, got %+v", decLimited)
	}

	// 5. Hard denylist blocks financial & destructive ops even in admin_private.
	for _, forbidden := range []string{
		"wechat_open_red_packet",
		"transfer_accept",
		"logout",
		"forget_credentials",
		"daemon_shutdown",
	} {
		for _, prof := range []Profile{ProfileChatPublic, ProfileAdminPrivate} {
			dec := engine.Evaluate(ctx, PermissionRequest{
				Channel: "native", ChatID: "adm", SenderID: "adm",
				Profile: prof, Engine: "agy", ToolName: forbidden,
			})
			if dec.Allowed {
				t.Fatalf("profile %s must deny hard-denylisted tool %s", prof, forbidden)
			}
		}
	}

	// 6. admin_private allows full Antigravity tools directly.
	for _, name := range []string{"run_command", "write_file", "browser", "wechat_list_chats"} {
		dec := engine.Evaluate(ctx, PermissionRequest{
			Channel: "native", ChatID: "adm", SenderID: "adm",
			Profile: ProfileAdminPrivate, Engine: "agy", ToolName: name, ToolKind: "execute",
		})
		if !dec.Allowed {
			t.Fatalf("admin_private should allow %s, denied: %s", name, dec.Reason)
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
	sys := BuildSystemPrompt("你是测试助手", memory.Profile{}, ProfileChatPublic)
	if strings.Contains(sys, "[管理员长期画像]") {
		t.Fatalf("expected empty profile block omitted, got: %s", sys)
	}
	if !strings.Contains(sys, "memory_search") || !strings.Contains(sys, "[SKIP]") {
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
		IncrementalContext: "Bob: check",
		MemoryContext:      "- [global/fact] likes tea",
		Text:               "reply",
	})
	if !strings.Contains(fullTurn, "[近期未回复群聊上下文]") || !strings.Contains(fullTurn, "[相关长期记忆]") {
		t.Fatalf("expected both context headers, got %q", fullTurn)
	}
}

func TestAuditNeverIncludesNestedSecrets(t *testing.T) {
	summary := sanitizeArgsSummary(map[string]any{"body": "private-text", "nested": []any{map[string]any{"token": "private-token"}}})
	if strings.Contains(summary, "private") {
		t.Fatal(summary)
	}
}
