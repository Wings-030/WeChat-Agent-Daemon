package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/store"
)

// AuditRecorder persists tool-call and permission decisions.
type AuditRecorder interface {
	RecordAudit(ctx context.Context, entry store.AuditLog) (int64, error)
}

// PermissionRequest describes a tool invocation awaiting host policy evaluation.
type PermissionRequest struct {
	TurnPermissions
	ChatID          string
	Engine          string
	ToolName        string
	ToolKind        string
	CanUseMCPTool   func(string) bool
	Args            map[string]any
	MediaSandboxDir string
}

// PermissionDecision represents the outcome of host policy evaluation.
type PermissionDecision struct {
	Allowed bool
	Reason  string
}

// SlidingWindowLimiter enforces per-key count limits over a rolling time window.
type SlidingWindowLimiter struct {
	mu     sync.Mutex
	events map[string][]time.Time
}

// NewSlidingWindowLimiter creates a thread-safe sliding window rate limiter.
func NewSlidingWindowLimiter() *SlidingWindowLimiter {
	return &SlidingWindowLimiter{
		events: make(map[string][]time.Time),
	}
}

// Allow records a hit if key is currently below limit within window ending at now.
func (l *SlidingWindowLimiter) Allow(key string, limit int, window time.Duration, now time.Time) bool {
	if limit <= 0 || window <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := now.Add(-window)
	hist := l.events[key]
	kept := hist[:0]
	for _, ts := range hist {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		l.events[key] = kept
		return false
	}
	kept = append(kept, now)
	l.events[key] = kept
	return true
}

var (
	forbiddenFinancialFragments = []string{
		"red_packet",
		"red-packet",
		"redpacket",
		"hongbao",
		"transfer_accept",
		"transfer_refuse",
		"accept_transfer",
		"refuse_transfer",
		"wechat_transfer",
	}

	forbiddenOpsExact = map[string]struct{}{
		"logout":             {},
		"auth_logout":        {},
		"logout_local":       {},
		"forget_credentials": {},
		"forget-credentials": {},
		"delete_account":     {},
		"delete_token":       {},
		"daemon_shutdown":    {},
		"shutdown_daemon":    {},
		"wipe_data":          {},
	}
)

// PolicyEngine enforces two-profile access boundaries, global hard denylists,
// media sandbox confinement, rate limiting, and decision auditing.
type PolicyEngine struct {
	mu               sync.RWMutex
	sec              config.SecurityConfig
	denylistPatterns []string
	audit            AuditRecorder
	imageLimiter     *SlidingWindowLimiter
	now              func() time.Time
}

// NewPolicyEngine creates a PolicyEngine with the given security config and optional audit recorder.
func NewPolicyEngine(sec config.SecurityConfig, audit AuditRecorder) *PolicyEngine {
	return &PolicyEngine{
		sec:              sec,
		denylistPatterns: sec.EffectiveCredentialDenylist(),
		audit:            audit,
		imageLimiter:     NewSlidingWindowLimiter(),
		now:              time.Now,
	}
}

// SetClock overrides the clock used for rate limiting (intended for tests).
func (p *PolicyEngine) SetClock(nowFn func() time.Time) {
	if nowFn == nil {
		return
	}
	p.mu.Lock()
	p.now = nowFn
	p.mu.Unlock()
}

// UpdateConfig updates security thresholds and credential denylist patterns on hot-reload.
func (p *PolicyEngine) UpdateConfig(sec config.SecurityConfig) {
	p.mu.Lock()
	p.sec = sec
	p.denylistPatterns = sec.EffectiveCredentialDenylist()
	p.mu.Unlock()
}

// Evaluate checks whether req is allowed and writes an audit log entry.
func (p *PolicyEngine) Evaluate(ctx context.Context, req PermissionRequest) PermissionDecision {
	p.mu.RLock()
	sec := p.sec
	patterns := p.denylistPatterns
	nowFn := p.now
	p.mu.RUnlock()

	decision := p.evaluateInternal(req, sec, patterns, nowFn())
	p.recordDecision(ctx, req, decision)
	return decision
}

