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
	tools := []toolDefinition{}
	for _, op := range []string{"create", "list", "delete", "edit", "pause", "resume", "history"} {
		props := map[string]any{"chat": stringProp("Optional authorized target ID for Native private admins only. Repeat for subsequent management.")}
		req := []string{}
		if op != "list" && op != "create" {
			props["id"] = stringProp("Task ID")
			req = append(req, "id")
		}
		if op == "create" || op == "edit" {
			props["prompt"] = stringProp("Instructions for recipient")
			props["at"] = stringProp("Future RFC3339 time with offset")
			props["cron"] = stringProp("Five fields, server local time, starts at next match")
		}
		if op == "create" {
			req = append(req, "prompt")
		}
		tools = append(tools, toolDefinition{"schedule_" + op, op + " your reminders in this chat. Create needs at or cron. Omitted edit fields preserved. Next is Unix milliseconds. Clarify ambiguous requests first.", objectSchema(props, req)})
	}
	return tools
}

// ScheduleAllowed decides whether a task target is authorized. The
// administrator ID (the task owner) may schedule any chat on the native
// channel; everyone else is limited to their own conversation.
func ScheduleAllowed(c *config.Config, t scheduler.Target) bool {
	if t.Owner == "" || t.Chat == "" || t.Account == "" || t.Owner == "webui_admin" {
		return false
	}
	admin := runtime.Profile(t.Profile) == runtime.ProfileAdmin
	if t.Channel == "weixinoc" {
		return admin && c.Channels.WeixinOC.Enabled && c.Channels.WeixinOC.BotID == t.Account
	}
	if t.Channel != "native" || !c.Channels.Native.Enabled || c.Channels.Native.AccountID != t.Account {
		return false
	}
	if admin {
		return true
	}
	group := strings.HasSuffix(t.Chat, "@chatroom")
	if group || t.Owner != t.Chat {
		return false
	}
	return c.Access.DMMode == "open" || (c.Access.DMMode == "whitelist" && slices.Contains(c.Access.DMWhitelist, t.Chat))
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
	if chat := strings.TrimSpace(strArg(args, "chat")); chat != "" && chat != target.Chat {
		if b.Channel != "native" || b.Profile != runtime.ProfileAdmin {
			return nil, "permission_denied", errors.New("cannot change chat")
		}
		target.Chat = chat
		if !ScheduleAllowed(s.config(), target) {
			return nil, "permission_denied", errors.New("target not authorized")
		}
	}
	id := strArg(args, "id")
	switch tool {
	case "schedule_edit", "schedule_pause", "schedule_resume", "schedule_history":
		t, err := s.state.TaskByID(ctx, id)
		if err != nil || t.Target != target {
			return nil, "not_found", errors.New("no such reminder")
		}
		if tool == "schedule_history" {
			runs, e := s.state.TaskRuns(ctx, id)
			return runs, "schedule_error", e
		}
		if tool == "schedule_edit" {
			text := strings.TrimSpace(strArg(args, "prompt"))
			if text != "" && (len(text) > 4096 || !memory.SafeInput(text)) {
				return nil, "invalid_arguments", errors.New("invalid instructions")
			}
			t, err = s.state.EditTask(ctx, t, text, strArg(args, "at"), strArg(args, "cron"), time.Now())
			return t, "schedule_error", err
		}
		if err = s.state.ManageTask(ctx, id, strings.TrimPrefix(tool, "schedule_")); err != nil {
			return nil, "schedule_error", err
		}
		t, err = s.state.TaskByID(ctx, id)
		return t, "schedule_error", err
	case "schedule_list":
		tasks, err := s.state.Tasks(ctx, target)
		return tasks, "schedule_error", err
	case "schedule_delete":
		err := s.state.DeleteTask(ctx, target, strArg(args, "id"))
		return map[string]bool{"deleted": err == nil}, "not_found", err
	default:
		text := strings.TrimSpace(strArg(args, "prompt"))
		if text == "" || len(text) > 4096 || !memory.SafeInput(text) {
			return nil, "invalid_arguments", errors.New("invalid reminder")
		}
		task, err := s.state.CreateTaskFrom(ctx, target, text, strArg(args, "at"), strArg(args, "cron"), time.Now(), "wechat")
		return task, "invalid_arguments", err
	}
}
