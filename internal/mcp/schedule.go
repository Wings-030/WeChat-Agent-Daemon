package mcp

import (
	"context"
	"errors"
	"strings"
	"time"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
)

func scheduleTools() []toolDefinition {
	tools := []toolDefinition{}
	for _, op := range []string{"create", "list", "delete", "edit", "pause", "resume", "history"} {
		props := map[string]any{"chat": stringProp()}
		req := []string{}
		if op != "list" && op != "create" {
			props["id"] = stringProp()
			req = append(req, "id")
		}
		if op == "create" || op == "edit" {
			props["prompt"] = stringProp()
			props["at"] = stringProp()
			props["cron"] = stringProp()
		}
		if op == "create" {
			req = append(req, "prompt")
		}
		tools = append(tools, defineTool("schedule_"+op, props, req))
	}
	return tools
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
	t := scheduler.Target{Channel: b.Channel, Account: a, Chat: b.ChatID, Owner: b.SenderID}
	return t, runtime.ScheduleAllowed(c, t)
}
func (s *Server) callSchedule(ctx context.Context, b SessionBinding, tool string, args map[string]any) (any, string, error) {
	target, ok := s.scheduleTarget(b)
	if !ok {
		return nil, "permission_denied", errors.New("schedule denied")
	}
	if chat := strings.TrimSpace(strArg(args, "chat")); chat != "" && chat != target.Chat {
		if b.Channel != "native" || !b.Admin {
			return nil, "permission_denied", errors.New("cannot change chat")
		}
		target.Chat = chat
		if !runtime.ScheduleAllowed(s.config(), target) {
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
