package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeLocalCredential(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENT_WECHAT_DATA_DIR", "")
	t.Setenv("XDG_DATA_HOME", dir)
	file := filepath.Join(dir, "agent-wechat", "api-token")
	if err := os.Mkdir(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("local-only\n"), 0600); err != nil {
		t.Fatal(err)
	}
	n := Default().Channels.Native
	if n.NativeToken() != "local-only" || n.Token != "" {
		t.Fatal("local discovery failed")
	}
	for _, endpoint := range []string{"https://example.org", "http://127.0.0.1:6175", "http://127.0.0.1:6174/other", "http://127.0.0.1:6174@example.org"} {
		n.BaseURL = endpoint
		if n.NativeToken() != "" {
			t.Fatal("credential disclosed", endpoint)
		}
	}
	n.Token = "custom"
	if n.NativeToken() != "custom" {
		t.Fatal("explicit credential ignored")
	}
}
