package pipeline

import (
	"testing"
	"time"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

func TestDispatchScheduled(t *testing.T) {
	ctx := t.Context()
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "acc"
	c.Admins.NativeIDs = []string{"alice"}
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	e := NewEngine(Options{Config: func() *config.Config { return c }, Store: st, Channels: reg, Runtime: &stubRuntime{}})
	defer e.Close()
	target := scheduler.Target{Channel: "native", Account: "acc", Chat: "alice", Owner: "alice", Profile: string(runtime.ProfileAdminPrivate)}
	now := time.Now()
	for i := 1; i <= 3; i++ {
		if _, err = st.CreateTask(ctx, target, "remind", now.Add(time.Second).Format(time.RFC3339Nano), "", now); err != nil {
			t.Fatal(err)
		}
		task, err := st.ClaimTask(ctx, now.Add(2*time.Second))
		if err != nil || task == nil {
			t.Fatal(err)
		}
		if i == 2 {
			if err = st.DeleteTask(ctx, target, task.ID); err != nil {
				t.Fatal(err)
			}
		}
		if i == 3 {
			c.Admins.NativeIDs = nil
		}
		if err = e.dispatchTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if len(ch.Sent()) != 1 {
			t.Fatal(ch.Sent())
		}
	}
}
