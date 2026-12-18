package main

import (
	"context"
	"testing"

	"wechat-agent-daemon/internal/pipeline"
)

func TestBuildPreviewEnvSeedsAllSubsystems(t *testing.T) {
	ctx := context.Background()
	env, err := buildPreviewEnv(ctx, "127.0.0.1:0", "preview-admin-token")
	if err != nil {
		t.Fatalf("buildPreviewEnv failed: %v", err)
	}
	defer env.Close()

	// Sessions, logs, audits, tasks, pending samples.
	sessions, err := env.Store.ListChatSessions(ctx)
	if err != nil || len(sessions) != len(previewChats())+1 {
		t.Fatalf("expected seeded sessions, got %d err=%v", len(sessions), err)
	}
	for _, cs := range sessions {
		history, err := env.Store.ListRecentChatLogs(ctx, cs.Channel, cs.ChatID, 100)
		if err != nil || len(history) < 2 {
			t.Fatalf("missing history %s %v", cs.ChatID, err)
		}
		for _, msg := range history {
			if msg.AccountID == "" || msg.MessageID == "" || msg.Direction != "incoming" && msg.Direction != "outgoing" {
				t.Fatalf("invalid message %+v", msg)
			}
		}
	}
	logs, err := env.Store.ListRecentChatLogs(ctx, "native", previewNativeOwner, 20)
	if err != nil || len(logs) < 4 {
		t.Fatalf("expected seeded admin chat logs, got %d err=%v", len(logs), err)
	}
	denied, err := env.Store.ListAuditLogs(ctx, 20, "denied")
	if err != nil || len(denied) < 3 {
		t.Fatalf("expected seeded denied audits, got %d err=%v", len(denied), err)
	}
	tasks, err := env.Store.TaskPage(ctx, 0)
	if err != nil || len(tasks) < 12 {
		t.Fatalf("expected seeded tasks, got %d err=%v", len(tasks), err)
	}
	pending, err := env.Store.PendingLearning(ctx)
	if err != nil || pending < 4 {
		t.Fatalf("expected pending learning samples, got %d err=%v", pending, err)
	}

	// Memory center (verified owner, global + L1 + L4 + version chain).
	owner := pipeline.VerifiedOwner(env.CfgMgr.Get())
	if owner == "" {
		t.Fatal("expected verified dual-channel owner in preview config")
	}
	center, err := env.Memory.Inspect(ctx, owner, "", 0)
	if err != nil || !center.Bound || len(center.Entries) < 7 {
		t.Fatalf("expected seeded memory center entries, got bound=%v count=%d err=%v", center.Bound, len(center.Entries), err)
	}

	// Monitor models & quotas.
	mon := env.Runtime.Monitor()
	if mon.Stale || len(mon.Buckets) < 4 || len(mon.ModelOptions) < 15 {
		t.Fatalf("expected rich monitor data, got stale=%v buckets=%d models=%d", mon.Stale, len(mon.Buckets), len(mon.ModelOptions))
	}

	// Media sandbox cleanup report and snapshot backups.
	if env.Sandbox.LastCleanup().Removed < 2 {
		t.Fatalf("expected sandbox cleanup report, got %+v", env.Sandbox.LastCleanup())
	}
	items, err := env.Backups.List()
	if err != nil || len(items) < 1 {
		t.Fatalf("expected seeded backup snapshot, got %d err=%v", len(items), err)
	}
}
