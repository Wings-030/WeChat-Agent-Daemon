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
