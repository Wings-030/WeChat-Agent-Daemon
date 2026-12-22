package agy

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/usage"
)

func TestAccountQuota(t *testing.T) {
	raw := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":0.336,"reset_time":"2026-12-22T06:28:29Z"},{"window":"5h","remaining_fraction":0}]}]}}}`)
	v, err := parseQuota(raw)
	if err != nil || len(v) != 2 || v[0].Remaining != 0.336 || v[1].Remaining != 0 || v[1].Reset != "" {
		t.Fatal(v, err)
	}
	if _, err = parseQuota([]byte(`{"status":"SUCCESS"}`)); err == nil {
		t.Fatal("empty quota")
	}
}

func TestParseModels(t *testing.T) {
	raw := []byte("ID\tName\r\ngemini-4-neon-low\tGemini 4 Neon (Low)\r\ngemini-4-neon-high\tGemini 4 Neon (High)\tdefault\n")
	ids, opts := parseModels(raw)
	if len(ids) != 2 || ids[0] != "gemini-4-neon-low" || opts[1].ID != "gemini-4-neon-high" || opts[1].Name != "Gemini 4 Neon (High)" {
		t.Fatalf("unexpected models: ids=%v opts=%v", ids, opts)
	}
}

// Run the test binary as a stand-in for "agy models" on every platform.
func TestMain(m *testing.M) {
	if path := os.Getenv("WXAGD_TEST_QUOTA"); path != "" && len(os.Args) == 3 && os.Args[1] == "usage" && os.Args[2] == "--json" {
		raw, err := os.ReadFile(path)
		if err != nil {
			os.Exit(1)
		}
		os.Stdout.Write(raw)
		os.Exit(0)
	}
	if mode := os.Getenv("WXAGD_TEST_MODELS"); mode != "" {
		if len(os.Args) != 2 || os.Args[1] != "models" {
			os.Exit(2)
		}
		switch mode {
		case "success":
			os.Stdout.WriteString("stable-x\tNew Model (Adaptive)\n")
			os.Exit(0)
		case "failure":
			os.Exit(1)
		case "empty":
			os.Exit(0)
		default:
			os.Exit(2)
		}
	}
	os.Exit(m.Run())
}

func TestRefreshModelsKeepsLastCatalog(t *testing.T) {
	cfg := config.Default()
	cfg.Runtime.Agy.BinaryPath = os.Args[0]
	a := &Adapter{cfgFn: func() *config.Config { return cfg }}
	for _, mode := range []string{"success", "failure", "empty"} {
		t.Setenv("WXAGD_TEST_MODELS", mode)
		err := a.RefreshModels(t.Context())
		options := a.Monitor().ModelOptions
		if (err == nil) != (mode == "success") || len(options) != 1 || options[0].Name != "New Model (Adaptive)" {
			t.Fatal(mode, err, options)
		}
	}
}

func TestUsageAggregation(t *testing.T) {
	a := &Adapter{}
	first := a.begin("dm", "one")
	zero := int64(0)
	input, output := int64(12), int64(8)
	first.usage.Input = &input
	first.usage.Output = &output
	first.usage.Read = &zero
	first.reused = true
	a.finish(first, nil)
	before := a.Monitor()
	a.finish(a.begin("dm", "one"), context.Canceled)
	a.finish(a.begin("draft", "one"), nil)
	after := a.Monitor()
	if len(after.Usage) != 2 || before.Usage[0].Calls != 1 || after.Calls != 3 || after.Tokens != 20 || after.Active != 0 || after.Failures != 1 {
		t.Fatal(after)
	}
	row := after.Usage[0]
	if row.Calls != 2 || row.Reported != 1 || row.Reused != 1 || row.CacheReports != 1 || after.Usage[1].CacheReports != 0 {
		t.Fatal(after)
	}
}

func TestUsageTurnSnapshot(t *testing.T) {
	c := &acpClient{}
	a := &Adapter{}
	call := a.begin("scheduled", "example")
	c.setUpdateHandler(func(u SessionUpdate) {
		if u.Usage == nil {
			t.Fatal("missing usage")
		}
		call.usage = *u.Usage
	})
	// ACP snapshots replace each other. The provider total can include cached reads.
	c.dispatchSessionUpdate([]byte(`{"update":{"sessionUpdate":"usage_update","usage":{"totalTokens":30}}}`))
	c.dispatchSessionUpdate([]byte(`{"update":{"sessionUpdate":"usage_update","usage":{"totalTokens":20},"_meta":{"antigravity":{"turnUsage":{"inputTokens":20,"outputTokens":3,"cachedReadTokens":70,"totalTokens":93}}}}}`))
	a.finish(call, nil)
	got := a.Monitor().Usage[0]
	if got.Total != 93 || got.Input != 20 || got.Output != 3 || got.Cached != 70 || got.Reported != 1 {
		t.Fatal(got)
	}
}

type usageCapture struct{ rows []usage.Turn }

func (c *usageCapture) SaveUsage(_ context.Context, ts []usage.Turn) error {
	c.rows = append(c.rows, ts...)
	return nil
}
func TestUsageAttribution(t *testing.T) {
	cfg := config.Default()
	c := &usageCapture{}
	r := usage.NewRecorder(c, slog.Default())
	a := &Adapter{sink: r, cfgFn: func() *config.Config { return cfg }}
	m := a.begin("scheduled", "model")
	m.bind(runtime.SessionSpec{ChatID: "friend", AccountID: "one", TaskID: "task"}, true)
	n := int64(0)
	m.usage.Total = &n
	a.finish(m, nil)
	cfg.Usage.Enabled = false
	a.finish(a.begin("learning", "model"), nil)
	r.Close()
	if len(c.rows) != 1 {
		t.Fatal(c.rows)
	}
	got := c.rows[0]
	if got.Task != "task" || got.Chat != "friend" || got.Account != "one" || got.Mode != "ephemeral" || got.Total == nil || got.Input != nil {
		t.Fatal(got)
	}
}
