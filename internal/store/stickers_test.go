package store

import "testing"

func TestSavedIsolationAndPolicy(t *testing.T) {
	ctx := t.Context()
	s, e := Open(ctx, ":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.SyncSaved(ctx, "a", []Sticker{{ID: "one"}}); e != nil {
		t.Fatal(e)
	}
	if e = s.SyncSaved(ctx, "a", []Sticker{{ID: "bad"}, {ID: "bad"}}); e == nil {
		t.Fatal("partial snapshot")
	}
	items, e := s.Saved(ctx, "a")
	if e != nil || len(items) != 1 || items[0].Removed {
		t.Fatal(items, e)
	}
	items, e = s.Saved(ctx, "b")
	if e != nil || len(items) != 0 {
		t.Fatal(items, e)
	}
	enabled := false
	if e = s.SaveStickerPolicy(ctx, "a", "", StickerPolicy{Enabled: &enabled, Mode: "random"}); e != nil {
		t.Fatal(e)
	}
	if e = s.SaveStickerPolicy(ctx, "a", "g", StickerPolicy{Mode: "category"}); e != nil {
		t.Fatal(e)
	}
	effective, local, e := s.StickerPolicy(ctx, "a", "g")
	if e != nil || local.Enabled != nil || *effective.Enabled || effective.Mode != "category" {
		t.Fatal(effective, local, e)
	}
}

func TestAutoAnalyzeOnlyNewSaved(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	settings, err := s.StickerSettings(ctx, "a")
	check(err)
	settings.AutoAnalyze = true
	check(s.SetStickerSettings(ctx, "a", settings))
	old := []Sticker{{ID: "old"}}
	check(s.SyncSaved(ctx, "a", old))
	check(s.SyncSaved(ctx, "a", old))
	check(s.SyncSaved(ctx, "b", []Sticker{}))
	check(s.SetStickerSettings(ctx, "b", settings))
	check(s.SyncSaved(ctx, "c", old))
	check(s.SetStickerSettings(ctx, "c", settings))
	for _, a := range []string{"a", "b", "c"} {
		items := []Sticker{{ID: "new"}}
		if a != "b" {
			items = append(items, old...)
		}
		check(s.SyncSaved(ctx, a, items))
		check(s.SyncSaved(ctx, a, items))
		jobs, err := s.AnalysisJobs(ctx, a)
		check(err)
		if len(jobs) != 1 || jobs[0].ID != "new" {
			t.Fatal(a, jobs)
		}
	}
	check(s.QueueAnalysis(ctx, "a", "describe", ""))
	jobs, err := s.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 2 {
		t.Fatal(jobs)
	}
	check(s.FinishAnalysis(ctx, "a", jobs[0], false, "embedding disabled"))
	check(s.QueueAnalysis(ctx, "a", "describe", ""))
	jobs, err = s.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 2 || jobs[0].State != "failed" {
		t.Fatal(jobs)
	}
	if jobs[0].Reason != "embedding disabled" {
		t.Fatal(jobs)
	}
	check(s.QueueAnalysis(ctx, "a", "retry", ""))
	jobs, err = s.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 2 || jobs[0].State != "waiting" {
		t.Fatal(jobs)
	}
}

func TestStickerRefreshKeepsManualChanges(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(db.SyncSaved(ctx, "a", []Sticker{{ID: "x"}}))
	check(db.MergeDescription(ctx, "a", "x", Sticker{Description: "old", Category: "Anime"}, false))
	items, err := db.Saved(ctx, "a")
	check(err)
	if items[0].Category != "其他" {
		t.Fatal(items)
	}
	items[0].Category = "开心"
	check(db.Annotate(ctx, "a", items))
	check(db.QueueAnalysis(ctx, "a", "refresh", "x"))
	jobs, err := db.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 1 || jobs[0].Kind != "describe" {
		t.Fatal(jobs)
	}
	check(db.FinishAnalysis(ctx, "a", jobs[0], false, "failed"))
	check(db.QueueAnalysis(ctx, "a", "refresh", "x"))
	check(db.MergeDescription(ctx, "a", "x", Sticker{Description: "新图", Category: "搞怪"}, false))
	item, err := db.SavedSticker(ctx, "a", "x")
	check(err)
	if item.Description != "新图" || item.Category != "开心" {
		t.Fatal(item)
	}
	item.Category = "random label"
	if db.Annotate(ctx, "a", []Sticker{item}) == nil {
		t.Fatal("arbitrary label")
	}
}

