package agy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
)

func TestQuotaGateRecovery(t *testing.T) {
	dir := t.TempDir()
	cfg := newTestConfig(dir)
	cfg.Runtime.Agy.DefaultModel = "gemini-helium-low"
	log := filepath.Join(dir, "started")
	a := NewAdapter(Options{Config: func() *config.Config { return cfg }, CommandFactory: fakeCommandFactory("stable_sid", log)})
	defer a.Close()
	ctx := t.Context()
	sample := func(weekly, short float64) {
		a.stats.applyQuota([]runtime.QuotaBucket{
			{Group: "Gemini Models", Window: "weekly", Remaining: weekly},
			{Group: "Gemini Models", Window: "5h", Remaining: short, Reset: time.Now().Add(-time.Hour).Format(time.RFC3339)},
			{Group: "Claude and GPT models", Window: "weekly", Remaining: 1},
		}, true, time.Now())
	}
	sample(0, 1)
	spec := runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native"}, ChatID: "one"}
	_, chat := a.RunTurn(ctx, spec, runtime.PromptInput{}, nil)
	_, learning := a.SelectFacts(ctx, []string{"test"})
	_, draft := a.Draft(ctx, runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{DraftOnly: true}, ModelID: "gemini-4-carbon-medium"}, "draft")
	_, sticker := a.DescribeSticker(ctx, "gemini-4-neon-high", nil)
	for _, err := range []error{chat, learning, draft, sticker} {
		if !errors.Is(err, runtime.ErrQuotaExceeded) {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) || a.Monitor().Calls != 0 {
		t.Fatal("blocked calls started ACP or changed usage")
	}
	sample(.15, 0)
	a.stats.applyQuota([]runtime.QuotaBucket{{Group: "Gemini Models", Window: "weekly", Remaining: 1}}, true, time.Now())
	if !a.Monitor().Stale || !a.QuotaBlocked(cfg.Runtime.Agy.DefaultModel) {
		t.Fatal("partial poll released the hold")
	}
	a.stats.applyQuota(nil, false, time.Now())
	if !a.Monitor().Stale || !a.QuotaBlocked(cfg.Runtime.Agy.DefaultModel) {
		t.Fatal("failed query or elapsed reset released the hold")
	}
	spec.ModelID = "claude-opus-5-5-high"
	if _, err := a.RunTurn(ctx, spec, runtime.PromptInput{Text: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	sample(.01, 1)
	spec.ModelID = ""
	if _, err := a.RunTurn(ctx, spec, runtime.PromptInput{Text: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	if a.Monitor().Calls != 2 {
		t.Fatal(a.Monitor())
	}
}

func TestQuotaRejectionAndBackoff(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	a := NewAdapter(Options{Config: func() *config.Config { return cfg }, CommandFactory: fakeCommandFactory("quota", "")})
	defer a.Close()
	a.stats.wake = make(chan struct{}, 1)
	a.stats.applyQuota([]runtime.QuotaBucket{{Group: "Claude and GPT models", Window: "5h", Remaining: 1}}, true, time.Now())
	_, err := a.Draft(t.Context(), runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{DraftOnly: true}, ModelID: "claude-opus"}, "test")
	if !errors.Is(err, runtime.ErrQuotaExceeded) || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	if len(a.stats.wake) != 1 || !a.QuotaBlocked("gpt-test") || a.QuotaBlocked("gemini-test") {
		t.Fatal(a.Monitor())
	}
	if _, err := a.DescribeSticker(t.Context(), "claude-sonnet", nil); !errors.Is(err, errQuotaPaused) || a.Monitor().Calls != 1 {
		t.Fatal(err)
	}
	a.stats.applyQuota([]runtime.QuotaBucket{{Group: "Claude and GPT models", Window: "weekly", Remaining: 0}}, true, time.Now())
	if len(a.Monitor().Holds) != 1 || a.Monitor().Holds[0].Reason != "exhausted" || !a.QuotaBlocked("claude-sonnet") {
		t.Fatal("exhaustion must supersede backoff")
	}
	a.stats.applyQuota([]runtime.QuotaBucket{{Group: "Claude and GPT models", Window: "weekly", Remaining: 1}}, true, time.Now())
	if a.QuotaBlocked("claude-sonnet") {
		t.Fatal("quota did not recover")
	}
	limited := classifyRPCError(&rpcWireError{Code: 429, Message: "Too many requests"})
	if !errors.Is(limited, errRateLimit) {
		t.Fatal(limited)
	}
	a.stats.reject("unknown-model", limited, time.Now().Add(-30*time.Second))
	if !a.QuotaBlocked("unknown-model") || a.QuotaBlocked("unknown-other") {
		t.Fatal("wrong fallback scope")
	}
	a.stats.applyQuota(nil, true, time.Now().Add(31*time.Second))
	if a.QuotaBlocked("unknown-model") {
		t.Fatal("temporary rate limit did not expire")
	}
}

func TestQuotaMonitorFirstSampleAndAutomaticRecovery(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	cfg.Runtime.Agy.BinaryPath = os.Args[0]
	a := &Adapter{cfgFn: func() *config.Config { return cfg }}
	path := filepath.Join(t.TempDir(), "usage.json")
	t.Setenv("WXAGD_TEST_QUOTA", path)
	t.Setenv("WXAGD_TEST_MODELS", "success")
	setQuota := func(value string) {
		raw := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"window":"5h","remaining_fraction":` + value + `}]}]}}}`
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setQuota("0")
	stop := a.StartMonitor(t.Context())
	defer stop()
	if err := a.checkQuota(t.Context(), "gemini-test"); !errors.Is(err, errQuotaPaused) {
		t.Fatal(err)
	}
	setQuota("0.5")
	a.stats.wake <- struct{}{}
	deadline := time.Now().Add(5 * time.Second)
	for a.QuotaBlocked("gemini-test") {
		if time.Now().After(deadline) {
			t.Fatal("monitor did not release quota gate")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestQuotaSchedule(t *testing.T) {
	now := time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC)
	short := now.Add(2 * time.Hour)
	weekly := now.Add(3 * 24 * time.Hour)
	for _, tc := range []struct {
		name       string
		five, week float64
		want       time.Time
	}{
		{"normal", 1, 1, now.Add(30 * time.Minute)},
		{"5h", 0, 1, short},
		{"weekly", 1, 0, weekly},
		{"both", 0, 0, weekly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m monitor
			m.applyQuota([]runtime.QuotaBucket{
				{Group: "Gemini Models", Window: "weekly", Remaining: tc.week, Reset: weekly.Format(time.RFC3339)},
				{Group: "Gemini Models", Window: "5h", Remaining: tc.five, Reset: short.Format(time.RFC3339)},
			}, true, now)
			if got := m.due(true); !got.Equal(tc.want) {
				t.Fatal(got, tc.want)
			}
			if !m.due(false).Equal(now.Add(30 * time.Minute)) {
				t.Fatal("disabled schedule")
			}
		})
	}
	var m monitor
	m.applyQuota([]runtime.QuotaBucket{{Group: "Gemini Models", Window: "weekly"}}, true, now)
	if !m.due(true).Equal(now.Add(24 * time.Hour)) {
		t.Fatal("missing reset")
	}
	buckets := []runtime.QuotaBucket{{Group: "Gemini Models", Window: "weekly", Reset: weekly.Format(time.RFC3339)}}
	m.applyQuota(buckets, true, now)
	at := weekly
	for i, delay := range []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 2 * time.Hour} {
		m.applyQuota(buckets, i != 1, at)
		if !m.due(true).Equal(at.Add(delay)) {
			t.Fatal(i, m.due(true))
		}
		at = at.Add(delay)
	}
}

func TestReleaseAndRestart(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	a := &Adapter{cfgFn: func() *config.Config { return cfg }}
	now := time.Now().Truncate(time.Second)
	reset := now.Add(time.Hour)
	data := []runtime.QuotaBucket{{Group: "Gemini Models", Window: "weekly", Reset: reset.Format(time.RFC3339)}}
	path := filepath.Join(cfg.Daemon.DataDir, "agy-quota.json")
	a.stats.path = path
	a.stats.applyQuota(data, true, now)
	b := &Adapter{cfgFn: a.cfgFn}
	b.stats.restore(path)
	if !b.QuotaBlocked("gemini-a") || !b.stats.due(true).Equal(reset) {
		t.Fatal("restart lost schedule")
	}
	if b.ReleaseQuota("other", "") == nil || b.ReleaseQuota("Gemini Models", "") != nil {
		t.Fatal("wrong release scope")
	}
	b.stats.applyQuota(data, true, now)
	if b.QuotaBlocked("gemini-b") || len(b.Monitor().Released) != 1 {
		t.Fatal("same snapshot reblocked")
	}
	b.stats.reject("gemini-b", runtime.ErrQuotaExceeded, now)
	if !b.QuotaBlocked("gemini-a") {
		t.Fatal("upstream rejection ignored")
	}
	if err := b.ReleaseQuota("Gemini Models", ""); err != nil {
		t.Fatal(err)
	}
	data[0].Reset = reset.Add(time.Hour).Format(time.RFC3339)
	b.stats.applyQuota(data, true, now)
	if !b.QuotaBlocked("gemini-a") {
		t.Fatal("new window bypassed")
	}
	cfg.Runtime.Agy.AutoQuota = false
	b.QuotaConfigChanged()
	if b.QuotaBlocked("gemini-a") || len(b.Monitor().Holds) > 0 {
		t.Fatal("disabled protection")
	}
	cfg.Runtime.Agy.AutoQuota = true
	b.QuotaConfigChanged()
	if !b.QuotaBlocked("gemini-a") {
		t.Fatal("re-enabled protection")
	}
}

func TestMonitorWakesAtPersistedReset(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	cfg.Runtime.Agy.BinaryPath = os.Args[0]
	path := filepath.Join(cfg.Daemon.DataDir, "usage.json")
	t.Setenv("WXAGD_TEST_QUOTA", path)
	t.Setenv("WXAGD_TEST_MODELS", "success")
	raw := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":0.8}]}]}}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	var m monitor
	m.path = filepath.Join(cfg.Daemon.DataDir, "agy-quota.json")
	reset := time.Now().Add(1500 * time.Millisecond)
	m.applyQuota([]runtime.QuotaBucket{{Group: "Gemini Models", Window: "weekly", Reset: reset.Format(time.RFC3339Nano)}}, true, time.Now())
	a := &Adapter{cfgFn: func() *config.Config { return cfg }}
	stop := a.StartMonitor(t.Context())
	defer stop()
	if !errors.Is(a.checkQuota(t.Context(), "gemini-test"), errQuotaPaused) {
		t.Fatal("restart polled before reset")
	}
	for a.QuotaBlocked("gemini-test") {
		if time.Since(reset) > 5*time.Second {
			t.Fatal("automatic wake did not refresh")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if time.Now().Before(reset) {
		t.Fatal("early recovery")
	}
}
