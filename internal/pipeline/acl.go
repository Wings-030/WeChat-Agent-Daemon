package pipeline

import (
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
)

// TriggerResult reports whether an inbound message triggers Agent processing.
type TriggerResult struct {
	Allowed   bool
	Reason    string
	CleanText string
}

// ACL evaluates DM/group admission, wake rules, probabilistic interjection with
// cooldown, event window freshness, and per-chat rate limits.
type ACL struct {
	mu           sync.Mutex
	probCooldown map[string]time.Time
	rateLimiter  *runtime.SlidingWindowLimiter
	now          func() time.Time
	randFloat    func() float64
}

// NewACL creates a thread-safe ACL evaluator.
func NewACL() *ACL {
	return &ACL{
		probCooldown: make(map[string]time.Time),
		rateLimiter:  runtime.NewSlidingWindowLimiter(),
		now:          time.Now,
		randFloat:    rand.Float64,
	}
}

// SetTestHooks overrides clock and RNG for deterministic unit tests.
func (a *ACL) SetTestHooks(nowFn func() time.Time, randFn func() float64) {
	a.mu.Lock()
	if nowFn != nil {
		a.now = nowFn
	}
	if randFn != nil {
		a.randFloat = randFn
	}
	a.mu.Unlock()
}

// CheckAccess is deterministic and safe to repeat before processing or sending.
func (a *ACL) CheckAccess(cfg *config.Config, ev channel.InboundEvent, profile runtime.Profile) TriggerResult {
	if ev.IsFromSelf {
		return TriggerResult{Allowed: false, Reason: "self_message"}
	}

	a.mu.Lock()
	now := a.now()

	a.mu.Unlock()

	if ev.Channel == "native" && !ev.OccurredAt.IsZero() {
		win := cfg.Channels.Native.EventWindow.Std()
		if win > 0 && now.Sub(ev.OccurredAt) > win {
			return TriggerResult{Allowed: false, Reason: "outside_event_window"}
		}
	}

	text := strings.TrimSpace(ev.Text)

	if !ev.IsGroup {
		if profile == runtime.ProfileAdminPrivate {
			return TriggerResult{Allowed: true, Reason: "admin_dm", CleanText: text}
		}
		switch cfg.Access.DMMode {
		case "disabled":
			return TriggerResult{Allowed: false, Reason: "dm_disabled"}
		case "open":
			return TriggerResult{Allowed: true, Reason: "dm_open", CleanText: text}
		case "whitelist":
			if containsTrimmed(cfg.Access.DMWhitelist, ev.SenderID) || containsTrimmed(cfg.Access.DMWhitelist, ev.ChatID) {
				return TriggerResult{Allowed: true, Reason: "dm_whitelist", CleanText: text}
			}
			return TriggerResult{Allowed: false, Reason: "dm_not_whitelisted"}
		default:
			return TriggerResult{Allowed: false, Reason: "dm_unknown_mode"}
		}
	}

	// Group chat rules.
	if cfg.Access.GroupMode == "disabled" {
		return TriggerResult{Allowed: false, Reason: "group_disabled"}
	}
	restricted := cfg.Access.GroupScope == "selected" || (cfg.Access.GroupScope == "" && len(cfg.Access.GroupWhitelist) > 0)
	if restricted && !containsTrimmed(cfg.Access.GroupWhitelist, ev.ChatID) {
		return TriggerResult{Allowed: false, Reason: "group_not_whitelisted"}
	}

	return TriggerResult{Allowed: true, CleanText: text}
}

func (a *ACL) CheckAdmission(cfg *config.Config, ev channel.InboundEvent, profile runtime.Profile) TriggerResult {
	access := a.CheckAccess(cfg, ev, profile)
	if !access.Allowed || !ev.IsGroup {
		return access
	}
	text := access.CleanText
	a.mu.Lock()
	now, randFn := a.now(), a.randFloat
	a.mu.Unlock()
	if ev.SenderID != "" && containsTrimmed(cfg.Access.ChaseBot[ev.ChatID], ev.SenderID) {
		return TriggerResult{Allowed: true, Reason: "chase_bot", CleanText: text}
	}
	if ev.MentionsSelf {
		return TriggerResult{Allowed: true, Reason: "group_mention", CleanText: text}
	}

	for _, prefix := range cfg.Access.WakePrefixes {
		p := strings.TrimSpace(prefix)
		if p != "" && strings.HasPrefix(text, p) {
			stripped := strings.TrimSpace(strings.TrimPrefix(text, p))
			if stripped == "" {
				stripped = text
			}
			return TriggerResult{Allowed: true, Reason: "group_prefix", CleanText: stripped}
		}
	}

	probCfg := cfg.Access.ProbabilityReply
	if cfg.Access.GroupMode == "probability" || probCfg.Enabled {
		if len(probCfg.AllowedGroups) > 0 && !containsTrimmed(probCfg.AllowedGroups, ev.ChatID) {
			return TriggerResult{Allowed: false, Reason: "group_prob_not_allowed"}
		}
		a.mu.Lock()
		last := a.probCooldown[ev.ChatID]
		inCooldown := !last.IsZero() && probCfg.Cooldown.Std() > 0 && now.Sub(last) < probCfg.Cooldown.Std()
		if ev.Admitted || (!inCooldown && randFn() < probCfg.Probability) {
			a.probCooldown[ev.ChatID] = now
			a.mu.Unlock()
			return TriggerResult{Allowed: true, Reason: "group_probability", CleanText: text}
		}
		a.mu.Unlock()
		return TriggerResult{Allowed: false, Reason: "group_prob_skipped"}
	}

	return TriggerResult{Allowed: false, Reason: "group_not_triggered"}
}

// CheckRateLimit enforces per-chat invocation limits for chat_public sessions.
func (a *ACL) CheckRateLimit(cfg *config.Config, ev channel.InboundEvent, profile runtime.Profile) bool {
	if profile == runtime.ProfileAdminPrivate {
		return true
	}
	limit := cfg.Security.PublicRateLimitPerMin
	if limit <= 0 {
		return true
	}
	a.mu.Lock()
	now := a.now()
	a.mu.Unlock()
	return a.rateLimiter.Allow(ev.Channel+":"+ev.ChatID, limit, time.Minute, now)
}

func containsTrimmed(list []string, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	for _, item := range list {
		if strings.TrimSpace(item) == target {
			return true
		}
	}
	return false
}