func TestStickerVectorFollowsEdits(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	x := Sticker{ID: "x", Weight: 1, Description: "cat", Emotion: "joy"}
	check(db.SyncSaved(ctx, "a", []Sticker{x}))
	check(db.Annotate(ctx, "a", []Sticker{x}))
	check(db.SaveVector(ctx, "a", "model", x, []float32{1}))
	old := x
	x.Emotion = "sad"
	check(db.EditStickers(ctx, "a", []Sticker{x}, StickerEdit{Reindex: true}))
	jobs, err := db.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 1 || jobs[0].Kind != "embed" {
		t.Fatal(jobs)
	}
	if db.SaveVector(ctx, "a", "model", old, []float32{1}) == nil {
		t.Fatal("stale vector accepted")
	}
	vectors, err := db.StickerVectors(ctx, "a", "model", []Sticker{x})
	check(err)
	if len(vectors) != 0 {
		t.Fatal(vectors)
	}
	x.Tags = "kitten"
	check(db.EditStickers(ctx, "a", []Sticker{x}, StickerEdit{Reindex: true}))
	check(db.FinishAnalysis(ctx, "a", jobs[0], true, ""))
	jobs, err = db.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 1 || jobs[0].State != "waiting" {
		t.Fatal(jobs)
	}
}

func TestStickerUsageSurvivesRecentPruning(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for range 102 {
		if err = db.RecordSticker(ctx, "a", "chat", "x"); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := db.StickerTotals(ctx, "a")
	if err != nil || stats["x"].Sends != 102 || stats["x"].LastUsed <= 0 {
		t.Fatal(stats, err)
	}
	stats, err = db.StickerTotals(ctx, "b")
	if err != nil || len(stats) != 0 {
		t.Fatal(stats, err)
	}
}

func TestReaddedStickerReindexesWithoutDescribing(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	p, err := db.StickerSettings(ctx, "a")
	check(err)
	p.AutoAnalyze = true
	check(db.SetStickerSettings(ctx, "a", p))
	items := []Sticker{{ID: "x", Description: "hello", Weight: 1}}
	check(db.SyncSaved(ctx, "a", items))
	check(db.Annotate(ctx, "a", items))
	check(db.SyncSaved(ctx, "a", []Sticker{}))
	check(db.SyncSaved(ctx, "a", items))
	jobs, err := db.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 1 || jobs[0].Kind != "embed" {
		t.Fatal(jobs)
	}
}

func TestLegacyVectorsAndBatchCategories(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := Open(ctx, ":memory:")
	check(err)
	defer db.Close()
	items := []Sticker{{ID: "x", Weight: 7, Disabled: true, Description: "old"}, {ID: "y", Weight: 1, Description: "second"}}
	check(db.SyncSaved(ctx, "a", items))
	check(db.Annotate(ctx, "a", items))
	_, err = db.db.ExecContext(ctx, "INSERT INTO sticker_vectors(account,id,model,digest,dimensions,vector) VALUES('a','x','model',?,1,'[1]')", stickerDigest("old"))
	check(err)
	current, err := db.StickerVectors(ctx, "a", "model", items)
	check(err)
	all, legacy, err := db.SearchVectors(ctx, "a", "model", items)
	check(err)
	if len(current) != 0 || len(all["x"]) != 1 || !legacy["x"] {
		t.Fatal(current, all, legacy)
	}
	check(db.EditStickers(ctx, "a", []Sticker{{ID: "x", Category: "开心"}, {ID: "y", Category: "开心"}}, StickerEdit{CategoryOnly: true, Reindex: true}))
	jobs, err := db.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 2 {
		t.Fatal(jobs)
	}
	check(db.FinishAnalysis(ctx, "a", jobs[0], false, "timeout"))
	check(db.MergeDescription(ctx, "a", "x", Sticker{Category: "悲伤", Description: "new"}, true))
	jobs, err = db.AnalysisJobs(ctx, "a")
	check(err)
	if len(jobs) != 2 || jobs[1].ID != "x" || jobs[1].State != "waiting" {
		t.Fatal(jobs)
	}
	x, err := db.SavedSticker(ctx, "a", "x")
	check(err)
	if x.Category != "开心" || x.Description != "old" || !x.Disabled || x.Weight != 7 {
		t.Fatal(x)
	}
}
