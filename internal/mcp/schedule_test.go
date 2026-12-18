package mcp

import (
	"testing"
	"time"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

func TestScheduleToolsScope(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "account"
	s := NewServer(ServerOptions{State: db, Config: func() *config.Config { return c }})
	b := SessionBinding{Channel: "native", ChatID: "g@chatroom", SenderID: "u", Profile: runtime.ProfileChatPublic, Capabilities: DefaultP0Capabilities()}
	if s.isToolPermitted(b, "schedule_create") {
		t.Fatal("implicit group access")
	}
	c.Security.ScheduleChats = []string{b.ChatID}
	if !s.isToolPermitted(b, "schedule_create") {
		t.Fatal("missing grant")
	}
	out, _, err := s.callSchedule(ctx, b, "schedule_create", map[string]any{"cron": "0 9 * * *", "prompt": "meeting"})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(scheduler.Task).ID
	other := b
	other.SenderID = "v"
	if _, _, err = s.callSchedule(ctx, other, "schedule_delete", map[string]any{"id": id}); err == nil {
		t.Fatal("foreign deletion")
	}
	if _, _, err = s.callSchedule(ctx, b, "schedule_delete", map[string]any{"id": id}); err != nil {
		t.Fatal(err)
	}
	c.Security.ScheduleChats = nil
	if s.isToolPermitted(b, "schedule_list") {
		t.Fatal("grant survived revocation")
	}
}

func TestAdminScheduleAcrossEntrypoints(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "acct"
	c.Admins.NativeIDs = []string{"owner"}
	c.Access.DMMode = "open"
	c.Security.ScheduleChats = []string{"friend"}
	s := NewServer(ServerOptions{State: db, Config: func() *config.Config { return c }})
	b := SessionBinding{Channel: "native", ChatID: "owner", SenderID: "owner", Profile: runtime.ProfileAdminPrivate, Capabilities: DefaultP0Capabilities()}
	args := map[string]any{"chat": "friend", "prompt": "运动", "cron": "0 19 * * 1,3,5"}
	call := func(op string) any {
		t.Helper()
		result, _, err := s.callSchedule(ctx, b, "schedule_"+op, args)
		if err != nil {
			t.Fatal(op, err)
		}
		return result
	}
	created := call("create").(scheduler.Task)
	if created.Owner != "owner" || created.Profile != string(runtime.ProfileChatPublic) || created.Source != "wechat" {
		t.Fatal(created)
	}
	edited, err := db.EditTask(ctx, created, "运动", "", "0 20 * * 1,3", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	args = map[string]any{"chat": "friend", "id": edited.ID}
	tasks := call("list").([]scheduler.Task)
	if len(tasks) != 1 || tasks[0].Cron != edited.Cron {
		t.Fatal(tasks)
	}
	call("pause")
	if task, err := db.ClaimTask(ctx, time.UnixMilli(edited.Next)); err != nil || task != nil {
		t.Fatal(task, err)
	}
	call("resume")
	if task, err := db.ClaimTask(ctx, time.UnixMilli(edited.Next)); err != nil || task == nil || task.ID != edited.ID {
		t.Fatal(task, err)
	}
	if err = db.FinishTask(ctx, edited.ID, "completed"); err != nil {
		t.Fatal(err)
	}
	runs := call("history").([]store.TaskRun)
	if len(runs) != 1 || runs[0].Status != "completed" {
		t.Fatal(runs)
	}
	call("delete")
	web, err := db.CreateTaskFrom(ctx, created.Target, "运动", "", "15 9 * * *", time.Now(), "web")
	if err != nil {
		t.Fatal(err)
	}
	args["id"] = web.ID
	args["prompt"] = "运动更新"
	if updated := call("edit").(scheduler.Task); updated.Source != "web" || updated.Cron != web.Cron || updated.Prompt != "运动更新" {
		t.Fatal(updated)
	}
	c.Security.ScheduleChats = nil
	if _, _, err = s.callSchedule(ctx, b, "schedule_delete", args); err == nil {
		t.Fatal("revocation ignored")
	}
}
