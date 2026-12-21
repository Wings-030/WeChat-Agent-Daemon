package agy

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"wechat-agent-daemon/internal/runtime"
)

var _ runtime.QuotaGate = (*Adapter)(nil)

// All state here is protected by monitor.Mutex. The quota snapshot is
// authoritative for exhaustion. RPC failures also work without a snapshot.
type quotaState struct {
	cooldowns   map[string]runtime.QuotaHold
	wake        chan struct{}
	ready       chan struct{}
	nextRefresh time.Time
}

// agy reports families in group titles, e.g. "Claude and GPT models".
// Never guess a pool for an unknown or ambiguous family.
func (m *monitor) groupFor(model string) string {
	family, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(model)), "-")
	group := ""
	for _, b := range m.data.Buckets {
		for _, word := range strings.Fields(strings.ToLower(b.Group)) {
			if word == family {
				if group != "" && group != b.Group {
					return ""
				}
				group = b.Group
			}
		}
	}
	return group
}

func (a *Adapter) QuotaBlocked(model string) bool {
	m := &a.stats
	m.Lock()
	defer m.Unlock()
	group := m.groupFor(model)
	for _, b := range m.data.Buckets {
		if b.Group == group && b.Remaining == 0 {
			return true
		}
	}
	now := time.Now().UnixMilli()
	return m.cooldowns["model:"+model].Until > now || m.cooldowns["group:"+group].Until > now
}

// Wait for the initial poll before launching ACP. Later checks use the cache.
func (a *Adapter) checkQuota(ctx context.Context, model string) error {
	a.stats.Lock()
	ready := a.stats.ready
	a.stats.Unlock()
	if ready != nil {
		select {
		case <-ready:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if a.QuotaBlocked(model) {
		return errQuotaPaused
	}
	return nil
}

var errQuotaPaused = fmt.Errorf("%w: paused", runtime.ErrQuotaExceeded)
var errRateLimit = errors.New("agy: temporary rate limit")

func (m *monitor) reject(model string, err error, now time.Time) {
	group := m.groupFor(model)
	hold := runtime.QuotaHold{Group: group, Reason: "quota_error", Until: now.Add(5 * time.Minute).UnixMilli()}
	key := "group:" + group
	if group == "" {
		key = "model:" + model
		hold.Model = model
	}
	if errors.Is(err, errRateLimit) {
		hold.Reason = "rate_limit"
		hold.Until = now.Add(time.Minute).UnixMilli()
	}
	if m.cooldowns == nil {
		m.cooldowns = make(map[string]runtime.QuotaHold)
	}
	if m.cooldowns[key].Until < hold.Until {
		m.cooldowns[key] = hold
	}
	if !now.Before(m.nextRefresh) {
		m.nextRefresh = now.Add(30 * time.Second)
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
}

func (a *Adapter) sampleQuota(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.cfgFn().Runtime.Agy.BinaryPath, "usage", "--json")
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	buckets, parseErr := parseQuota(raw)
	a.stats.applyQuota(buckets, err == nil && parseErr == nil, time.Now())
}

func (m *monitor) applyQuota(buckets []runtime.QuotaBucket, ok bool, now time.Time) {
	m.Lock()
	defer m.Unlock()
	m.data.Stale = !ok
	if !ok {
		return
	}
	// A missing exhausted window is not evidence of recovery. Still apply
	// new information for the other models in a partial response.
	for _, old := range m.data.Buckets {
		if old.Remaining == 0 && !slices.ContainsFunc(buckets, func(b runtime.QuotaBucket) bool {
			return b.Group == old.Group && b.Window == old.Window
		}) {
			buckets = append(buckets, old)
			m.data.Stale = true
		}
	}
	m.data.Buckets = buckets
	m.data.Sampled = now.UnixMilli()
	for key, h := range m.cooldowns {
		if h.Until <= now.UnixMilli() {
			delete(m.cooldowns, key)
		}
	}
	for _, b := range buckets {
		if b.Remaining == 0 {
			delete(m.cooldowns, "group:"+b.Group)
		}
	}
}
