package agy

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/usage"
)

type monitor struct {
	quotaState
	sync.Mutex
	data   runtime.Monitor
	models sync.Mutex
}

func (a *Adapter) Monitor() runtime.Monitor {
	a.stats.Lock()
	defer a.stats.Unlock()
	v := a.stats.data
	v.QuotaDisabled = a.cfgFn != nil && !a.cfgFn().Runtime.Agy.AutoQuota
	if !v.QuotaDisabled {
		for group, w := range a.stats.waits {
			if w.Released {
				v.Released = append(v.Released, group)
				continue
			}
			hold := runtime.QuotaHold{Group: group, Reason: "exhausted", Windows: w.Windows, CheckAt: w.Check.UnixMilli()}
			if !w.Reset.IsZero() {
				hold.Until = w.Reset.UnixMilli()
			}
			v.Holds = append(v.Holds, hold)
		}
		for _, h := range a.stats.cooldowns {
			if _, waiting := a.stats.waits[h.Group]; !waiting && h.Until > time.Now().UnixMilli() {
				v.Holds = append(v.Holds, h)
			}
		}
	}
	v.Usage = append([]runtime.UsageBucket(nil), v.Usage...)
	// A planned wait for a weekly reset is not a failed poll.
	due := a.stats.due(!v.QuotaDisabled)
	v.Stale = v.Stale || v.Sampled == 0 || (!due.IsZero() && time.Since(due) > 5*time.Minute)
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
	ready := make(chan struct{})
	wake := make(chan struct{}, 1)
	changed := make(chan struct{}, 1)
	a.stats.Lock()
	a.stats.ready = ready
	a.stats.wake = wake
	a.stats.changed = changed
	a.stats.restore(filepath.Join(a.cfgFn().Daemon.DataDir, "agy-quota.json"))
	due := func() time.Time { return a.stats.due(a.cfgFn().Runtime.Agy.AutoQuota) }
	initial := due()
	a.stats.Unlock()
	go func() {
		defer close(done)
		if !initial.After(time.Now()) {
			_ = a.RefreshQuota(ctx)
		}
		close(ready)
		_ = a.RefreshModels(ctx)
		catalog := time.NewTicker(30 * time.Minute)
		defer catalog.Stop()
		for ctx.Err() == nil {
			a.stats.Lock()
			delay := time.Until(due())
			a.stats.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-changed:
				continue
			case <-catalog.C:
				_ = a.RefreshModels(ctx)
				continue
			case <-wake:
			case <-time.After(delay):
			}
			_ = a.RefreshQuota(ctx)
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
		a.cliFailure("models", ctx, err)
		return errors.New("model catalog unavailable")
	}
	a.stats.Lock()
	a.stats.data.Models = ids
	a.stats.data.ModelOptions = options
	a.stats.Unlock()
	return nil
}

type measurement struct {
	incomplete         bool
	turn               usage.Turn
	tools              map[string]string
	stage, stop, trace string
	start              time.Time
	purpose, model     string
	reused             bool
	usage              runtime.UsageInfo
}

func (m *measurement) bind(s runtime.SessionSpec, temporary bool) {
	t := &m.turn
	t.Target = usage.Target{Channel: s.Channel, Account: s.AccountID, Chat: s.ChatID, Task: s.TaskID, ChatType: "dm"}
	if s.Audience != nil && s.Audience.Group {
		t.ChatType = "group"
	}
	if !temporary {
		t.Mode = "persistent"
	}
}

func (a *Adapter) begin(purpose, model string) *measurement {
	a.stats.Lock()
	a.stats.data.Active++
	a.stats.Unlock()
	return &measurement{turn: usage.Turn{Mode: "ephemeral"}, stage: "prepare", trace: newTrace(), start: time.Now(), purpose: purpose, model: model}
}
func (a *Adapter) finish(m *measurement, err error) {
	a.report(m, err)
	t := m.turn
	t.Engine, t.Trace, t.Model, t.Purpose = a.Name(), m.trace, m.model, m.purpose
	t.Started, t.Finished, t.Elapsed = m.start.UnixMilli(), time.Now().UnixMilli(), time.Since(m.start).Milliseconds()
	t.Reused, t.Tools = m.reused, int64(len(m.tools))
	t.Status = "success"
	switch {
	case errors.Is(err, context.Canceled):
		t.Status = "cancelled"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, runtime.ErrTurnTimeout):
		t.Status = "timeout"
	case err != nil:
		t.Status = "failed"
	}
	if m.usage.Valid() {
		t.Counts = m.usage
	}
	t.Reported = t.Total
	t.Source, t.Quality = "acp", "reported"
	if t.Total == nil {
		t.Quality = "partial"
		if t.Input != nil && t.Output != nil && (t.Read == nil || *t.Read == 0) && (t.Write == nil || *t.Write == 0) {
			n := *t.Input + *t.Output
			t.Total = &n
		} else if t.Input == nil && t.Output == nil && t.Read == nil && t.Write == nil {
			t.Source, t.Quality = "none", "missing"
		}
	}
	m.reconcile(&t)
	if a.sink != nil && a.cfgFn().Usage.Enabled {
		t.ID = rand.Text()
		a.sink.Record(t)
	}
	a.stats.Lock()
	defer a.stats.Unlock()
	d := &a.stats.data
	elapsed := time.Since(m.start).Milliseconds()
	d.Active--
	d.Calls++
	d.ElapsedMS += elapsed
	if err != nil {
		d.Failures++
		if errors.Is(err, runtime.ErrQuotaExceeded) && !errors.Is(err, errQuotaPaused) && a.cfgFn().Runtime.Agy.AutoQuota {
			a.stats.reject(m.model, err, time.Now())
		}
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
	if t.Read != nil {
		row.CacheReports++
		row.Cached += *t.Read
	}
	if t.Total != nil {
		row.Reported++
		if t.Input != nil {
			row.Input += *t.Input
		}
		if t.Output != nil {
			row.Output += *t.Output
		}
		row.Total += *t.Total
		d.Tokens += *t.Total
	}
}
