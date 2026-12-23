package pipeline

import (
	"context"
	"errors"
	"strings"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
)

type PromptPreview struct {
	System string   `json:"system"`
	User   string   `json:"user"`
	Tools  []string `json:"tools"`
}

// PreviewPrompt never binds MCP, runs a model, records reads or consumes tickets.
func (e *Engine) PreviewPrompt(ctx context.Context, r ProactiveRequest) (PromptPreview, error) {
	var out PromptPreview
	cfg := e.cfgFn()
	ch, chat := strings.TrimSpace(r.Channel), strings.TrimSpace(r.ChatID)
	group, admin := proactiveTarget(cfg, ch, chat)
	account, enabled := channelAccount(cfg, ch)
	denied := errors.New("会话不可用，无法预览")
	if !enabled || chat == "" || strings.TrimSpace(r.Prompt) == "" || e.channels == nil || (ch == "weixinoc" && !admin) || (r.Mode != "" && r.Mode != "draft") {
		return out, denied
	}
	if _, ok := e.channels.Get(ch); !ok {
		return out, denied
	}
	aud := audience(cfg, ch, account, chat, chat, group, admin)
	valid := func() bool {
		c := e.cfgFn()
		id, ok := channelAccount(c, ch)
		_, currentAdmin := proactiveTarget(c, ch, chat)
		return ok && id == account && currentAdmin == admin && VerifiedPair(c) == VerifiedPair(cfg) && e.recallReady(ctx, ch, chat) && e.windowReady(ctx, aud.Window)
	}
	if !valid() {
		return out, denied
	}
	r.Channel, r.ChatID, r.preview = ch, chat, true
	input, err := e.composeInput(ctx, cfg, aud, account, r)
	if err != nil {
		return out, denied
	}
	spec := runtime.SessionSpec{
		TurnPermissions: runtime.ProactivePermissions(ch, admin, r.Mode == "draft"),
		ChatID:          chat,
		Audience:        &aud,
		PreviewTools:    func(name string) { out.Tools = append(out.Tools, name) },
	}
	hooks := mcp.TurnHooks{}
	if spec.DraftOnly {
		out.System = draftSystem(cfg)
	} else {
		spec.SystemPrompt = e.chatSystem(cfg, ch, admin, aud.Group)
		d := e.newDelivery(ctx, &spec, account, valid, &hooks)
		defer d.seal()
		out.System = spec.SystemPrompt
		input.TurnNotes = d.turnNotes
		if live, ok := e.rt.(interface {
			PreviewInput(runtime.SessionSpec, runtime.PromptInput) runtime.PromptInput
		}); ok {
			input = live.PreviewInput(spec, input)
		}
	}
	e.bindTools(ctx, &spec, valid, hooks)
	if !valid() {
		return PromptPreview{}, denied
	}
	out.User = runtime.BuildTurnPrompt(input)
	return out, nil
}
