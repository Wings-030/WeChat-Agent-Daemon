package agy

import (
	"strings"
	"testing"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
)

func TestCursorCommitAndRecovery(t *testing.T) {
	spec := runtime.SessionSpec{Audience: &memory.Audience{Window: "a"}}
	input := runtime.PromptInput{AdminProfile: "profile", MemoryItems: []runtime.MemoryItem{{Version: "1", Line: "fact"}}, HistoryAfter: func(n int64) (string, int64) {
		if n == 0 {
			return "all", 30
		}
		return "delta", 35
	}}
	var c promptCursor
	first, next := c.prepare(spec, input, false)
	if first.Text != "all" || c.through != 0 || next.through != 30 {
		t.Fatal(first, c, next)
	}
	second, more := next.prepare(spec, input, false)
	if second.Text != "delta" || second.AdminProfile != "" || second.MemoryContext != "" || more.through != 35 {
		t.Fatal(second, more)
	}
	input.MemoryItems[0].Version = "2"
	changed, _ := more.prepare(spec, input, false)
	if changed.MemoryContext != "fact" {
		t.Fatal(changed)
	}
	for _, recovering := range []bool{true, false} {
		if !recovering {
			spec.Audience.Window = "b"
		}
		got, _ := more.prepare(spec, input, recovering)
		if got.Text != "all" || got.AdminProfile == "" || got.MemoryContext == "" {
			t.Fatal(got)
		}
	}
}

func TestCursorFactWindow(t *testing.T) {
	spec := runtime.SessionSpec{Audience: &memory.Audience{Window: "a"}}
	var c promptCursor
	for turn := 1; turn <= 33; turn++ {
		ids, want := "A", ""
		switch turn {
		case 1:
			ids, want = "ABC", "A\nB\nC"
		case 2:
			ids, want = "BCD", "D"
		case 3:
			ids, want = "ABEE", "E"
		case 4:
			ids = ""
		case 33:
			want = "A"
		}
		var in runtime.PromptInput
		for _, id := range ids {
			in.MemoryItems = append(in.MemoryItems, runtime.MemoryItem{Version: string(id) + "/1", Line: string(id)})
		}
		got, next := c.prepare(spec, in, false)
		if got.MemoryContext != want {
			t.Fatalf("turn %d: %q want %q", turn, got.MemoryContext, want)
		}
		c = next
	}
	if len(c.facts) != 1 || c.turns != 1 {
		t.Fatal(c)
	}
	changed := runtime.PromptInput{MemoryItems: []runtime.MemoryItem{{Version: "A/1", Line: "corrected"}}}
	got, _ := c.prepare(spec, changed, false)
	if got.MemoryContext != "corrected" {
		t.Fatal(got)
	}
}

func TestPreviewAndCancelledTurnKeepCommittedFacts(t *testing.T) {
	cfg := newTestConfig(t.TempDir())
	a := NewAdapter(Options{Config: func() *config.Config { return cfg }, CommandFactory: fakeCommandFactory("cancel_second", "")})
	defer a.Close()
	spec := runtime.SessionSpec{TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "peer"}, ChatID: "peer", Audience: &memory.Audience{Window: "w"}, SystemPrompt: "old"}
	in := runtime.PromptInput{Text: "hello", MemoryItems: []runtime.MemoryItem{{Version: "a", Line: "prior-fact"}}}
	run := func() runtime.TurnResult {
		t.Helper()
		res, err := a.RunTurn(t.Context(), spec, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if first := run(); !strings.Contains(first.Text, "prior-fact") {
		t.Fatal(first)
	}
	spec.SystemPrompt = "new"
	in.MemoryItems = append(in.MemoryItems, runtime.MemoryItem{Version: "b", Line: "new-fact"})
	preview := func() {
		t.Helper()
		if got := a.PreviewInput(spec, in); got.MemoryContext != "new-fact" {
			t.Fatal(got)
		}
	}
	preview()
	preview()
	if second := run(); second.StopReason != "cancelled" {
		t.Fatal(second)
	}
	preview()
	if third := run(); !strings.Contains(third.Text, "new-fact") || strings.Contains(third.Text, "prior-fact") || !strings.Contains(third.Text, "[System update]") {
		t.Fatal(third)
	}
	if got := a.PreviewInput(spec, in); got.MemoryContext != "" {
		t.Fatal(got)
	}
}
