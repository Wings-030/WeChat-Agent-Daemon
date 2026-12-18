package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/store"
)

type flakyClassifier struct{ calls []string }

func (f *flakyClassifier) SelectFacts(_ context.Context, texts []string) (map[int]string, error) {
	f.calls = append(f.calls, texts[0])
	if len(f.calls) == 1 {
		return nil, errors.New("temporary error")
	}
	return nil, nil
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
	if e.learn(ctx, f, false, cooldown) == nil || time.Until(cooldown[first]) < 9*time.Minute {
		t.Fatal(cooldown)
	}
	for range 2 {
		if err = e.learn(ctx, f, false, cooldown); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.PendingLearning(ctx); err != nil || n != 1 || len(f.calls) != 2 || !strings.Contains(f.calls[1], "bob") {
		t.Fatal(n, err, f.calls)
	}
	cooldown[first] = time.Now().Add(-time.Second)
	if err = e.learn(ctx, f, false, cooldown); err != nil || len(cooldown) != 0 || len(f.calls) != 3 || !strings.Contains(f.calls[2], "alice") {
		t.Fatal(err, cooldown, f.calls)
	}
}
