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

// Proactive turns use the destination for access checks. The task owner
// is checked separately and does not grant privileges to the destination.
func proactiveTarget(cfg *config.Config, channel, chat string) (group, admin bool) {
	group = strings.HasSuffix(chat, "@chatroom")
	return group, runtime.IsAdmin(cfg.Admins, channel, chat, group)
}

func (e *Engine) access(cfg *config.Config, ev channel.InboundEvent, admin bool) bool {
	id, ok := channelAccount(cfg, ev.Channel)
	if !ok || id != ev.AccountID || admin != runtime.IsAdmin(cfg.Admins, ev.Channel, ev.SenderID, ev.IsGroup) {
		return false
	}
	if ev.Channel == "weixinoc" && (!admin || ev.ChatID != ev.SenderID) {
		return false
	}
	return e.acl.CheckAccess(cfg, ev, admin).Allowed
}

func sendText(ctx context.Context, ch channel.Channel, req mcp.SendTextRequest) error {
	res, err := ch.SendText(ctx, req)
	if err != nil {
		return err
	}
	return res.Check()
}
