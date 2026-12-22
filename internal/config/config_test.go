package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wechat-agent-daemon/internal/prompt"
)

func TestGroupReplyModes(t *testing.T) {
	for _, key := range []string{"group_reply: ", "group_replies:\n    g@chatroom: "} {
		for _, mode := range []string{"quote", "mention", "plain", "invalid"} {
			_, err := Parse([]byte("access:\n  " + key + mode + "\n"))
			if (err != nil) != (mode == "invalid") {
				t.Fatalf("%s%s: %v", key, mode, err)
			}
		}
	}
}

func TestParseMinimalAppliesDefaultsAndExampleCheck(t *testing.T) {
	cfg, err := Parse(nil)
	if err != nil {
		t.Fatalf("Parse(nil) failed: %v", err)
	}
	if cfg.Daemon.DBPath != filepath.Join("./data", "wxagd.db") {
		t.Fatalf("unexpected default db_path: %s", cfg.Daemon.DBPath)
	}
	if cfg.Daemon.MemoryDBPath != filepath.Join("./data", "memory.db") {
		t.Fatalf("unexpected default memory_db_path: %s", cfg.Daemon.MemoryDBPath)
	}
	if cfg.Runtime.Agy.BinaryPath != "/root/.local/bin/agy" {
		t.Fatalf("unexpected default agy binary path: %s", cfg.Runtime.Agy.BinaryPath)
	}
	if cfg.Runtime.Agy.AppDataDir != "antigravity-cli" {
		t.Fatalf("expected default app_data_dir=antigravity-cli, got %s", cfg.Runtime.Agy.AppDataDir)
	}

	examplePath := filepath.Join("..", "..", "configs", "config.example.yaml")
	if _, err := Load(examplePath); err != nil {
		t.Fatalf("Load(%s) failed: %v", examplePath, err)
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	raw := []byte(`
daemon:
  data_dir: ./tmpdata
  unknown_typo_field: 123
`)
	if _, err := Parse(raw); err == nil {
		t.Fatalf("expected unknown field error, got nil")
	}
}

func TestLegacySTTConfigIsIgnored(t *testing.T) {
	cfg, err := Parse([]byte(`
peripherals:
  stt:
    enabled: true
    base_url: https://voice.example/v1
    api_key: old-secret
`))
	if err != nil {
		t.Fatalf("Parse legacy config failed: %v", err)
	}
	if cfg.Peripherals.STT != nil {
		t.Fatalf("legacy STT config must be discarded")
	}
}

func TestValidateIsolationAndSecurityInvariants(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "requires gemini_dir",
			yaml: `
runtime:
  agy:
    gemini_dir: ""
`,
			want: "gemini_dir",
		},
		{
			name: "rejects non-loopback http for native channel",
			yaml: `
channels:
  native:
    enabled: true
    base_url: http://192.168.1.50:6174
    token: test-token
    account_id: acc-1
`,
			want: "loopback",
		},
		{
			name: "rejects implicit local token on other endpoints",
			yaml: `
channels:
  native:
    enabled: true
    base_url: http://127.0.0.1:6175
    account_id: acc-1
`,
			want: "channels.native.token",
		},
		{
			name: "rejects invalid pipeline bounds",
			yaml: `
pipeline:
  max_bubbles: 0
  delay_log_base: 1.0
  delay_jitter_ratio: 0.9
`,
			want: "max_bubbles",
		},
		{
			name: "rejects enabled peripheral without api_key",
			yaml: `
peripherals:
  embedding:
    enabled: true
    base_url: https://dashscope.aliyuncs.com/compatible-mode/v1
    model: text-embedding-v3
`,
			want: "peripherals.embedding.api_key",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestSecretsAndEffectiveCredentialDenylist(t *testing.T) {
	cfg, err := Parse([]byte(`
channels:
  native:
    token: native-secret-token
  weixinoc:
    bot_token: weixinoc-secret-token
peripherals:
  tts:
    api_key: tts-secret-key
security:
  credential_denylist_patterns:
    - /etc/custom/*secret*
`))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	secrets := cfg.Secrets()
	if len(secrets) != 3 {
		t.Fatalf("expected 3 secrets, got %d (%v)", len(secrets), secrets)
	}

	denylist := cfg.Security.EffectiveCredentialDenylist()
	joined := strings.Join(denylist, "\n")
	for _, must := range []string{
		"/opt/wechat-native/*token*",
		"/root/.gemini/*oauth*",
		"/etc/custom/*secret*",
	} {
		if !strings.Contains(joined, must) {
			t.Fatalf("expected denylist to contain %q, got %v", must, denylist)
		}
	}
}

func TestManagerReloadAndRollback(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	initial := `
daemon:
  data_dir: ` + filepath.ToSlash(dir) + `
  log_level: info
pipeline:
  debounce_window: 2s
`
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}

	mgr, err := NewManager(cfgPath)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	var callbackCalls int
	mgr.OnChange(func(oldCfg, newCfg *Config) {
		callbackCalls++
		if oldCfg.Pipeline.DebounceWindow.Std() != 2*time.Second {
			t.Errorf("unexpected old debounce: %v", oldCfg.Pipeline.DebounceWindow.Std())
		}
		if newCfg.Pipeline.DebounceWindow.Std() != 5*time.Second {
			t.Errorf("unexpected new debounce: %v", newCfg.Pipeline.DebounceWindow.Std())
		}
	})

	updated := `
daemon:
  data_dir: ` + filepath.ToSlash(dir) + `
  log_level: debug
pipeline:
  debounce_window: 5s
`
	if err := os.WriteFile(cfgPath, []byte(updated), 0o600); err != nil {
		t.Fatalf("write updated config: %v", err)
	}
	reloaded, err := mgr.Reload()
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if reloaded.Daemon.LogLevel != "debug" || callbackCalls != 1 {
		t.Fatalf("unexpected reload state: level=%s calls=%d", reloaded.Daemon.LogLevel, callbackCalls)
	}

	invalid := `
daemon:
  data_dir: ` + filepath.ToSlash(dir) + `
  log_level: invalid_level
`
	if err := os.WriteFile(cfgPath, []byte(invalid), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	if _, err := mgr.Reload(); err == nil {
		t.Fatalf("expected invalid reload to fail")
	}
	if mgr.Get().Daemon.LogLevel != "debug" {
		t.Fatalf("expected previous config preserved on failed reload, got %s", mgr.Get().Daemon.LogLevel)
	}
}

func TestRelativeCLIPathsResolvedBeforeChdir(t *testing.T) {
	cfg := Default()
	cfg.Runtime.Agy.ImageOutputAllowlist = []string{"data/brain"}
	cfg.ApplyDefaults()
	for _, dir := range []string{cfg.Runtime.Agy.CWD, cfg.Runtime.Agy.GeminiDir, cfg.Runtime.Agy.ImageOutputAllowlist[0]} {
		if !filepath.IsAbs(dir) {
			t.Fatalf("relative path: %s", dir)
		}
	}
}

func TestGroupContextSettings(t *testing.T) {
	cfg, err := Parse([]byte("pipeline: {debounce_window: 2s}"))
	if err != nil || cfg.Pipeline.GroupContextMinutes != 30 || cfg.Pipeline.GroupContextLimit != 30 || cfg.Pipeline.GroupContextMaxChars != 4000 {
		t.Fatal(cfg, err)
	}
	for _, bad := range []string{"group_context_minutes: 0", "group_context_limit: 201", "group_context_max_chars: -1"} {
		if _, err := Parse([]byte("pipeline: {" + bad + "}")); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestLegacyReplyScopeRestart(t *testing.T) {
	for _, mode := range []string{"disabled", "mention_or_prefix", "probability"} {
		for _, enabled := range []string{"true", "false"} {
			path := filepath.Join(t.TempDir(), "config.yaml")
			raw := "access:\n  group_mode: " + mode + "\n  probability_reply:\n    enabled: " + enabled + "\n"
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			m, err := NewManager(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg := *m.Get()
			if cfg.Access.AllowsGroup("demo@chatroom") != (mode != "disabled") || cfg.Access.Interjects() != (mode != "disabled" && (mode == "probability" || enabled == "true")) {
				t.Fatal(mode, enabled)
			}
			cfg.Access.GroupScope = "selected"
			cfg.Access.GroupMode = "mention_or_prefix"
			cfg.Access.ProbabilityReply.Enabled = false
			if _, err = m.SaveAndReload(&cfg); err != nil {
				t.Fatal(err)
			}
			saved, err := Load(path)
			if err != nil || saved.Access.AllowsGroup("demo@chatroom") || saved.Access.Interjects() {
				t.Fatal(mode, enabled, err)
			}
		}
	}
}

func TestPersonaDefaultsAndOverrides(t *testing.T) {
	for raw, want := range map[string]string{"": prompt.Text("persona"), "persona: {system_prompt: ''}": "", "persona: {system_prompt: '自定义'}": "自定义"} {
		cfg, err := Parse([]byte(raw))
		if err != nil || cfg.Persona.SystemPrompt != want {
			t.Fatalf("input %q: expected %q, err=%v", raw, want, err)
		}
	}
}

func TestUsageConfig(t *testing.T) {
	cfg, err := Parse(nil)
	if err != nil || !cfg.Usage.Enabled || !cfg.Usage.StepDetails || cfg.Usage.DetailDays != 90 || cfg.Usage.StepDays != 30 {
		t.Fatal(cfg.Usage, err)
	}
	if _, err = Parse([]byte("usage: {detail_retention_days: 2, step_retention_days: 3}")); err == nil {
		t.Fatal("invalid retention accepted")
	}
	cfg, err = Parse([]byte("usage: {enabled: false, step_details: false}"))
	if err != nil || cfg.Usage.Enabled || cfg.Usage.StepDetails {
		t.Fatal("flags", err)
	}
}
