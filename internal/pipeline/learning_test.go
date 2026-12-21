package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func TestIdleReviewDrainsPartialWindows(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := memory.Open(ctx, ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "bot"
	cfg.Access.DMMode = "open"
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Store: db, Memory: m})
	defer e.Close()
	for _, chat := range []string{"alice", "bob"} {
		for _, msg := range []string{"1", "2", "3"} {
			if err = db.EnqueueSample(ctx, store.Sample{Channel: "native", Account: "bot", Window: memory.Window("native", "bot", chat), Chat: chat, Sender: chat, Message: msg, Body: chat, Reply: "ok"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	f := &factClassifier{}
	cooldown := map[string]time.Time{}
	for i, want := range []string{"", "alice", "bob", ""} {
		worked, err := e.learn(ctx, f, i > 0, 0, cooldown)
		if err != nil || worked != (want != "") {
			t.Fatal(i, worked, err)
		}
		if worked {
			if len(f.texts) != 3 {
				t.Fatal(f.texts)
			}
			for _, s := range f.texts {
				if !strings.Contains(s, want) {
					t.Fatal(s)
				}
			}
		}
	}
}

type flakyClassifier struct{ calls []string }

func (f *flakyClassifier) SelectFacts(_ context.Context, texts []string) ([]runtime.MemoryFact, error) {
	f.calls = append(f.calls, texts[0])
	if len(f.calls) == 1 {
		return nil, errors.New("temporary error")
	}
	return nil, nil
}

type factClassifier struct{ texts []string }

func (f *factClassifier) SelectFacts(_ context.Context, texts []string) ([]runtime.MemoryFact, error) {
	f.texts = texts
	return []runtime.MemoryFact{
		{Index: 0, Kind: "person", Content: "Master 喜欢喝乌龙茶", Importance: 0.6, Confidence: 0.8, Sources: []int{0}},
		{Index: 99, Kind: "person", Content: "越界引用不应入库", Sources: []int{99}},
	}, nil
}

func TestLearningStoresStructuredFactWithBothSides(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := memory.Open(ctx, ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "bot"
	cfg.Access.DMMode = "open"
	cfg.Pipeline.MemoryDMRounds = 1
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Store: db, Memory: m})
	defer e.Close()
	if err = db.EnqueueSample(ctx, store.Sample{Channel: "native", Account: "bot", Window: memory.Window("native", "bot", "alice"), Chat: "alice", Sender: "alice", Message: "m1", Body: "我最喜欢喝乌龙茶了", Reply: "记住啦"}); err != nil {
		t.Fatal(err)
	}
	f := &factClassifier{}
	if _, err = e.learn(ctx, f, false, 0, map[string]time.Time{}); err != nil {
		t.Fatal(err)
	}
	if len(f.texts) != 1 || !strings.Contains(f.texts[0], "乌龙茶") || !strings.Contains(f.texts[0], "记住啦") {
		t.Fatalf("classifier should see both sides of the exchange: %v", f.texts)
	}
	if n, err := m.Count(ctx); err != nil || n != 1 {
		t.Fatalf("expected one stored fact (the out-of-range proposal must be dropped), got %d %v", n, err)
	}
	if n, err := db.PendingLearning(ctx); err != nil || n != 0 {
		t.Fatalf("sample should be completed: %d %v", n, err)
	}
}

func TestLearningSkipsFailedWindowUntilCooldownExpires(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := memory.Open(ctx, ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	cfg := config.Default()
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "bot"
	cfg.Access.DMMode = "open"
	cfg.Pipeline.MemoryDMRounds = 1
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Store: db, Memory: m})
	defer e.Close()
	for _, chat := range []string{"alice", "bob"} {
		if err = db.EnqueueSample(ctx, store.Sample{Channel: "native", Account: "bot", Window: memory.Window("native", "bot", chat), Chat: chat, Sender: chat, Message: "1", Body: chat, Reply: "reply-" + chat}); err != nil {
			t.Fatal(err)
		}
	}
	f := &flakyClassifier{}
	cooldown := make(map[string]time.Time)
	first := memory.Window("native", "bot", "alice")
	if _, err = e.learn(ctx, f, false, 0, cooldown); err == nil || time.Until(cooldown[first]) < 9*time.Minute {
		t.Fatal(cooldown)
	}
	for range 2 {
		if _, err = e.learn(ctx, f, false, 0, cooldown); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.PendingLearning(ctx); err != nil || n != 1 || len(f.calls) != 2 || !strings.Contains(f.calls[1], "bob") {
		t.Fatal(n, err, f.calls)
	}
	cooldown[first] = time.Now().Add(-time.Second)
	if _, err = e.learn(ctx, f, false, 0, cooldown); err != nil || len(cooldown) != 0 || len(f.calls) != 3 || !strings.Contains(f.calls[2], "alice") {
		t.Fatal(err, cooldown, f.calls)
	}
}

func TestDailyReviewBoundaryAndRestart(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, err := memory.Open(ctx, ":memory:", memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	cfg := config.Default()
	cfg.Pipeline.IdleReview = 0
	cfg.Channels.Native.Enabled = true
	cfg.Channels.Native.AccountID = "bot"
	cfg.Access.DMMode = "open"
	e := NewEngine(Options{Config: func() *config.Config { return cfg }, Store: db, Memory: m})
	defer e.Close()
	enqueue := func(chat, msg string) {
		if err := db.EnqueueSample(ctx, store.Sample{Channel: "native", Account: "bot", Window: memory.Window("native", "bot", chat), Chat: chat, Sender: chat, Message: msg, Body: chat, Reply: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("alice", "1")
	enqueue("bob", "1")
	var daily dailyReview
	now := time.Date(2026, 12, 21, 4, 0, 0, 0, time.FixedZone("local", 8*3600))
	f := &factClassifier{}
	tick := func(at time.Time, want int) {
		t.Helper()
		if err := e.reviewTick(ctx, f, map[string]time.Time{}, &daily, at); err != nil {
			t.Fatal(err)
		}
		if n, err := db.PendingLearning(ctx); n != want || err != nil {
			t.Fatal(at, n, err)
		}
	}
	tick(now.Add(-time.Second), 2)
	tick(now, 1)
	enqueue("bob", "2")
	tick(now.Add(time.Minute), 1)
	tick(now.Add(2*time.Minute), 1)
	if done, err := m.DailyReviewDone(ctx, "2026-12-21"); !done || err != nil {
		t.Fatal(done, err)
	}
	daily = dailyReview{}
	tick(now.Add(time.Hour), 1)
	tick(now.Add(26*time.Hour), 0)
}
