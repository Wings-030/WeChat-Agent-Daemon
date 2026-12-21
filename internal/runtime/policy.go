package runtime

import (
	"context"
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
	Channel         string
	ChatID          string
	SenderID        string
	Admin           bool
	Engine          string
	ToolName        string
	ToolKind        string
	Args            map[string]any
	MediaSandboxDir string
}

// PermissionDecision represents the outcome of host policy evaluation.
type PermissionDecision struct {
	Allowed bool
	Reason  string
}

// IsAdmin reports whether the verified sender is the configured administrator.
// It uses the channel's sender identity, never the room ID or nickname.
func IsAdmin(admins config.AdminsConfig, channel, senderID string, isGroup bool) bool {
	sender := strings.TrimSpace(senderID)
	if sender == "" || strings.HasSuffix(sender, "@chatroom") {
		return false
	}

	var list []string
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "native":
		list = admins.NativeIDs
	case "weixinoc", "weixin_oc":
		// QR login binds one private owner. Group members never elevate.
		if isGroup || len(admins.WeixinOCIDs) != 1 {
			return false
		}
		list = admins.WeixinOCIDs
	default:
		return false
	}

	for _, id := range list {
		if strings.TrimSpace(id) == sender {
			return true
		}
	}
	return false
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

	publicMCPAllowlist = map[string]struct{}{
		"schedule_create": {}, "schedule_list": {}, "schedule_delete": {}, "schedule_edit": {}, "schedule_pause": {}, "schedule_resume": {}, "schedule_history": {},
		"wechat_list_stickers": {}, "wechat_list_sticker_packs": {}, "wechat_prepare_sticker": {},
		"wechat_send_video":        {},
		"wechat_send_media_batch":  {},
		"wechat_send_contact_card": {},
		"wechat_send_share":        {},
		"wechat_group_note":        {},
		"wechat_pat":               {},
		"wechat_search_messages":   {},
		"wechat_get_contact":       {},
		"wechat_get_group":         {},
		"wechat_group_members":     {},
		"wechat_recall_message":    {},
		"wechat_download_media":    {},
		"wechat_get_chat":          {},
		"wechat_send_voice":        {},
		"wechat_send_text":         {},
		"wechat_send_image":        {},
		"wechat_send_file":         {},
		"wechat_react_sticker":     {},
		"wechat_send_sticker":      {},
		"wechat_group_history":     {},
		"wechat_list_messages":     {},
		"wechat_get_message":       {},
		"memory_search":            {},
		"memory_save":              {},
		"memory_forget":            {},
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
	rawName, baseName := normalizeToolNames(req.ToolName)

	// 1. Global hard denylist applies to every turn.
	if isForbiddenHardDenylistTool(rawName, baseName) {
		return PermissionDecision{Allowed: false, Reason: "hard_denylist_forbidden_tool"}
	}

	// The credential path denylist applies to every turn.
	for _, val := range extractArgStrings(req.Args) {
		if IsCredentialPath(val, patterns) {
			return PermissionDecision{Allowed: false, Reason: "hard_denylist_credential_path"}
		}
	}
	// 2. The administrator ID allows all non-denylisted capabilities in any chat.
	if req.Admin {
		return PermissionDecision{Allowed: true, Reason: "admin_allow"}
	}

	// agy reports MCP calls as execute. Allow only wxagd's exact pat tool;
	// its handler still binds the destination to the active conversation.
	kind := strings.ToLower(strings.TrimSpace(req.ToolKind))
	if req.Channel == "native" && req.Engine == "agy" && kind != "edit" && kind != "delete" && isPatRequest(req) {
		return PermissionDecision{Allowed: true, Reason: "public_allow_wechat_pat"}
	}
	// 3. Everyone else enforces strict default-deny.
	switch kind {
	case "execute", "edit", "delete":
		return PermissionDecision{Allowed: false, Reason: "public_forbidden_kind"}
	}

	switch baseName {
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

	if _, ok := publicMCPAllowlist[baseName]; ok {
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

func isPatRequest(req PermissionRequest) bool {
	if req.ToolName == "mcp__wxagd__wechat_pat" || req.ToolName == "wechat_pat" {
		return true
	}
	if req.ToolName != "call_mcp_tool" {
		return false
	}
	// Depending on the ACP version string values may still be JSON-quoted.
	matches := func(key, want string) bool {
		v, ok := req.Args[key].(string)
		return ok && (v == want || v == fmt.Sprintf("%q", want))
	}
	return matches("ServerName", "wxagd") && matches("ToolName", "wechat_pat")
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
