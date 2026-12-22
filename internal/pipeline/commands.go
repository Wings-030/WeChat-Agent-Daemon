package pipeline

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
)

type parsedCommand struct {
	Name string
	Args string
}

// A WeChat mention may contain spaces in the display name. Prefer its
// U+2005 separator, falling back to a single whitespace-delimited name.
func commandText(ev channel.InboundEvent) (text string, direct bool) {
	text = strings.TrimSpace(ev.Text)
	if ev.IsGroup && strings.HasPrefix(text, "@") {
		idx := strings.IndexAny(text, " \t\u2005\n")
		if sep := strings.Index(text, "\u2005"); sep > 0 && !strings.ContainsAny(text[:sep], "/\n") {
			idx = sep
		}
		if idx > 1 {
			return strings.TrimSpace(text[idx:]), ev.MentionsSelf && !ev.MentionsAll && !strings.Contains(text[1:idx], "@")
		}
	}
	return text, false
}

// Local commands never call the Agent CLI and consume zero model quota.
func parseLocalCommand(ev channel.InboundEvent, custom ...map[string]string) (parsedCommand, bool) {
	text, direct := commandText(ev)
	if !strings.HasPrefix(text, "/") || ev.IsGroup && !direct {
		return parsedCommand{}, false
	}

	fields := strings.Fields(text)
	if len(fields) == 0 {
		return parsedCommand{}, false
	}
	cmd := strings.ToLower(fields[0])
	if config.IsBuiltinCommand(cmd) {
		args := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
		return parsedCommand{Name: cmd, Args: args}, true
	}
	if len(custom) > 0 && len(fields) == 1 && custom[0][cmd] != "" {
		return parsedCommand{Name: cmd}, true
	}
	return parsedCommand{}, false
}

func (e *Engine) executeLocalCommand(ctx context.Context, ev channel.InboundEvent, admin bool, cmd parsedCommand) string {
	isAdmin := admin

	switch cmd.Name {
	case "/help":
		var help strings.Builder
		help.WriteString("可用指令：")
		for _, c := range config.BuiltinCommands() {
			if c.AdminOnly && !isAdmin {
				continue
			}
			help.WriteString("\n" + c.Name)
			if c.Argument != "" {
				help.WriteString(" " + c.Argument)
			}
			help.WriteString(" - " + c.Description)
			if c.AdminOnly {
				help.WriteString("（管理员）")
			}
		}
		for _, name := range slices.Sorted(maps.Keys(e.cfgFn().Pipeline.Commands)) {
			help.WriteString("\n" + name + " - 自定义快捷回复")
		}
		return help.String()

	case "/forget":
		if cmd.Args == "" || len(strings.Fields(cmd.Args)) != 1 {
			return "用法：/forget <记忆ID>，同时清除各版本及同来源记录。"
		}
		if e.memory == nil || e.rt == nil {
			return "记忆服务未启用。"
		}
		lock := e.lockForChat(ev.Channel, ev.ChatID)
		lock.Lock()
		defer lock.Unlock()
		cfg := e.cfgFn()
		if ctx.Err() != nil || e.IsPaused() || !e.access(cfg, ev, admin) {
			return ""
		}
		a := audience(cfg, ev.Channel, ev.AccountID, ev.ChatID, ev.SenderID, ev.IsGroup, admin)
		if err := e.memory.Delete(ctx, a.Access(), cmd.Args, a.Person); err != nil {
			return "未能遗忘，请核对记忆 ID 和当前会话权限。"
		}
		if err := e.applyForget(ctx, ev.Channel, ev.ChatID, a.Window); err != nil {
			return "已停止召回，当前会话缓存待清理。"
		}
		return "已遗忘该记忆的各版本及同来源记录。其他受影响的会话将在下次使用前重置。"
	case "/reset":
		if e.rt == nil {
			return "运行时未初始化，无法重置会话。"
		}
		if ctx.Err() != nil || e.IsPaused() || !e.access(e.cfgFn(), ev, admin) {
			return ""
		}
		if e.store != nil {
			if err := e.store.ResetHistory(ctx, ev.Channel, ev.ChatID, ev.ReceiptID); err != nil {
				return "重置历史记录失败。"
			}
		}
		e.generation(ev.Channel, ev.ChatID, true)
		e.debouncer.Reset(ev.Channel, ev.ChatID)
		// Invalidate queued turns before waiting for an active turn to finish.
		lock := e.lockForChat(ev.Channel, ev.ChatID)
		lock.Lock()
		defer lock.Unlock()
		if ctx.Err() != nil || !e.access(e.cfgFn(), ev, admin) {
			return ""
		}
		if err := e.rt.ResetSession(ctx, ev.Channel, ev.ChatID); err != nil {
			return fmt.Sprintf("重置会话失败：%v", err)
		}
		return "当前会话已重置，旧会话缓存已清理。"

	case "/status":
		if !isAdmin {
			return "权限不足：/status 仅管理员可用。"
		}
		return e.formatStatusReport(ctx, ev.IsGroup)

	case "/pause":
		if !isAdmin {
			return "权限不足：/pause 仅管理员可用。"
		}
		e.SetPaused(true)
		return "已进入紧急暂停状态：自动外发已停止，渠道游标继续保持。"

	case "/resume":
		if !isAdmin {
			return "权限不足：/resume 仅管理员可用。"
		}
		e.SetPaused(false)
		return "已恢复自动回复运行。"

	default:
		return e.cfgFn().Pipeline.Commands[cmd.Name]
	}
}

