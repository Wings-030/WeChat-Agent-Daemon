package pipeline

import (
	"context"
	"time"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func (e *Engine) scopedInput(ctx context.Context, a memory.Audience, query string) runtime.PromptInput {
	in := runtime.PromptInput{AdminProfile: e.adminProfileContext(ctx, a.Admin && !a.Group)}
	if e.memory != nil {
		if resp, err := e.memory.Search(ctx, a.Access(), memory.SearchRequest{Query: query, Limit: 5}); err == nil {
			in.MemoryContext = memory.FormatContextBlock(resp.Hits)
		}
	}
	return in
}

// composeInput keeps the operator's task separate from the destination's history.
func (e *Engine) composeInput(ctx context.Context, cfg *config.Config, a memory.Audience, account string, req ProactiveRequest) (runtime.PromptInput, error) {
	in := e.scopedInput(ctx, a, req.Prompt)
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
	task := "[Task]\n" + req.Prompt
	if req.scheduled != nil {
		task = prompt.Text("scheduled") + "\n[Scheduled]\n" + req.Prompt
	} else if req.Mode != "draft" {
		task = prompt.Text("proactive") + "\n" + task
	}
	in.Text = task
	if len(logs) > 0 {
		in.Text = prompt.Join(groupTimeline(batch, nil, logs, p), task)
	}
	in.RecoverText = recoveryText(batch, nil, logs, p, task)
	return in, nil
}
