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
	if err := a.preflight(ctx, "draft", spec.ModelID, spec.TraceID); err != nil {
		return "", err
	}
	call := a.begin("draft", spec.ModelID)
	call.bind(spec, true)
	if spec.TraceID != "" {
		call.trace = spec.TraceID
	}
	defer func() { a.finish(call, callErr) }()
	if !spec.DraftOnly || spec.Admin {
		return "", errors.New("invalid draft binding")
	}
	model := spec.ModelID
	var servers []runtime.MCPServerSpec
	if spec.BindMCP != nil {
		call.stage = "mcp_bind"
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
	call.stage = "process_start"
	client, e := startACPClient(ctx, a.cmdFactory, cfg.Runtime.Agy.BinaryPath, buildCLIArgs(cfg.Runtime.Agy), cwd, func(_ context.Context, p PermissionParams) bool {
		name := strings.TrimPrefix(p.ToolCall.Name, "mcp__wxagd__")
		reason := "draft_not_allowed"
		switch {
		case len(servers) == 0:
			reason = "mcp_unbound"
		case spec.Valid == nil || !spec.Valid():
			reason = "binding_expired"
		case name == "":
			reason = "tool_name_missing"
		case runtime.DraftTool(name):
			return true
		}
		return a.denied("draft", model, call.trace, p, reason)
	}, a.logger)
	if e != nil {
		return "", e
	}
	defer client.Close()
	call.stage = "session_new"
	sid, e := client.SessionNew(ctx, cwd, servers, spec.SystemPrompt)
	if e != nil {
		return "", e
	}
	call.turn.Session = sid
	if isSafeSessionID(sid) {
		defer a.cleanSessionCache(cfg, sid)
		defer a.startUsage(cfg, call).collect(call)
	}
	defer client.SessionClose(ctx, sid)
	call.stage = "set_model"
	if model != "" {
		if e = client.SessionSetModel(ctx, sid, model); e != nil {
			return "", e
		}
	}

	var text strings.Builder
	if a.QuotaBlocked(spec.ModelID) {
		return "", errQuotaPaused
	}
	call.stage = "prompt"
	call.stop, call.usage, e = client.SessionPrompt(ctx, sid, prompt, nil, nil, func(u SessionUpdate) {
		a.observeTool(call, u)
		if u.Type == "agent_message_chunk" && text.Len() <= 16384 {
			text.WriteString(u.Text)
		}
	})
	if e != nil {
		return "", e
	}
	if err := call.checkStop(); err != nil {
		return "", err
	}
	call.stage = "validate"
	if text.Len() > 16384 {
		return "", errLarge
	}
	result = strings.TrimSpace(text.String())
	if result == "" {
		return "", errEmpty
	}
	if strings.EqualFold(result, "[SKIP]") || strings.EqualFold(result, "SKIP") {
		return "", errSkip
	}
	return result, nil
}
