package pipeline

import (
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