func (p *PolicyEngine) evaluateInternal(req PermissionRequest, sec config.SecurityConfig, patterns []string, now time.Time) PermissionDecision {
	server, tool, mcp := mcpIdentity(req)
	// Apply global restrictions to both the invocation and any wrapped tool.
	for _, name := range []string{req.ToolName, tool} {
		if isForbiddenHardDenylistTool(normalizeToolNames(name)) {
			return PermissionDecision{Allowed: false, Reason: "hard_denylist_forbidden_tool"}
		}
	}
	values := extractArgStrings(req.Args)
	if req.ToolName == "call_mcp_tool" {
		// agy may serialize the inner argument object as a JSON string.
		if raw, ok := req.Args["Arguments"].(string); ok {
			var args map[string]any
			if json.Unmarshal([]byte(raw), &args) == nil {
				values = append(values, extractArgStrings(args)...)
			}
		}
	}
	for _, val := range values {
		if IsCredentialPath(val, patterns) {
			return PermissionDecision{Allowed: false, Reason: "hard_denylist_credential_path"}
		}
	}
	// The administrator ID allows all non-denylisted capabilities in any chat.
	if req.Admin {
		return PermissionDecision{Allowed: true, Reason: "admin_allow"}
	}

	// Only explicitly identified wxagd calls may cross the execute boundary.
	kind := strings.ToLower(strings.TrimSpace(req.ToolKind))
	if kind == "edit" || kind == "delete" {
		return PermissionDecision{Allowed: false, Reason: "public_forbidden_kind"}
	}
	if mcp {
		if req.Engine != "agy" || server != "wxagd" || tool == "" {
			return PermissionDecision{Allowed: false, Reason: "public_invalid_mcp_source"}
		}
		if req.CanUseMCPTool == nil {
			return PermissionDecision{Allowed: false, Reason: "mcp_unbound"}
		}
		if !req.CanUseMCPTool(tool) {
			return PermissionDecision{Allowed: false, Reason: "public_mcp_not_permitted"}
		}
		return PermissionDecision{Allowed: true, Reason: "public_allow_mcp_tool"}
	}
	if kind == "execute" {
		return PermissionDecision{Allowed: false, Reason: "public_forbidden_kind"}
	}

	// Host tools must match in full. A namespaced suffix is not a host tool.
	switch req.ToolName {
	case "search_web":
		return PermissionDecision{Allowed: true, Reason: "public_allow_search_web"}

	case "image-generator", "image_generator", "generate_image":
		key := req.Channel + ":" + req.ChatID
		if !p.imageLimiter.Allow(key, sec.ImageGenRateLimitPerHour, time.Hour, now) {
			return PermissionDecision{Allowed: false, Reason: "image_gen_rate_limited"}
		}
		return PermissionDecision{Allowed: true, Reason: "public_allow_image_generator"}

	case "read_file":
		candidate, ok := extractPathArg(req.Args)
		if !ok {
			return PermissionDecision{Allowed: false, Reason: "read_file_missing_path"}
		}
		if IsCredentialPath(candidate, patterns) {
			return PermissionDecision{Allowed: false, Reason: "hard_denylist_credential_path"}
		}
		if _, within := IsPathWithinDir(candidate, req.MediaSandboxDir); !within {
			return PermissionDecision{Allowed: false, Reason: "path_outside_media_sandbox"}
		}
		return PermissionDecision{Allowed: true, Reason: "public_allow_media_sandbox_read"}
	}

	// Older clients can use bare MCP names for non-execute requests.
	if req.Engine == "agy" && req.CanUseMCPTool != nil && req.CanUseMCPTool(req.ToolName) {
		return PermissionDecision{Allowed: true, Reason: "public_allow_mcp_tool"}
	}
	return PermissionDecision{Allowed: false, Reason: "public_default_deny"}
}

func (p *PolicyEngine) recordDecision(ctx context.Context, req PermissionRequest, d PermissionDecision) {
	if p.audit == nil {
		return
	}
	decisionStr := "denied"
	if d.Allowed {
		decisionStr = "allowed"
	}
	_, _ = p.audit.RecordAudit(ctx, store.AuditLog{
		Channel:     req.Channel,
		ChatID:      req.ChatID,
		SenderID:    req.SenderID,
		Engine:      req.Engine,
		ToolName:    req.ToolName,
		Decision:    decisionStr,
		Reason:      d.Reason,
		ArgsSummary: sanitizeArgsSummary(req.Args),
	})
}

// mcpIdentity reads only protocol fields. Display titles and command arguments
// cannot establish a tool's origin.
func mcpIdentity(req PermissionRequest) (server, tool string, mcp bool) {
	if name, ok := strings.CutPrefix(req.ToolName, "mcp__"); ok {
		server, tool, _ = strings.Cut(name, "__")
		return server, tool, true
	}
	if req.ToolName != "call_mcp_tool" {
		return "", "", false
	}
	// Some ACP versions keep the JSON quotes around string arguments.
	field := func(key string) string {
		value, _ := req.Args[key].(string)
		if strings.HasPrefix(value, `"`) {
			var decoded string
			if json.Unmarshal([]byte(value), &decoded) != nil {
				return ""
			}
			return decoded
		}
		return value
	}
	return field("ServerName"), field("ToolName"), true
}

