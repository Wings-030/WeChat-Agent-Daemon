package agy

import (
	"context"
	"errors"
	"os"
	"strings"
	"wechat-agent-daemon/internal/runtime"
)

// Draft uses an isolated session with a short-lived read-only binding.
func (a *Adapter) Draft(ctx context.Context, spec runtime.SessionSpec, prompt string) (result string, callErr error) {
	if err := a.checkQuota(ctx, spec.ModelID); err != nil {
		return "", err
	}
	call := a.begin("draft", spec.ModelID)
	defer func() { a.finish(call, callErr) }()
	if !spec.DraftOnly || spec.Admin {
		return "", errors.New("invalid draft binding")
	}
	model := spec.ModelID
	var servers []runtime.MCPServerSpec
	if spec.BindMCP != nil {
		_, server, release, err := spec.BindMCP("")
		if err != nil {
			return "", err
		}
		defer release()
		servers = append(servers, server)
	}
	cfg := a.cfgFn()
	cwd, e := os.MkdirTemp("", "wxagd-draft-")
	if e != nil {
		return "", e
	}
	defer os.RemoveAll(cwd)
	client, e := startACPClient(ctx, a.cmdFactory, cfg.Runtime.Agy.BinaryPath, buildCLIArgs(cfg.Runtime.Agy), cwd, func(_ context.Context, p PermissionParams) bool {
		name := strings.TrimPrefix(p.ToolCall.Name, "mcp__wxagd__")
		return len(servers) > 0 && spec.Valid != nil && spec.Valid() && runtime.DraftTool(name)
	}, a.logger)
	if e != nil {
		return "", e
	}
	defer client.Close()
	sid, e := client.SessionNew(ctx, cwd, servers, spec.SystemPrompt)
	if e != nil {
		return "", e
	}
	if isSafeSessionID(sid) {
		defer a.cleanSessionCache(cfg, sid)
	}
	defer client.SessionClose(ctx, sid)
	if model != "" {
		if e = client.SessionSetModel(ctx, sid, model); e != nil {
			return "", e
		}
	}

	var text strings.Builder
	if a.QuotaBlocked(spec.ModelID) {
		return "", errQuotaPaused
	}
	_, call.usage, e = client.SessionPrompt(ctx, sid, prompt, nil, nil, func(u SessionUpdate) {
		if u.Type == "agent_message_chunk" && text.Len() <= 16384 {
			text.WriteString(u.Text)
		}
	})
	if errors.Is(e, runtime.ErrQuotaExceeded) {
		return "", e
	}
	if e != nil || text.Len() > 16384 {
		return "", errors.New("draft unavailable")
	}
	return strings.TrimSpace(text.String()), nil
}
