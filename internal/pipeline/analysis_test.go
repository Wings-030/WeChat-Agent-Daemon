package pipeline

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/store"
)

func TestAnalysisTimeoutRequiresManualRetry(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := Engine{ctx: ctx, store: db}
	if err = db.SyncSaved(ctx, "a", []store.Sticker{{ID: "x"}}); err != nil {
		t.Fatal(err)
	}
	check := func(state string) store.AnalysisJob {
		t.Helper()
		jobs, err := db.AnalysisJobs(ctx, "a")
		if err != nil || len(jobs) != 1 || jobs[0].State != state {
			t.Fatal(jobs, err)
		}
		return jobs[0]
	}
	if err = db.QueueAnalysis(ctx, "a", "describe", ""); err != nil {
		t.Fatal(err)
	}
	job := check("waiting")
	expired, cancel := context.WithTimeout(ctx, -time.Second)
	defer cancel()
	e.finishAnalysis(expired, "a", job, false, func(context.Context) bool { return false }, "preview failed")
	check("waiting")
	e.finishAnalysis(expired, "a", job, false, func(c context.Context) bool { return c.Err() == nil }, "preview failed")
	failed := check("failed")
	if failed.Reason != "preview failed" {
		t.Fatal(failed)
	}
	if err = db.SyncSaved(ctx, "a", []store.Sticker{{ID: "x"}}); err != nil {
		t.Fatal(err)
	}
	check("failed")
	if err = db.QueueAnalysis(ctx, "a", "retry", ""); err != nil {
		t.Fatal(err)
	}
	check("waiting")
}

func TestAnalysisSkipsWhileChatBusy(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.SyncSaved(ctx, "a", []store.Sticker{{ID: "x", Description: "desc"}}); err != nil {
		t.Fatal(err)
	}
	if err = db.MergeDescription(ctx, "a", "x", store.Sticker{Description: "desc"}, false); err != nil {
		t.Fatal(err)
	}
	if err = db.QueueAnalysis(ctx, "a", "embed", "x"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	e := &Engine{ctx: ctx, store: db, slots: newTurnLimit(1), cfgFn: func() *config.Config { return cfg }, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	settings, err := db.StickerSettings(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if !e.slots.acquire(ctx) {
		t.Fatal("acquire slot")
	}
	jobs, err := db.AnalysisJobs(ctx, "a")
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	e.startAnalysisJob("a", jobs[0], settings, cfg, nil)
	e.slots.release()
	jobs, err = db.AnalysisJobs(ctx, "a")
	if err != nil || len(jobs) != 1 || jobs[0].State != "waiting" {
		t.Fatalf("busy chat must leave the job waiting: %+v %v", jobs, err)
	}
}

func TestAnalysisFailureRecordsReason(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.SyncSaved(ctx, "a", []store.Sticker{{ID: "x", Description: "desc"}}); err != nil {
		t.Fatal(err)
	}
	if err = db.MergeDescription(ctx, "a", "x", store.Sticker{Description: "desc"}, false); err != nil {
		t.Fatal(err)
	}
	if err = db.QueueAnalysis(ctx, "a", "embed", "x"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Peripherals.Embedding.Enabled = false
	e := &Engine{ctx: ctx, store: db, slots: newTurnLimit(1), cfgFn: func() *config.Config { return cfg }, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	settings, err := db.StickerSettings(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := db.AnalysisJobs(ctx, "a")
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	e.startAnalysisJob("a", jobs[0], settings, cfg, nil)
	jobs, err = db.AnalysisJobs(ctx, "a")
	if err != nil || len(jobs) != 1 || jobs[0].State != "failed" || !strings.Contains(jobs[0].Reason, "embedding disabled") {
		t.Fatalf("failure reason not recorded: %+v %v", jobs, err)
	}
}
