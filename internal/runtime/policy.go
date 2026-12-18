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
	Profile         Profile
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

// DetermineProfile uses the channel's sender identity, never the room ID or nickname.
func DetermineProfile(admins config.AdminsConfig, channel, senderID string, isGroup bool) Profile {
	sender := strings.TrimSpace(senderID)
	if sender == "" || strings.HasSuffix(sender, "@chatroom") {
		return ProfileChatPublic
	}

	var list []string
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "native":
		list = admins.NativeIDs
	case "weixinoc", "weixin_oc":
		// QR login binds one private owner. Never elevate a missing or ambiguous identity.
		if isGroup || len(admins.WeixinOCIDs) != 1 {
			return ProfileChatPublic
		}
		list = admins.WeixinOCIDs
	default:
		return ProfileChatPublic
	}

	for _, id := range list {
		if strings.TrimSpace(id) == sender {
			if isGroup {
				return ProfileAdminGroup
			}
			return ProfileAdminPrivate
		}
	}
	return ProfileChatPublic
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

	publicChatMCPAllowlist = map[string]struct{}{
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

	// 1. Global hard denylist applies to ALL profiles.
	if isForbiddenHardDenylistTool(rawName, baseName) {
		return PermissionDecision{Allowed: false, Reason: "hard_denylist_forbidden_tool"}
	}

	if req.Profile != ProfileAdminPrivate {
		for _, val := range extractArgStrings(req.Args) {
			if IsCredentialPath(val, patterns) {
				return PermissionDecision{Allowed: false, Reason: "hard_denylist_credential_path"}
			}
		}
	}

	// Group administrators retain the credential boundary even for shell arguments.
	if req.Profile == ProfileAdminGroup {
		if req.Channel != "native" || !strings.HasSuffix(req.ChatID, "@chatroom") || req.SenderID == "" || strings.HasSuffix(req.SenderID, "@chatroom") {
			return PermissionDecision{Reason: "invalid_group_identity"}
		}
		for _, arg := range extractArgStrings(req.Args) {
			for _, part := range strings.Fields(arg) {
				if IsCredentialPath(strings.Trim(part, "'\";"), patterns) {
					return PermissionDecision{Reason: "hard_denylist_credential_path"}
				}
			}
		}
		return PermissionDecision{Allowed: true, Reason: "admin_group_allow"}
	}
	// 2. admin_private allows all non-denylisted Antigravity capabilities directly.
	if req.Profile == ProfileAdminPrivate {
		return PermissionDecision{Allowed: true, Reason: "admin_private_allow"}
	}

	// 3. chat_public enforces strict default-deny.
	kind := strings.ToLower(strings.TrimSpace(req.ToolKind))
	switch kind {
	case "execute", "edit", "delete":
		return PermissionDecision{Allowed: false, Reason: "chat_public_forbidden_kind"}
	}

	switch baseName {
	case "search_web":
		return PermissionDecision{Allowed: true, Reason: "chat_public_allow_search_web"}

	case "image-generator", "image_generator", "generate_image":
		key := req.Channel + ":" + req.ChatID
		if !p.imageLimiter.Allow(key, sec.ImageGenRateLimitPerHour, time.Hour, now) {
			return PermissionDecision{Allowed: false, Reason: "image_gen_rate_limited"}
		}
		return PermissionDecision{Allowed: true, Reason: "chat_public_allow_image_generator"}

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
		return PermissionDecision{Allowed: true, Reason: "chat_public_allow_media_sandbox_read"}
	}

	if _, ok := publicChatMCPAllowlist[baseName]; ok {
		return PermissionDecision{Allowed: true, Reason: "chat_public_allow_mcp_tool"}
	}

	return PermissionDecision{Allowed: false, Reason: "chat_public_default_deny"}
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
		Profile:     string(req.Profile),
		Engine:      req.Engine,
		ToolName:    req.ToolName,
		Decision:    decisionStr,
		Reason:      d.Reason,
		ArgsSummary: sanitizeArgsSummary(req.Args),
	})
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
