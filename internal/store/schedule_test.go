package store

import (
	"testing"
	"time"
	"wechat-agent-daemon/internal/scheduler"
)

func TestScheduleRestart(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/state.db"
	open := func() *Store {
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	a := scheduler.Target{Channel: "native", Account: "bot", Chat: "a", Owner: "a", Profile: "admin_private"}
	now := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	one, err := s.CreateTask(ctx, a, "once", now.Add(time.Minute).Format(time.RFC3339), "", now)
	if err != nil {
		t.Fatal(err)
	}
	cron, err := s.CreateTask(ctx, a, "daily", "", "30 8 * * *", now)
	if err != nil || cron.Next != now.Add(30*time.Minute).UnixMilli() {
		t.Fatal(cron, err)
	}
	if _, err = s.CreateTask(ctx, a, "bad", "", "61 * * * *", now); err == nil {
		t.Fatal("bad cron")
	}
	b := a
	b.Owner = "b"
	if s.DeleteTask(ctx, b, one.ID) == nil {
		t.Fatal("foreign delete")
	}
	s.Close()
	s = open()
	defer s.Close()
	if task, err := s.ClaimTask(ctx, now.Add(49*time.Hour), a); err != nil || task != nil {
		t.Fatal("busy chat claimed", task, err)
	}
	for _, id := range []string{one.ID, cron.ID, ""} {
		task, err := s.ClaimTask(ctx, now.Add(49*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if id == "" && task != nil || id != "" && (task == nil || task.ID != id) {
			t.Fatal(task)
		}
	}
	list, err := s.Tasks(ctx, a)
	if err != nil || len(list) != 2 || list[0].Next != now.Add(72*time.Hour+30*time.Minute).UnixMilli() || list[1].Next != 0 {
		t.Fatal(list, err)
	}
}

func TestManageTask(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	task, err := s.CreateTask(ctx, scheduler.Target{}, "check", "", "0 * * * *", now)
	if err != nil {
		t.Fatal(err)
	}
	action := func(name string) {
		if err := s.ManageTask(ctx, task.ID, name); err != nil {
			t.Fatal(err)
		}
	}
	action("pause")
	if x, err := s.ClaimTask(ctx, now.Add(2*time.Hour)); err != nil || x != nil {
		t.Fatal(x, err)
	}
	action("resume")
	action("run")
	if x, err := s.ClaimTask(ctx, now); err != nil || x == nil {
		t.Fatal(err)
	}
	if err = s.FinishTask(ctx, task.ID, "completed"); err != nil {
		t.Fatal(err)
	}
	if runs, err := s.TaskRuns(ctx, task.ID); err != nil || len(runs) != 1 || runs[0].Status != "completed" {
		t.Fatal(runs, err)
	}
	action("delete")
	if s.TaskExists(ctx, task.ID) {
		t.Fatal("deleted task exists")
	}
}

func TestRunOnceEarly(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 1, 4, 23, 30, 0, 0, time.UTC)
	task, err := s.CreateTask(ctx, scheduler.Target{}, "check", "2026-01-05T09:15:00+08:00", "", now)
	if err != nil || task.Next != now.Add(105*time.Minute).UnixMilli() {
		t.Fatal(task, err)
	}
	if err = s.ManageTask(ctx, task.ID, "run"); err != nil {
		t.Fatal(err)
	}
	if err = s.ManageTask(ctx, task.ID, "run"); err == nil {
		t.Fatal("duplicate trigger")
	}
	if x, err := s.ClaimTask(ctx, now); err != nil || x == nil {
		t.Fatal(x, err)
	}
	if x, err := s.ClaimTask(ctx, time.UnixMilli(task.Next)); err != nil || x != nil {
		t.Fatal(x, err)
	}
}
