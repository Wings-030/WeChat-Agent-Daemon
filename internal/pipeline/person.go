package pipeline

import (
	"context"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
)

// VerifiedPair validates both accounts and administrator lists on every snapshot.
func VerifiedPair(cfg *config.Config) memory.OwnerPair {
	v := cfg.Admins.MemoryOwner
	if cfg.Channels.Native.AccountID != v[0] || cfg.Channels.WeixinOC.BotID != v[2] || !runtime.IsAdmin(cfg.Admins, "native", v[1], false) || !runtime.IsAdmin(cfg.Admins, "weixinoc", v[3], false) {
		return memory.OwnerPair{}
	}
	return memory.Pair(memory.Identity{Channel: "native", Account: v[0], User: v[1]}, memory.Identity{Channel: "weixinoc", Account: v[2], User: v[3]})
}

func VerifiedOwner(cfg *config.Config) string { return VerifiedPair(cfg).Shared }

func audience(cfg *config.Config, ch, account, chat, sender string, group, admin bool) memory.Audience {
	i := memory.Identity{Channel: ch, Account: account, User: sender}
	pair := VerifiedPair(cfg)
	a := memory.Audience{Person: i.ID(), Window: memory.Window(ch, account, chat), Group: group, Admin: !group && admin}
	if admin && pair.Shared != "" && pair.Resolve(a.Person) == pair.Shared {
		a.Person = pair.Shared
		a.Pair = pair
	}
	return a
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
