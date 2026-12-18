package config

import (
	"os"
	"path/filepath"
	"strings"
)

// Only the upstream daemon's default loopback endpoint may use its local token.
func (c NativeChannelConfig) UsesLocalToken() bool {
	return strings.TrimSpace(c.Token) == "" && strings.TrimRight(c.BaseURL, "/") == "http://127.0.0.1:6174"
}

// NativeToken follows the Linux wx CLI data directory. Never persist it in YAML.
func (c NativeChannelConfig) NativeToken() string {
	if !c.UsesLocalToken() {
		return strings.TrimSpace(c.Token)
	}
	dir := os.Getenv("AGENT_WECHAT_DATA_DIR")
	if dir == "" {
		home := os.Getenv("XDG_DATA_HOME")
		if !filepath.IsAbs(home) {
			user, err := os.UserHomeDir()
			if err != nil {
				return ""
			}
			home = filepath.Join(user, ".local", "share")
		}
		dir = filepath.Join(home, "agent-wechat")
	}
	if !filepath.IsAbs(dir) {
		return ""
	}
	path := filepath.Join(dir, "api-token")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
