package agy

import (
	"context"
	"errors"
	"os"
	"strings"
	"wechat-agent-daemon/internal/runtime"
)

// Draft never binds a chat session, MCP server or outbound delivery hooks.
func (a *Adapter) Draft(ctx context.Context, model, persona, prompt string) (string, error) {
	cfg := a.cfgFn()
	cwd, e := os.MkdirTemp("", "wxagd-draft-")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(cwd)
	client, e := startACPClient(ctx, a.cmdFactory, cfg.Runtime.Agy.BinaryPath, buildCLIArgs(cfg.Runtime.Agy, runtime.ProfileChatPublic), cwd, func(context.Context, PermissionParams) bool { return false }, a.logger)
	if e != nil {
		return "", e
	}
	defer client.Close()
	sid, e := client.SessionNew(ctx, cwd, nil, persona+"\nReturn only the WeChat message draft text; do not perform any actions.")
	if e != nil {
		return "", e
	}
	if isSafeSessionID(sid) {
		defer a.cleanSessionCache(cfg, runtime.ProfileChatPublic, sid)
	}
	defer client.SessionClose(ctx, sid)
	if model != "" {
		if e = client.SessionSetModel(ctx, sid, model); e != nil {
			return "", e
		}
	}

	var text strings.Builder
	_, _, e = client.SessionPrompt(ctx, sid, prompt, nil, nil, func(u SessionUpdate) {
		if u.Type == "agent_message_chunk" && text.Len() <= 16384 {
			text.WriteString(u.Text)
		}
	})
	if e != nil || text.Len() > 16384 {
		return "", errors.New("draft unavailable")
	}
	return strings.TrimSpace(text.String()), nil
}
