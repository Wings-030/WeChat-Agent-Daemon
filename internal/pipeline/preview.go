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
	group := strings.HasSuffix(chat, "@chatroom")
	admin := runtime.IsAdmin(cfg.Admins, ch, chat, group)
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
		return ok && id == account && runtime.IsAdmin(c.Admins, ch, chat, group) == admin && c.Admins.MemoryOwner == cfg.Admins.MemoryOwner && e.recallReady(ctx, ch, chat) && e.windowReady(ctx, aud.Window)
	}
	if !valid() {
		return out, denied
	}
	r.Channel, r.ChatID, r.preview = ch, chat, true
	input, err := e.composeInput(ctx, cfg, aud, account, r)
	if err != nil {
		return out, denied
	}
	spec := runtime.SessionSpec{Channel: ch, ChatID: chat, Audience: &aud, SenderID: "webui_admin", Admin: admin, PreviewTools: func(name string) { out.Tools = append(out.Tools, name) }}
	hooks := mcp.TurnHooks{}
	if r.Mode == "draft" {
		spec.DraftOnly, spec.Admin = true, false
		out.System = draftSystem(cfg)
	} else {
		out.System = e.chatSystem(cfg, ch, admin)
		d := e.newDelivery(ctx, &spec, account, valid, &hooks)
		defer d.seal()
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
