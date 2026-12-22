package agy

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

var (
	errStopped = errors.New("incomplete agent turn")
	errEmpty   = errors.New("empty draft")
	errSkip    = errors.New("draft skipped")
	errLarge   = errors.New("response too large")
	errInvalid = errors.New("invalid response")
)

func (a *Adapter) report(m *measurement, err error) {
	if err == nil {
		return
	}
	i := store.Incident{Feature: m.purpose, Model: m.model, Stage: m.stage, Stop: m.stop, Source: "agy", Category: "runtime", Reason: store.ErrorClass(err), Trace: m.trace, DurationMS: time.Since(m.start).Milliseconds()}
	if m.stage == "prepare" || m.stage == "mcp_bind" || m.stage == "validate" {
		i.Source = "wxagd"
	}
	if m.purpose == "draft" {
		i.Outcome = "not_sent"
	}
	var rpc *rpcWireError
	switch {
	case errors.Is(err, errQuotaPaused):
		i.Category = "quota"
		i.Reason = "quota_paused"
		i.Source = "wxagd"
	case errors.Is(err, errRateLimit):
		i.Category = "quota"
		i.Reason = "rate_limit"
	case errors.Is(err, runtime.ErrQuotaExceeded):
		i.Category = "quota"
		i.Reason = "quota_exceeded"
	case errors.Is(err, runtime.ErrAuthRequired):
		i.Category = "auth"
		i.Reason = "auth_required"
	case errors.Is(err, runtime.ErrTurnTimeout), errors.Is(err, context.DeadlineExceeded):
		i.Category = "timeout"
		i.Reason = "timeout"
	case errors.Is(err, runtime.ErrProcessExited):
		i.Reason = "process_exited"
	case errors.Is(err, runtime.ErrSessionClosed):
		i.Reason = "session_closed"
	case errors.Is(err, runtime.ErrPermissionDenied):
		i.Category = "permission"
		i.Reason = "permission_denied"
	case errors.Is(err, errStopped):
		i.Category = "response"
		i.Reason = "incomplete_turn"
	case errors.Is(err, errEmpty):
		i.Category = "response"
		i.Reason = "empty_response"
	case errors.Is(err, errSkip):
		i.Category = "response"
		i.Reason = "model_skipped"
	case errors.Is(err, errLarge):
		i.Category = "response"
		i.Reason = "response_too_large"
	case errors.Is(err, errInvalid):
		i.Category = "response"
		i.Reason = "invalid_response"
	case errors.As(err, &rpc):
		i.Reason = "rpc_error"
		i.Code = rpc.Code
	}
	a.store.RecordIncident(i)
}

func (a *Adapter) preflight(ctx context.Context, purpose, model, trace string) error {
	m := measurement{purpose: purpose, model: model, trace: trace, start: time.Now(), stage: "quota_check"}
	err := a.checkQuota(ctx, model)
	a.report(&m, err)
	return err
}

func (a *Adapter) denied(feature, model, trace string, p PermissionParams, reason string) bool {
	name := p.ToolCall.Name
	// Titles can include user content. Recognize only known identifiers, never
	// use the display title for authorization.
	if name == "" {
		title := strings.TrimPrefix(p.ToolCall.Title, "mcp__wxagd__")
		if runtime.DraftTool(title) || title == "run_command" || title == "read_file" || title == "search_web" {
			name = title
			reason += "_title_only"
		}
	}
	i := store.Incident{Feature: feature, Model: model, Trace: trace, Source: "wxagd", Category: "permission", Stage: "request_permission", Reason: reason, Tool: name, Kind: p.ToolCall.Kind}
	if feature == "draft" {
		i.Outcome = "not_sent"
	}
	a.store.RecordIncident(i)
	return false
}
func (a *Adapter) denyAll(m *measurement) func(context.Context, PermissionParams) bool {
	return func(_ context.Context, p PermissionParams) bool {
		return a.denied(m.purpose, m.model, m.trace, p, "tools_disabled")
	}
}

func (m *measurement) checkStop() error {
	if m.stop != "" && m.stop != "end_turn" {
		return errStopped
	}
	return nil
}
func (a *Adapter) cliFailure(feature string, ctx context.Context, err error) {
	reason := "invalid_response"
	if err != nil {
		reason = store.ErrorClass(err)
	}
	if ctx.Err() != nil {
		reason = store.ErrorClass(ctx.Err())
	}
	a.store.RecordIncident(store.Incident{Feature: feature, Stage: "refresh", Source: "agy", Category: "runtime", Reason: reason})
}
func newTrace() string { return rand.Text()[:12] }

// Track failed ACP tools even when the model recovers and emits a final reply.
func (a *Adapter) observeTool(m *measurement, u SessionUpdate) {
	if u.Tool == nil {
		return
	}
	if m.tools == nil {
		m.tools = make(map[string]string)
	}
	id := u.Tool.ID
	if id != "" && (u.ToolName != "" || m.tools[id] == "") {
		m.tools[id] = u.ToolName
	}
	if u.Tool.Status != "failed" {
		return
	}
	name := u.ToolName
	if name == "" {
		name = m.tools[id]
	}
	a.store.RecordIncident(store.Incident{Feature: m.purpose, Model: m.model, Trace: m.trace, Source: "agy", Stage: "tool_call", Category: "tool", Reason: "tool_failed", Tool: name, Kind: u.Tool.Kind})
}
