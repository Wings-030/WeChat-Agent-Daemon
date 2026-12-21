package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
	"wechat-agent-daemon/internal/runtime"
)

type monitor struct {
	sync.Mutex
	data   runtime.Monitor
	models sync.Mutex
}

func (a *Adapter) Monitor() runtime.Monitor {
	a.stats.Lock()
	defer a.stats.Unlock()
	v := a.stats.data
	v.Usage = append([]runtime.UsageBucket(nil), v.Usage...)
	v.Stale = v.Stale || time.Since(time.UnixMilli(v.Sampled)) > 10*time.Minute
	return v
}
func parseQuota(raw []byte) ([]runtime.QuotaBucket, error) {
	var v struct {
		Status  string
		Command struct {
			Name string
			Data struct {
				Groups []struct {
					Name    string
					Buckets []struct {
						Window    string
						Remaining *float64 `json:"remaining_fraction"`
						Reset     string   `json:"reset_time"`
					}
				}
			}
		}
	}
	invalid := errors.New("unsupported agy usage response")
	if json.Unmarshal(raw, &v) != nil || v.Status != "SUCCESS" || v.Command.Name != "usage" {
		return nil, invalid
	}
	var out []runtime.QuotaBucket
	for _, g := range v.Command.Data.Groups {
		for _, b := range g.Buckets {
			if b.Remaining == nil || *b.Remaining < 0 || *b.Remaining > 1 || g.Name == "" || b.Window == "" {
				return nil, invalid
			}
			if b.Reset != "" {
				if _, err := time.Parse(time.RFC3339, b.Reset); err != nil {
					return nil, invalid
				}
			}
			out = append(out, runtime.QuotaBucket{Group: g.Name, Window: b.Window, Remaining: *b.Remaining, Reset: b.Reset})
		}
	}
	if len(out) == 0 {
		return nil, invalid
	}
	return out, nil
}

func parseModels(raw []byte) ([]string, []runtime.ModelOption) {
	var ids []string
	var opts []runtime.ModelOption
	seen := make(map[string]struct{})
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		id, rest, ok := strings.Cut(line, "\t")
		id = strings.TrimSpace(id)
		if !ok || id == "" || strings.ContainsAny(id, " /\\") || strings.EqualFold(id, "id") || strings.EqualFold(id, "model") {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		name := strings.TrimSpace(rest)
		if first, _, hasTab := strings.Cut(name, "\t"); hasTab {
			name = strings.TrimSpace(first)
		}
		ids = append(ids, id)
		opts = append(opts, runtime.ModelOption{ID: id, Name: name})
	}
	return ids, opts
}

// StartMonitor samples account-level CLI data independently of chat sessions.
func (a *Adapter) StartMonitor(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			path := a.cfgFn().Runtime.Agy.BinaryPath
			run := func(args ...string) ([]byte, error) {
				c, stop := context.WithTimeout(ctx, 20*time.Second)
				defer stop()
				cmd := exec.CommandContext(c, path, args...)
				cmd.WaitDelay = time.Second
				return cmd.Output()
			}
			raw, err := run("usage", "--json")
			buckets, parseErr := parseQuota(raw)
			a.stats.Lock()
			d := &a.stats.data
			d.Stale = err != nil || parseErr != nil
			if !d.Stale {
				d.Buckets = buckets
				d.Sampled = time.Now().UnixMilli()
			}
			a.stats.Unlock()
			_ = a.RefreshModels(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

// RefreshModels replaces the complete catalog only after a successful CLI query.
func (a *Adapter) RefreshModels(ctx context.Context) error {
	if !a.stats.models.TryLock() {
		return errors.New("model query already running")
	}
	defer a.stats.models.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.cfgFn().Runtime.Agy.BinaryPath, "models")
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	ids, options := parseModels(raw)
	if err != nil || len(ids) == 0 {
		return errors.New("model catalog unavailable")
	}
	a.stats.Lock()
	a.stats.data.Models = ids
	a.stats.data.ModelOptions = options
	a.stats.Unlock()
	return nil
}

type measurement struct {
	start          time.Time
	purpose, model string
	reused         bool
	usage          runtime.UsageInfo
}

func (a *Adapter) begin(purpose, model string) *measurement {
	a.stats.Lock()
	a.stats.data.Active++
	a.stats.Unlock()
	return &measurement{start: time.Now(), purpose: purpose, model: model}
}
func (a *Adapter) finish(m *measurement, err error) {
	a.stats.Lock()
	defer a.stats.Unlock()
	d := &a.stats.data
	elapsed := time.Since(m.start).Milliseconds()
	d.Active--
	d.Calls++
	d.ElapsedMS += elapsed
	if err != nil {
		d.Failures++
	}
	var row *runtime.UsageBucket
	for i := range d.Usage {
		if d.Usage[i].Purpose == m.purpose && d.Usage[i].Model == m.model {
			row = &d.Usage[i]
			break
		}
	}
	if row == nil {
		d.Usage = append(d.Usage, runtime.UsageBucket{Purpose: m.purpose, Model: m.model})
		row = &d.Usage[len(d.Usage)-1]
	}
	row.Calls++
	row.ElapsedMS += elapsed
	if err != nil {
		row.Failures++
	}
	if m.reused {
		row.Reused++
	}
	u := m.usage
	if u.CachedReadTokens != nil {
		row.CacheReports++
		row.Cached += *u.CachedReadTokens
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if u.TotalTokens > 0 {
		row.Reported++
		row.Input += u.InputTokens
		row.Output += u.OutputTokens
		row.Total += u.TotalTokens
		d.Tokens += u.TotalTokens
	}
}
