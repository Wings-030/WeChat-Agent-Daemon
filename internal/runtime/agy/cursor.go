package agy

import (
	"maps"
	"strings"
	"wechat-agent-daemon/internal/runtime"
)

// Never persist a cursor independently from the model context. A new process
// replays a bounded snapshot, including after an uncertain session/load.
type promptCursor struct {
	window, profile string
	through         int64
	facts           map[string]bool
	turns           int
}

func (c promptCursor) prepare(spec runtime.SessionSpec, in runtime.PromptInput, recovered bool) (runtime.PromptInput, promptCursor) {
	if spec.Audience == nil {
		return in, c
	}
	window := spec.Audience.Window
	// Periodic refresh bounds drift when the CLI silently compacts history.
	if recovered || window != c.window || c.turns >= 32 {
		c = promptCursor{window: window}
	}
	next := c
	next.turns++
	if in.HistoryAfter != nil {
		in.Text, next.through = in.HistoryAfter(c.through)
	}
	next.profile = promptDigest(in.AdminProfile)
	if next.profile == c.profile {
		in.AdminProfile = ""
	}
	if len(in.MemoryItems) > 0 {
		var lines []string
		for _, item := range in.MemoryItems {
			key := promptDigest(item.Version + "\n" + item.Line)
			if next.facts[key] {
				continue
			}
			// A preview or failed turn must leave the live cursor untouched.
			if len(lines) == 0 {
				next.facts = make(map[string]bool, len(c.facts)+len(in.MemoryItems))
				maps.Copy(next.facts, c.facts)
			}
			next.facts[key] = true
			lines = append(lines, item.Line)
		}
		in.MemoryContext = strings.Join(lines, "\n")
	}
	return in, next
}

// PreviewInput uses a copy of the current cursor without starting a process.
func (a *Adapter) PreviewInput(spec runtime.SessionSpec, in runtime.PromptInput) runtime.PromptInput {
	a.procMu.Lock()
	defer a.procMu.Unlock()
	if mp := a.processes[chatKey(spec.Channel, spec.ChatID)]; mp != nil {
		in, _ = mp.cursor.prepare(spec, in, false)
	}
	return in
}
