package pipeline

import (
	"context"
	"testing"
	"time"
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
	e.finishAnalysis(expired, "a", job, false, func(context.Context) bool { return false })
	check("waiting")
	e.finishAnalysis(expired, "a", job, false, func(c context.Context) bool { return c.Err() == nil })
	check("failed")
	if err = db.SyncSaved(ctx, "a", []store.Sticker{{ID: "x"}}); err != nil {
		t.Fatal(err)
	}
	check("failed")
	if err = db.QueueAnalysis(ctx, "a", "retry", ""); err != nil {
		t.Fatal(err)
	}
	check("waiting")
}