func (e *Engine) formatStatusReport(ctx context.Context, group bool) string {
	cfg := e.cfgFn()
	var b strings.Builder
	fmt.Fprintf(&b, "wxagd 状态概览\n")
	fmt.Fprintf(&b, "- 引擎：%s\n", cfg.Runtime.DefaultEngine)
	fmt.Fprintf(&b, "- 紧急暂停：%v\n", e.IsPaused())

	if e.store != nil {
		if sessions, err := e.store.ListChatSessions(ctx); err == nil {
			fmt.Fprintf(&b, "- 活跃会话映射：%d\n", len(sessions))
		}
	}
	if e.channels != nil {
		statuses := e.channels.Statuses()
		if len(statuses) == 0 {
			fmt.Fprintf(&b, "- 渠道：暂无已启用渠道")
		} else {
			fmt.Fprintf(&b, "- 渠道状态：")
			for _, st := range statuses {
				state := "断开"
				if st.Connected {
					state = "在线"
				} else if st.AuthRequired {
					state = "需扫码登录"
				}
				if group {
					fmt.Fprintf(&b, "\n  • %s: %s", st.Channel, state)
				} else {
					fmt.Fprintf(&b, "\n  • %s: %s (%s)", st.Channel, state, st.Detail)
				}
			}
		}
	}
	m := e.Monitor()
	if m.QuotaDisabled {
		b.WriteString("\n- 自动额度熔断已关闭")
	}
	for _, name := range m.Released {
		fmt.Fprintf(&b, "\n- %s 已手动解除本次熔断", name)
	}
	for _, h := range m.Holds {
		name := h.Group
		if name == "" {
			name = "部分模型"
		}
		fmt.Fprintf(&b, "\n- %s 已熔断", name)
	}
	if m.Sampled == 0 {
		b.WriteString("\n- 额度暂不可用")
	} else {
		if m.Stale {
			b.WriteString("\n- 上次额度（已过期）")
		}
		for _, q := range m.Buckets {
			fmt.Fprintf(&b, "\n- %s %s 剩余 %.1f%%", q.Group, q.Window, 100*q.Remaining)

		}
	}
	return strings.TrimSpace(b.String())
}

func (e *Engine) Monitor() runtime.Monitor {
	if m, ok := e.rt.(runtime.Monitored); ok {
		snapshot := m.Monitor()
		snapshot.DefaultBlocked = e.quotaBlocked(e.cfgFn().Runtime.Agy.DefaultModel)
		return snapshot
	}
	return runtime.Monitor{Stale: true}
}

func (e *Engine) QuotaControl() runtime.QuotaControl {
	control, _ := e.rt.(runtime.QuotaControl)
	return control
}

func (e *Engine) RefreshModels(ctx context.Context) error {
	if rt, ok := e.rt.(interface{ RefreshModels(context.Context) error }); ok {
		return rt.RefreshModels(ctx)
	}
	return fmt.Errorf("runtime does not support model refresh")
}

func (e *Engine) deliverControlReply(ctx context.Context, ev channel.InboundEvent, reply string) {
	if e.channels == nil {
		return
	}
	ch, ok := e.channels.Get(ev.Channel)
	if !ok {
		return
	}
	if err := sendText(ctx, ch, mcp.SendTextRequest{
		ChatID: ev.ChatID,
		Text:   reply,
	}); err != nil {
		e.logger.Warn("send local command reply failed", "channel", ev.Channel, "chat_id", ev.ChatID, "error", err)
	}
}
