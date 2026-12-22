package agy

import (
	"os"
	"path/filepath"
	"testing"
	"wechat-agent-daemon/internal/config"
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
