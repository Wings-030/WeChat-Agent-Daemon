package pipeline

import (
	"context"
	"strings"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
)

type channelBinding struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (e *Engine) binding(name string) context.Context {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	b, ok := e.bindings[name]
	if !ok {
		b.ctx, b.cancel = context.WithCancel(e.ctx)
		e.bindings[name] = b
	}
	return b.ctx
}

// RevokeChannel cancels outstanding work before another adapter takes over.
func (e *Engine) RevokeChannel(name string) {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	if b, ok := e.bindings[name]; ok {
		b.cancel()
		delete(e.bindings, name)
	}
}

func (e *Engine) generation(ch, chat string, advance bool) uint64 {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	key := ch + "\x00" + chat
	if advance {
		e.generations[key]++
	}
	return e.generations[key]
}

// Handler pins queued inbound work to one adapter lifetime.
func (e *Engine) Handler(name string) channel.EventHandler {
	lifetime := e.binding(name)
	return func(ctx context.Context, ev channel.InboundEvent) {
		if ctx.Err() != nil || lifetime.Err() != nil {
			return
		}
		if ev.Type == channel.EventMessage && ev.InitialProfile == "" {
			ev.InitialProfile = string(runtime.DetermineProfile(e.cfgFn().Admins, ev.Channel, ev.SenderID, ev.IsGroup))
		}
		e.ingress.submit(lifetime, name+"\x00"+ev.ChatID, func() {
			if lifetime.Err() == nil {
				e.HandleEvent(lifetime, ev)
			}
		})
	}
}

func channelAccount(cfg *config.Config, ch string) (string, bool) {
	switch ch {
	case "native":
		return cfg.Channels.Native.AccountID, cfg.Channels.Native.Enabled
	case "weixinoc":
		return cfg.Channels.WeixinOC.BotID, cfg.Channels.WeixinOC.Enabled
	}
	return "", false
}

func (e *Engine) access(cfg *config.Config, ev channel.InboundEvent, profile runtime.Profile) bool {
	id, ok := channelAccount(cfg, ev.Channel)
	if !ok || id != ev.AccountID || profile != runtime.DetermineProfile(cfg.Admins, ev.Channel, ev.SenderID, ev.IsGroup) {
		return false
	}
	if profile == runtime.ProfileAdminGroup && (ev.Channel != "native" || id == "" || !ev.IsGroup || !strings.HasSuffix(ev.ChatID, "@chatroom")) {
		return false
	}
	if profile == runtime.ProfileAdminPrivate && ev.Channel == "native" && (ev.ChatID != ev.SenderID || strings.HasSuffix(ev.ChatID, "@chatroom")) {
		return false
	}
	if ev.Channel == "weixinoc" && (profile != runtime.ProfileAdminPrivate || ev.ChatID != ev.SenderID) {
		return false
	}
	return e.acl.CheckAccess(cfg, ev, profile).Allowed
}

func sendText(ctx context.Context, ch channel.Channel, req mcp.SendTextRequest) error {
	res, err := ch.SendText(ctx, req)
	if err != nil {
		return err
	}
	return res.Check()
}
