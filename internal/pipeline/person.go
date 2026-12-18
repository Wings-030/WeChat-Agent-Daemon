package pipeline

import (
	"context"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
)

func person(cfg *config.Config, i memory.Identity) string {
	v := cfg.Admins.MemoryOwner
	if cfg.Channels.Native.AccountID == v[0] && cfg.Channels.WeixinOC.BotID == v[2] && runtime.DetermineProfile(cfg.Admins, "native", v[1], false) == runtime.ProfileAdminPrivate && runtime.DetermineProfile(cfg.Admins, "weixinoc", v[3], false) == runtime.ProfileAdminPrivate {
		return i.Person(memory.Identity{Channel: "native", Account: v[0], User: v[1]}, memory.Identity{Channel: "weixinoc", Account: v[2], User: v[3]})
	}
	return i.ID()
}

func audience(cfg *config.Config, ch, account, chat, sender string, group bool, profile runtime.Profile) memory.Audience {
	i := memory.Identity{Channel: ch, Account: account, User: sender}
	return memory.Audience{Person: person(cfg, i), Window: memory.Window(ch, account, chat), Group: group, Admin: !group && profile == runtime.ProfileAdminPrivate}
}

// VerifiedOwner returns an identity only while both configured endpoints still
// resolve to the same verified administrator.
func VerifiedOwner(cfg *config.Config) string {
	v := cfg.Admins.MemoryOwner
	n := memory.Identity{Channel: "native", Account: v[0], User: v[1]}
	o := memory.Identity{Channel: "weixinoc", Account: v[2], User: v[3]}
	if n.ID() == "" || o.ID() == "" || person(cfg, n) != person(cfg, o) {
		return ""
	}
	return person(cfg, n)
}

// contactName resolves a sender display name from the channel directory when
// the inbound event carries none (native messages have no senderName).
func (e *Engine) contactName(ctx context.Context, channelName, userID string) string {
	if e.channels == nil {
		return ""
	}
	ch, ok := e.channels.Get(channelName)
	if !ok {
		return ""
	}
	resolver, ok := ch.(interface {
		ContactName(context.Context, string) string
	})
	if !ok {
		return ""
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return resolver.ContactName(c, userID)
}