func normalizeToolNames(toolName string) (full string, base string) {
	full = strings.ToLower(strings.TrimSpace(toolName))
	base = full
	if idx := strings.LastIndex(base, "__"); idx >= 0 {
		base = base[idx+2:]
	}
	if idx := strings.LastIndexAny(base, "/:"); idx >= 0 {
		base = base[idx+1:]
	}
	return full, base
}

func isForbiddenHardDenylistTool(full, base string) bool {
	for _, frag := range forbiddenFinancialFragments {
		if strings.Contains(full, frag) || strings.Contains(base, frag) {
			return true
		}
	}
	if _, ok := forbiddenOpsExact[base]; ok {
		return true
	}
	if _, ok := forbiddenOpsExact[full]; ok {
		return true
	}
	// Catch prefixed variants such as wechat_forget_credentials or daemon_shutdown.
	for op := range forbiddenOpsExact {
		if strings.HasSuffix(base, "_"+op) || strings.HasSuffix(base, "-"+op) {
			return true
		}
	}
	return false
}

// IsCredentialPath reports whether candidate matches any configured credential
// denylist glob pattern.
func IsCredentialPath(candidate string, patterns []string) bool {
	norm := normalizeSlashPath(candidate)
	if norm == "" {
		return false
	}
	lowerNorm := strings.ToLower(norm)
	lowerBase := strings.ToLower(path.Base(lowerNorm))

	for _, rawPat := range patterns {
		pat := strings.ToLower(normalizeSlashPath(rawPat))
		if pat == "" {
			continue
		}
		if wildcardMatch(pat, lowerNorm) {
			return true
		}
		if !strings.Contains(pat, "/") && wildcardMatch(pat, lowerBase) {
			return true
		}
	}
	return false
}

// IsPathWithinDir resolves candidate and baseDir (including existing symlinks)
// and verifies candidate is strictly inside baseDir.
func IsPathWithinDir(candidate, baseDir string) (string, bool) {
	candidate = strings.TrimSpace(candidate)
	baseDir = strings.TrimSpace(baseDir)
	if candidate == "" || baseDir == "" {
		return "", false
	}

	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", false
	}
	if realBase, err := filepath.EvalSymlinks(absBase); err == nil {
		absBase = realBase
	}

	target := candidate
	if !filepath.IsAbs(target) {
		if strings.HasPrefix(target, "/") || strings.HasPrefix(target, `\`) {
			return "", false
		}
		target = filepath.Join(absBase, target)
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", false
	}
	if realTarget, err := filepath.EvalSymlinks(absTarget); err == nil {
		absTarget = realTarget
	} else {
		parent := filepath.Dir(absTarget)
		if realParent, err := filepath.EvalSymlinks(parent); err == nil {
			absTarget = filepath.Join(realParent, filepath.Base(absTarget))
		}
	}

	if hasReparsePoint(absTarget) || hasReparsePoint(absBase) {
		return "", false
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return absTarget, true
}

func normalizeSlashPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, `\`, `/`)
	return path.Clean(p)
}

func wildcardMatch(pattern, text string) bool {
	// Standard two-pointer '*' / '?' glob matching across '/' boundaries.
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0
	for ti < len(text) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == text[ti]) {
			pi++
			ti++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func extractPathArg(args map[string]any) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	for _, key := range []string{"Path", "path", "file_path", "filepath", "TargetFile", "target_file"} {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s, true
			}
		}
	}
	return "", false
}

func extractArgStrings(v any) []string {
	var out []string
	switch val := v.(type) {
	case string:
		if strings.TrimSpace(val) != "" {
			out = append(out, val)
		}
	case map[string]any:
		for _, item := range val {
			out = append(out, extractArgStrings(item)...)
		}
	case []any:
		for _, item := range val {
			out = append(out, extractArgStrings(item)...)
		}
	}
	return out
}

func sanitizeArgsSummary(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	// Values and even field names may contain credentials or user content.
	return fmt.Sprintf("argument_count=%d", len(args))
}

// DraftTool allows only local, audience-scoped reads.
func DraftTool(name string) bool {
	switch name {
	case "memory_search", "wechat_group_history":
		return true
	}
	return false
}
