package pipeline

import (
	"strings"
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
	rt := &stubRuntime{replyFn: func(spec runtime.SessionSpec, _ runtime.PromptInput) (string, error) {
		if spec.Ephemeral {
			return "Backup completed", nil
		}
		return "Follow-up reply", nil
	}}
	e := NewEngine(Options{Config: func() *config.Config { return c }, Store: st, Channels: reg, Runtime: rt})
	defer e.Close()
	target := scheduler.Target{Channel: "native", Account: "acc", Chat: "alice", Owner: "alice"}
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
	// Only the confirmed report should reach the recipient's next private turn.
	c.Admins.NativeIDs = []string{"alice"}
	e.processBatch(ctx, DebouncedBatch{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "alice", Admin: true},
		AccountID:       "acc", ChatID: "alice", Items: []DebouncedItem{{Text: "When?", Kind: channel.KindText}},
	})
	if len(rt.turns) != 2 {
		t.Fatalf("expected one task and one follow-up, got %d turns", len(rt.turns))
	}
	in := rt.turns[1]
	first, cursor := in.HistoryAfter(0)
	if strings.Count(first, "Assistant: Backup completed") != 1 || !strings.Contains(first, "When?") || strings.Contains(first, "remind") {
		t.Fatalf("unexpected follow-up context: %q", first)
	}
	if next, _ := in.HistoryAfter(cursor); strings.Contains(next, "Backup completed") {
		t.Fatalf("duplicate report: %q", next)
	}
}

func TestDispatchScheduledUsesCurrentOwnerPermissions(t *testing.T) {
	ctx := t.Context()
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "acc"
	c.Admins.NativeIDs = []string{"owner"}
	c.Access.DMWhitelist = []string{"owner", "friend"}
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	rt := &stubRuntime{}
	e := NewEngine(Options{Config: func() *config.Config { return c }, Store: st, Channels: reg, Runtime: rt})
	defer e.Close()

	for _, tc := range []struct {
		name      string
		chat      string
		owner     string
		wantAdmin bool
	}{
		{"admin-group", "group@chatroom", "owner", true},
		{"admin-friend", "friend", "owner", true},
		{"admin-self", "owner", "owner", true},
		{"member-self", "friend", "friend", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotAdmin bool
			rt.replyFn = func(spec runtime.SessionSpec, _ runtime.PromptInput) (string, error) {
				if !spec.Ephemeral || spec.Purpose != "scheduled" || spec.ChatID != tc.chat {
					t.Errorf("unexpected scheduled session: ephemeral=%v purpose=%q chat=%q", spec.Ephemeral, spec.Purpose, spec.ChatID)
				}
				gotAdmin = spec.Admin
				policy := runtime.NewPolicyEngine(c.Security, nil)
				for _, tool := range []string{"read_file", "invoke_subagent"} {
					decision := policy.Evaluate(ctx, runtime.PermissionRequest{
						TurnPermissions: spec.TurnPermissions, ChatID: spec.ChatID, Engine: "agy",
						ToolName: tool, Args: map[string]any{"path": "/root/schedules/group_tasks.md"},
					})
					if decision.Allowed != tc.wantAdmin {
						t.Errorf("%s: %+v", tool, decision)
					}
				}
				if spec.IsNativeAdmin() || spec.Audience == nil || spec.Audience.Admin != (tc.chat == "owner") || spec.Audience.Group != strings.HasSuffix(tc.chat, "@chatroom") {
					t.Fatalf("unexpected speaker or audience: %+v %+v", spec.TurnPermissions, spec.Audience)
				}
				if !spec.Valid() {
					t.Fatal("initial binding invalid")
				}
				if tc.wantAdmin {
					previous := c
					updated := *c
					updated.Admins.NativeIDs = nil
					c = &updated
					if spec.Valid() {
						t.Error("binding survived owner revocation")
					}
					c = previous
				}
				return "ok", nil
			}
			now := time.Now()
			target := scheduler.Target{Channel: "native", Account: "acc", Chat: tc.chat, Owner: tc.owner}
			if _, err := st.CreateTask(ctx, target, "check", now.Add(time.Second).Format(time.RFC3339Nano), "", now); err != nil {
				t.Fatal(err)
			}
			task, err := st.ClaimTask(ctx, now.Add(2*time.Second))
			if err != nil || task == nil {
				t.Fatalf("claim task: task=%v err=%v", task, err)
			}
			if err := e.dispatchTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			saved, err := st.TaskByID(ctx, task.ID)
			if err != nil || saved.Status != "completed" {
				t.Fatalf("task status: %+v err=%v", saved, err)
			}
			runs, err := st.TaskRuns(ctx, task.ID)
			if err != nil || len(runs) != 1 || runs[0].Status != "completed" {
				t.Fatalf("task runs: %+v err=%v", runs, err)
			}
			if gotAdmin != tc.wantAdmin {
				t.Fatalf("spec.Admin=%v, want %v", gotAdmin, tc.wantAdmin)
			}
		})
	}
	if sent := ch.Sent(); len(sent) != 4 {
		t.Fatalf("want 4 scheduled messages, got %d", len(sent))
	}
}

type limitedRuntime struct{ stubRuntime }

func (*limitedRuntime) QuotaBlocked(model string) bool { return model == "blocked" }

func TestQuotaSkipsOnlySelectedScheduledModel(t *testing.T) {
	ctx := t.Context()
	c := config.Default()
	c.Channels.Native.Enabled = true
	c.Channels.Native.AccountID = "acc"
	c.Admins.NativeIDs = []string{"alice", "bob"}
	c.Runtime.Agy.DefaultModel = "blocked"
	c.Runtime.Agy.ChatModels = map[string]string{"native:bob": "available"}
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := channel.NewRegistry()
	ch := &stubChannel{name: "native"}
	reg.Register(ch)
	rt := &limitedRuntime{}
	e := NewEngine(Options{Config: func() *config.Config { return c }, Store: st, Channels: reg, Runtime: rt})
	defer e.Close()
	now := time.Now()
	for chat, want := range map[string]string{"alice": "skipped", "bob": "completed"} {
		target := scheduler.Target{Channel: "native", Account: "acc", Chat: chat, Owner: chat}
		if _, err := st.CreateTask(ctx, target, "check", now.Add(time.Second).Format(time.RFC3339Nano), "", now); err != nil {
			t.Fatal(err)
		}
		task, err := st.ClaimTask(ctx, now.Add(2*time.Second))
		if err != nil || task == nil {
			t.Fatal(err)
		}
		if err := e.dispatchTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		saved, err := st.TaskByID(ctx, task.ID)
		if err != nil || saved.Status != want {
			t.Fatal(saved, err)
		}
	}
	if len(rt.Turns()) != 1 || len(ch.Sent()) != 1 {
		t.Fatal("unexpected send or model call")
	}
}
