package pipeline

import (
	"context"
	"fmt"
	"strings"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/runtime"
)

type parsedCommand struct {
	Name string
	Args string
}

// parseLocalCommand checks whether an inbound event invokes a built-in P0 local command.
// Local commands never call the Agent CLI and consume zero model quota.
func parseLocalCommand(ev channel.InboundEvent) (parsedCommand, bool) {
	text := strings.TrimSpace(ev.Text)
	if text == "" {
		return parsedCommand{}, false
	}

	// In group chats, strip a leading @mention token if present before /command.
	if ev.IsGroup && strings.HasPrefix(text, "@") {
		if idx := strings.IndexAny(text, " \t\u2005\n"); idx > 0 {
			rest := strings.TrimSpace(text[idx+1:])
			if strings.HasPrefix(rest, "/") {
				text = rest
			}
		}
	}

	if !strings.HasPrefix(text, "/") {
		return parsedCommand{}, false
	}

	fields := strings.Fields(text)
	if len(fields) == 0 {
		return parsedCommand{}, false
	}
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case "/reset", "/help", "/status", "/pause", "/resume":
		args := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
		return parsedCommand{Name: cmd, Args: args}, true
	default:
		return parsedCommand{}, false
	}
}

func (e *Engine) executeLocalCommand(ctx context.Context, ev channel.InboundEvent, profile runtime.Profile, cmd parsedCommand) string {
	isAdmin := profile == runtime.ProfileAdminPrivate

	switch cmd.Name {
	case "/help":
		if isAdmin {
			return "可用指令：\n/reset - 重置当前会话并清理旧缓存\n/help - 查看指令说明\n/status - 查看服务健康与双渠道状态（管理员）\n/pause - 暂停自动回复（管理员）\n/resume - 恢复自动回复（管理员）"
		}
		return "可用指令：\n/reset - 重置当前会话并重新开始对话\n/help - 查看指令说明"

	case "/reset":
		if e.rt == nil {
			return "运行时未初始化，无法重置会话。"
		}
		if ctx.Err() != nil || e.IsPaused() || !e.access(e.cfgFn(), ev, profile) {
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
		if ctx.Err() != nil || !e.access(e.cfgFn(), ev, profile) {
			return ""
		}
		if err := e.rt.ResetSession(ctx, ev.Channel, ev.ChatID); err != nil {
			return fmt.Sprintf("重置会话失败：%v", err)
		}
		return "当前会话已重置，旧会话缓存已清理。"

	case "/status":
		if !isAdmin {
			return "权限不足：/status 仅管理员私聊可用。"
		}
		return e.formatStatusReport(ctx)

	case "/pause":
		if !isAdmin {
			return "权限不足：/pause 仅管理员私聊可用。"
		}
		e.SetPaused(true)
		return "已进入紧急暂停状态：自动外发已停止，渠道游标继续保持。"

	case "/resume":
		if !isAdmin {
			return "权限不足：/resume 仅管理员私聊可用。"
		}
		e.SetPaused(false)
		return "已恢复自动回复运行。"

	default:
		return ""
	}
}

func (e *Engine) formatStatusReport(ctx context.Context) string {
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
				fmt.Fprintf(&b, "\n  • %s: %s (%s)", st.Channel, state, st.Detail)
			}
		}
	}
	return strings.TrimSpace(b.String())
}
