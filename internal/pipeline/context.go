package pipeline

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func (e *Engine) scopedInput(ctx context.Context, a memory.Audience, query string, preview bool) runtime.PromptInput {
	in := runtime.PromptInput{AdminProfile: e.adminProfileContext(ctx, a.Admin && !a.Group)}
	if e.memory != nil {
		if resp, err := e.memory.Search(ctx, a.Access(), memory.SearchRequest{Preview: preview, Query: query, Limit: 5}); err == nil {
			in.MemoryItems, in.MemoryContext = memoryBudget(resp.Hits, 1600)
		}
	}
	return in
}

// composeInput keeps the operator's task separate from the destination's history.
func (e *Engine) composeInput(ctx context.Context, cfg *config.Config, a memory.Audience, account string, req ProactiveRequest) (runtime.PromptInput, error) {
	in := e.scopedInput(ctx, a, req.Prompt, req.preview)
	p := cfg.Pipeline
	batch := DebouncedBatch{AccountID: account, IsGroup: a.Group}
	var logs []store.ChatLog
	if e.store != nil && req.scheduled == nil && p.GroupContextLimit > 0 {
		since := time.Time{}
		if a.Group {
			since = time.Now().Add(-time.Duration(p.GroupContextMinutes) * time.Minute)
		}
		var err error
		logs, err = e.store.TargetHistory(ctx, req.Channel, account, req.ChatID, since, p.GroupContextLimit)
		if err != nil {
			return in, err
		}
	}
	task := prompt.Task(req.Prompt)
	if req.scheduled != nil {
		task = prompt.Join(cfg.Prompts.Scheduled, prompt.Text("scheduled")) + "\n" + prompt.Scheduled(req.Prompt)
	} else if req.Mode != "draft" {
		task = prompt.Join(prompt.Text("proactive"), cfg.Prompts.Proactive) + "\n" + task
	}
	attachHistory(&in, batch, nil, logs, p, task)
	in.RecoverText = recoveryText(batch, nil, logs, p, task)
	return in, nil
}

func memoryBudget(hits []memory.SearchHit, left int) ([]runtime.MemoryItem, string) {
	var items []runtime.MemoryItem
	var lines []string
	seen := map[string]bool{}
	for _, h := range hits {
		m := h.Memory
		key := strings.Join(strings.Fields(m.Content), " ")
		line := memory.FormatContextBlock([]memory.SearchHit{h})
		cost := utf8.RuneCountInString(line) + 1
		if key == "" || seen[key] || cost > left {
			continue
		}
		seen[key] = true
		left -= cost
		items = append(items, runtime.MemoryItem{Version: fmt.Sprintf("%s/%d", m.ID, m.UpdatedAt.UnixNano()), Line: line})
		lines = append(lines, line)
	}
	return items, strings.Join(lines, "\n")
}

// Automatic reply bubbles have no message ID and are already in the live
// session. Manual and tool sends carry a channel ID or a synthetic ID.
func replayOutgoing(l store.ChatLog) bool { return l.Direction == "outgoing" && l.MessageID != "" }

// Keep the current trigger even if another turn already included it as background.
func attachHistory(in *runtime.PromptInput, b DebouncedBatch, lines []string, logs []store.ChatLog, p config.PipelineConfig, task string) {
	in.HistoryAfter = func(after int64) (string, int64) {
		next := after
		var delta []store.ChatLog
		for _, l := range logs {
			if l.ID <= after {
				continue
			}
			next = max(next, l.ID)
			if after > 0 && l.Direction == "outgoing" && !replayOutgoing(l) {
				continue
			}
			delta = append(delta, l)
		}
		if len(b.Items) > 0 && b.IsGroup {
			return groupTimeline(b, lines, delta, p), next
		}
		if len(delta) == 0 {
			return task, next
		}
		return prompt.Join(groupTimeline(DebouncedBatch{}, nil, delta, p), task), next
	}
	in.Text, _ = in.HistoryAfter(0)
}

func (e *Engine) chatSystem(cfg *config.Config, ch string, admin bool) string {
	if e.channels == nil {
		return prompt.System(prompt.Join(cfg.Persona.SystemPrompt, cfg.Prompts.Style), admin, false, false)
	}
	caps := e.channels.Capabilities(ch)
	return prompt.System(prompt.Join(cfg.Persona.SystemPrompt, cfg.Prompts.Style), admin, caps.SendVoice && caps.SendText && cfg.Peripherals.TTS.Enabled, caps.SendImage || caps.SendFile)
}

func draftSystem(cfg *config.Config) string {
	p := cfg.Prompts
	return prompt.Join(cfg.Persona.SystemPrompt, p.Style, prompt.Text("memory"), prompt.Text("proactive"), p.Proactive, p.Draft, prompt.Text("draft"))
}
