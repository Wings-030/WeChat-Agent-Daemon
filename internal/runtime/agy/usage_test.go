package agy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/store"
	"wechat-agent-daemon/internal/usage"
)

func (c *usageCapture) Record(t usage.Turn) { c.rows = append(c.rows, t) }

func TestUsageWindow(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	c := &usageCapture{}
	a := &Adapter{sink: c, cfgFn: func() *config.Config { return cfg }}
	p := filepath.Join(cfg.Runtime.Agy.GeminiDir, cfg.Runtime.Agy.AppDataDir, "brain", "test", transcriptName)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	const row = `{"type":"PLANNER_RESPONSE","status":"DONE","model":"abc","step_index":7,"input_tokens":10,"output_tokens":2,"cache_read_tokens":30}` + "\n"
	const start = `{"type":"USER_INPUT"}` + "\n"
	for _, tc := range []struct {
		data           string
		reported, want int64
		quality        string
		steps          int
	}{
		{start + row + row, 42, 42, "matched", 1},
		{row, 40, 40, "mismatch", 1},
		{row, -1, 42, "partial", 1},
		{row + "{", 40, 40, "partial", 1},
		{start + row + start, 50, 50, "partial", 0},
		{"", 25, 25, "reported", 0},
	} {
		if err := os.WriteFile(p, []byte(row), 0600); err != nil {
			t.Fatal(err)
		}
		m := a.begin("dm", "abc")
		m.turn.Session = "test"
		if tc.reported >= 0 {
			m.usage.Total = &tc.reported
		}
		w := a.startUsage(cfg, m)
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteString(tc.data); err != nil {
			t.Fatal(err)
		}
		f.Close()
		w.collect(m)
		a.finish(m, nil)
		r := c.rows[len(c.rows)-1]
		if r.Total == nil || *r.Total != tc.want || r.Quality != tc.quality || r.Write != nil || len(r.Steps) != tc.steps {
			t.Fatalf("%+v", r)
		}
	}
}

func TestUsageRecoverTail(t *testing.T) {
	ctx := t.Context()
	cfg := newTestConfig(t.TempDir())
	path := filepath.Join(cfg.Daemon.DataDir, "turns.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.UpsertChatSession(ctx, store.ChatSession{Channel: "native", ChatID: "owner", Engine: "agy", AgentSessionID: "sid", LastActiveAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	turn := usage.Turn{ID: "original", Engine: "agy", Mode: "persistent", Session: "sid", Counts: usage.Counts{Total: new(int64(15))}, Reported: new(int64(15)), Cursor: &usage.Cursor{LastStep: -1}}
	if err = db.SaveUsage(ctx, []usage.Turn{turn}); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := NewAdapter(Options{Usage: &usageCapture{}, Store: db, Config: func() *config.Config { return cfg }})
	defer a.Close()
	p := filepath.Join(cfg.Runtime.Agy.GeminiDir, cfg.Runtime.Agy.AppDataDir, "brain", "sid", transcriptName)
	if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	const row = `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":7,"input_tokens":10,"output_tokens":5,"cache_read_tokens":0}` + "\n"
	for i, data := range []string{`{"type":"USER_INPUT"}` + "\n" + row, row, row} {
		if err = os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		a.RecoverUsage(ctx)
		rows, err := db.UsageTurns(ctx, store.UsageFilter{}, "original")
		if err != nil || len(rows) != 1 || len(rows[0].Steps) != min(i, 1) || *rows[0].Total != 15 {
			t.Fatalf("%d: %+v, %v", i, rows, err)
		}
	}
}

func TestUsageDisabledSkipsTranscripts(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	a := &Adapter{sink: &usageCapture{}}
	m := measurement{}
	m.turn.Session = "sid"
	cfg.Usage.StepDetails = false
	if a.startUsage(cfg, &m) != nil {
		t.Fatal("step logging off")
	}
	cfg.Usage.StepDetails = true
	cfg.Usage.Enabled = false
	if a.startUsage(cfg, &m) != nil {
		t.Fatal("collection off")
	}
}
