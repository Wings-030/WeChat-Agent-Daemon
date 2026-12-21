package agy

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"wechat-agent-daemon/internal/runtime"
)

// A pool can serve a request only when all its windows have capacity.
type quotaWait struct {
	Windows  []string
	Reset    time.Time
	Check    time.Time
	Retries  int
	Released bool
}

func (m *monitor) schedule(now time.Time) {
	pending := make(map[string]quotaWait)
	for _, b := range m.data.Buckets {
		if b.Remaining != 0 {
			continue
		}
		w := pending[b.Group]
		w.Windows = append(w.Windows, b.Window)
		reset, _ := time.Parse(time.RFC3339, b.Reset)
		if reset.After(w.Reset) {
			w.Reset = reset
		}
		if reset.IsZero() {
			w.Check = now.Add(24 * time.Hour)
		}
		pending[b.Group] = w
	}
	for group, w := range pending {
		slices.Sort(w.Windows)
		old := m.waits[group]
		if old.Reset.Equal(w.Reset) && slices.Equal(old.Windows, w.Windows) {
			w.Released = old.Released
			if old.Check.After(now) {
				w.Check = old.Check
			}
			w.Retries = old.Retries
		}
		if w.Reset.After(w.Check) {
			w.Check = w.Reset
		}
		if !w.Check.After(now) {
			delays := [...]time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour}
			w.Check = now.Add(delays[max(0, min(w.Retries, len(delays)-1))])
			w.Retries++
		}
		pending[group] = w
	}
	m.waits = pending
	m.nextPoll = now.Add(30 * time.Minute)
}

func (m *monitor) due(enabled bool) time.Time {
	var due time.Time
	if enabled {
		for _, w := range m.waits {
			if !w.Released && (due.IsZero() || w.Check.Before(due)) {
				due = w.Check
			}
		}
	}
	if due.IsZero() {
		return m.nextPoll
	}
	return due
}

func (m *monitor) notify() {
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

// Release only this pool or model. A fresh upstream rejection cancels the
// override, even when the CLI still reports the previous reset timestamp.
func (a *Adapter) ReleaseQuota(group, model string) error {
	m := &a.stats
	m.Lock()
	defer m.Unlock()
	if !a.cfgFn().Runtime.Agy.AutoQuota || (group != "" && model != "") {
		return errors.New("invalid quota release")
	}
	key := "model:" + model
	if group != "" {
		key = "group:" + group
	}
	w, waiting := m.waits[group]
	if (!waiting || w.Released) && m.cooldowns[key].Until <= time.Now().UnixMilli() {
		return errors.New("no active hold")
	}
	if waiting {
		w.Released = true
		m.waits[group] = w
	}
	delete(m.cooldowns, key)
	m.nextPoll = time.Now().Add(30 * time.Minute)
	m.persist()
	m.notify()
	return nil
}

// QuotaConfigChanged is called after the new configuration is published.
func (a *Adapter) QuotaConfigChanged() {
	m := &a.stats
	m.Lock()
	defer m.Unlock()
	m.cooldowns = nil
	for group, w := range m.waits {
		w.Released = false
		m.waits[group] = w
	}
	m.persist()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// The file contains only quota metadata. Never serialize the configuration,
// chat data, CLI output or credentials.
type quotaCache struct {
	Sampled   int64
	Buckets   []runtime.QuotaBucket
	Waits     map[string]quotaWait
	Cooldowns map[string]runtime.QuotaHold
}

func (m *monitor) persist() {
	if m.path == "" {
		return
	}
	raw, err := json.Marshal(quotaCache{m.data.Sampled, m.data.Buckets, m.waits, m.cooldowns})
	if err == nil {
		err = writeCache(m.path, raw)
	}
	if err != nil {
		slog.Warn("could not persist agy quota state")
	}
}

func writeCache(path string, raw []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".quota-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}

func (m *monitor) restore(path string) {
	m.path = path
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var c quotaCache
	if err != nil || json.Unmarshal(raw, &c) != nil {
		slog.Warn("could not load agy quota state")
		return
	}
	m.data.Sampled, m.data.Buckets = c.Sampled, c.Buckets
	m.waits, m.cooldowns = c.Waits, c.Cooldowns
}
