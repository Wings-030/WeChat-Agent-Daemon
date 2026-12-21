package agy

import (
	"testing"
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
