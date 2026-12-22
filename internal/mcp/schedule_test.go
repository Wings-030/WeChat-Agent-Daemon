package mcp

import (
	"testing"
	"time"
	"wechat-agent-daemon/internal/config"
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
	c.Admins.NativeIDs = []string{"owner"}
	s := NewServer(ServerOptions{State: db, Config: func() *config.Config { return c }})
	// A non-admin group member cannot manage schedules.
	member := SessionBinding{Channel: "native", ChatID: "g@chatroom", SenderID: "u", Admin: false, Capabilities: DefaultP0Capabilities()}
	if s.isToolPermitted(member, "schedule_create") {
		t.Fatal("non-admin group access")
	}
	// The administrator ID may target a group from the private chat.
	admin := SessionBinding{Channel: "native", ChatID: "owner", SenderID: "owner", Admin: true, Capabilities: DefaultP0Capabilities()}
	if !s.isToolPermitted(admin, "schedule_create") {
		t.Fatal("admin schedule tools missing")
	}
	out, _, err := s.callSchedule(ctx, admin, "schedule_create", map[string]any{"chat": "g@chatroom", "cron": "0 9 * * *", "prompt": "meeting"})
	if err != nil {
		t.Fatal(err)
	}
	task := out.(scheduler.Task)
	if task.Chat != "g@chatroom" || task.Owner != "owner" {
		t.Fatal(task)
	}
	// The administrator ID has the same schedule powers when speaking in a group.
	adminGroup := SessionBinding{Channel: "native", ChatID: "g@chatroom", SenderID: "owner", Admin: true, Capabilities: DefaultP0Capabilities()}
	if !s.isToolPermitted(adminGroup, "schedule_list") {
		t.Fatal("admin group should manage schedules")
	}
	if _, _, err = s.callSchedule(ctx, member, "schedule_delete", map[string]any{"id": task.ID}); err == nil {
		t.Fatal("foreign deletion")
	}
	if _, _, err = s.callSchedule(ctx, admin, "schedule_delete", map[string]any{"chat": "g@chatroom", "id": task.ID}); err != nil {
		t.Fatal(err)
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
	s := NewServer(ServerOptions{State: db, Config: func() *config.Config { return c }})
	b := SessionBinding{Channel: "native", ChatID: "owner", SenderID: "owner", Admin: true, Capabilities: DefaultP0Capabilities()}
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
	if created.Owner != "owner" || created.Source != "wechat" {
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
}

func TestScheduleAllowedForCurrentOwner(t *testing.T) {
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "acct"
	c.Admins.NativeIDs = []string{"owner"}
	c.Access.DMMode = "whitelist"
	c.Access.DMWhitelist = []string{"friend"}
	c.Channels.WeixinOC.Enabled = true
	c.Channels.WeixinOC.BotID = "bot"
	c.Admins.WeixinOCIDs = []string{"oc-owner"}
	for _, tc := range []struct {
		channel, account, owner, chat string
		want                          bool
	}{
		{"native", "acct", "owner", "g@chatroom", true},
		{"native", "acct", "friend", "g@chatroom", false},
		{"native", "acct", "friend", "friend", true},
		{"native", "acct", "stranger", "stranger", false},
		{"native", "acct", "stranger", "friend", false},
		{"native", "acct", "webui_admin", "friend", false},
		{"weixinoc", "bot", "oc-owner", "oc-owner", true},
		{"weixinoc", "bot", "other", "oc-owner", false},
	} {
		target := scheduler.Target{Channel: tc.channel, Account: tc.account, Owner: tc.owner, Chat: tc.chat}
		if ScheduleAllowed(c, target) != tc.want {
			t.Errorf("unexpected permission for %+v", target)
		}
	}
	c.Admins.NativeIDs = nil
	if ScheduleAllowed(c, scheduler.Target{Channel: "native", Account: "acct", Owner: "owner", Chat: "g@chatroom"}) {
		t.Fatal("revoked owner still allowed")
	}
}
