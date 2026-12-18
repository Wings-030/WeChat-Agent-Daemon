package config

type BuiltinCommand struct {
	Name        string `json:"name"`
	Argument    string `json:"argument,omitempty"`
	Description string `json:"description"`
	AdminOnly   bool   `json:"adminOnly"`
}

// BuiltinCommands is shared by the command parser, configuration and both help views.
func BuiltinCommands() []BuiltinCommand {
	return []BuiltinCommand{
		{Name: "/help", Description: "查看可用指令"},
		{Name: "/reset", Description: "重置当前会话并清理旧缓存"},
		{Name: "/forget", Argument: "<记忆ID>", Description: "遗忘本人记忆及同来源记录"},
		{Name: "/status", Description: "查看服务健康与双渠道状态", AdminOnly: true},
		{Name: "/pause", Description: "暂停自动回复", AdminOnly: true},
		{Name: "/resume", Description: "恢复自动回复", AdminOnly: true},
	}
}

func IsBuiltinCommand(name string) bool {
	for _, command := range BuiltinCommands() {
		if command.Name == name {
			return true
		}
	}
	return false
}
