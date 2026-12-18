package mcp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
)

func scheduleTools() []toolDefinition {
	return []toolDefinition{
		{"schedule_create", "Create a reminder in this chat. Specify exactly one of at or cron.", objectSchema(map[string]any{"prompt": stringProp("Reminder instructions"), "at": stringProp("RFC3339 timestamp with offset"), "cron": stringProp("Five-field cron in server local time")}, []string{"prompt"})},
		{"schedule_list", "List your reminders in this chat. Next is Unix milliseconds.", objectSchema(map[string]any{}, nil)},
		{"schedule_delete", "Cancel your reminder in this chat.", objectSchema(map[string]any{"id": stringProp("Task ID")}, []string{"id"})},
	}
}
func ScheduleAllowed(c *config.Config, t scheduler.Target) bool {
	if t.Owner == "" || t.Chat == "" || t.Account == "" || t.Owner == "webui_admin" {
		return false
	}
	group := strings.HasSuffix(t.Chat, "@chatroom")
	if !group && t.Owner != t.Chat {
		return false
	}
	profile := runtime.DetermineProfile(c.Admins, t.Channel, t.Owner, group)
	if string(profile) != t.Profile {
		return false
	}
	if t.Channel == "weixinoc" {
		return c.Channels.WeixinOC.Enabled && c.Channels.WeixinOC.BotID == t.Account && profile == runtime.ProfileAdminPrivate
	}
	return t.Channel == "native" && c.Channels.Native.Enabled && c.Channels.Native.AccountID == t.Account && (profile == runtime.ProfileAdminPrivate || slices.Contains(c.Security.ScheduleChats, t.Chat))
}
func (s *Server) scheduleTarget(b SessionBinding) (scheduler.Target, bool) {
	if s.config == nil || s.state == nil || !b.Capabilities.SendText {
		return scheduler.Target{}, false
	}
	c := s.config()
	a := c.Channels.Native.AccountID
	if b.Channel == "weixinoc" {
		a = c.Channels.WeixinOC.BotID
	}
	t := scheduler.Target{Channel: b.Channel, Account: a, Chat: b.ChatID, Owner: b.SenderID, Profile: string(b.Profile)}
	return t, ScheduleAllowed(c, t)
}
func (s *Server) callSchedule(ctx context.Context, b SessionBinding, tool string, args map[string]any) (any, string, error) {
	target, ok := s.scheduleTarget(b)
	if !ok {
		return nil, "permission_denied", errors.New("schedule denied")
	}
	switch tool {
	case "schedule_list":
		tasks, err := s.state.Tasks(ctx, target)
		return tasks, "schedule_error", err
	case "schedule_delete":
		err := s.state.DeleteTask(ctx, target, strArg(args, "id"))
		return map[string]bool{"deleted": err == nil}, "not_found", err
	default:
		text := strings.TrimSpace(strArg(args, "prompt"))
		if text == "" || len(text) > 4096 || !memory.SafeInput(text) || len(args) != 2 {
			return nil, "invalid_arguments", errors.New("invalid reminder")
		}
		task, err := s.state.CreateTask(ctx, target, text, strArg(args, "at"), strArg(args, "cron"), time.Now())
		return task, "invalid_arguments", err
	}
}
