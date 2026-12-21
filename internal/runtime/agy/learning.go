package agy

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	prompts "wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
)

// SelectFacts returns classifier-proposed facts with the item indices they
// cite. The CLI cannot choose the destination, speaker, privacy level or
// audience; the Go host re-validates every field before storing anything.
func (a *Adapter) SelectFacts(ctx context.Context, texts []string) (result []runtime.MemoryFact, callErr error) {
	cfg := a.cfgFn()
	model := cfg.Runtime.Agy.DefaultModel
	if err := a.checkQuota(ctx, model); err != nil {
		return nil, err
	}
	call := a.begin("learning", model)
	defer func() { a.finish(call, callErr) }()
	cwd, err := os.MkdirTemp("", "wxagd-memory-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cwd)
	c, err := startACPClient(ctx, a.cmdFactory, cfg.Runtime.Agy.BinaryPath, buildCLIArgs(cfg.Runtime.Agy), cwd, func(context.Context, PermissionParams) bool { return false }, a.logger)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	sid, err := c.SessionNew(ctx, cwd, nil, prompts.Join(cfg.Prompts.MemoryAnalysis, prompts.Text("learning")))
	if err != nil {
		return nil, err
	}
	if isSafeSessionID(sid) {
		defer a.cleanSessionCache(cfg, sid)
	}
	defer c.SessionClose(ctx, sid)
	if model != "" {
		if err := c.SessionSetModel(ctx, sid, model); err != nil {
			return nil, err
		}
	}
	raw, _ := json.Marshal(texts)
	var b strings.Builder
	if a.QuotaBlocked(model) {
		return nil, errQuotaPaused
	}
	_, call.usage, err = c.SessionPrompt(ctx, sid, string(raw), nil, nil, func(u SessionUpdate) {
		if u.Type == "agent_message_chunk" {
			b.WriteString(u.Text)
		}
	})
	if err != nil {
		return nil, err
	}
	var wire []struct {
		Index      *int     `json:"index"`
		Kind       *string  `json:"kind"`
		Content    *string  `json:"content"`
		Other      *string  `json:"other"`
		Importance *float64 `json:"importance"`
		Confidence *float64 `json:"confidence"`
		Sources    []int    `json:"sources"`
	}
	if err := json.Unmarshal([]byte(b.String()), &wire); err != nil {
		return nil, err
	}
	facts := make([]runtime.MemoryFact, 0, len(wire))
	for _, w := range wire {
		if w.Index == nil || w.Kind == nil || w.Content == nil {
			continue
		}
		fact := runtime.MemoryFact{Index: *w.Index, Kind: *w.Kind, Content: *w.Content}
		if w.Other != nil {
			fact.Other = *w.Other
		}
		if w.Importance != nil {
			fact.Importance = *w.Importance
		}
		if w.Confidence != nil {
			fact.Confidence = *w.Confidence
		}
		if len(w.Sources) > 0 {
			fact.Sources = w.Sources
		} else {
			fact.Sources = []int{fact.Index}
		}
		facts = append(facts, fact)
	}
	return facts, nil
}
