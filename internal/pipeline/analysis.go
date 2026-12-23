package pipeline

import (
	"context"
	"errors"
	"sync"
	"time"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
	"wechat-agent-daemon/internal/usage"
)

type describer interface {
	DescribeSticker(context.Context, string, []byte) (store.Sticker, error)
}

// A single dispatcher leaves jobs waiting until a result is durable. On restart
// only local analysis resumes, never a WeChat mutation.
func (e *Engine) analysisLoop() {
	defer close(e.analysisDone)
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-ticker.C:
		}
		cfg := e.cfgFn()
		if cfg == nil || !cfg.Channels.Native.Enabled || e.IsPaused() || e.slots.busy() {
			continue
		}
		account := cfg.Channels.Native.AccountID
		settings, err := e.store.StickerSettings(e.ctx, account)
		if err != nil || settings.Paused {
			continue
		}
		jobs, err := e.store.AnalysisJobs(e.ctx, account)
		if err != nil || len(jobs) == 0 {
			continue
		}
		ch, _ := e.channels.Get("native")
		adapter, ok := ch.(*native.Adapter)
		if !ok {
			continue
		}
		var wg sync.WaitGroup
		describing := map[string]bool{}
		for _, job := range jobs {
			if job.Kind == "describe" && job.State == "waiting" {
				describing[job.ID] = true
			}
		}
		started := 0
		for _, job := range jobs {
			if job.State != "waiting" || (job.Kind == "embed" && describing[job.ID]) || (job.Kind != "embed" && e.quotaBlocked(settings.Model)) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				e.startAnalysisJob(account, job, settings, cfg, adapter)
			}()
			started++
			if started >= settings.Concurrency {
				break
			}
		}
		wg.Wait()
	}
}

// startAnalysisJob runs one waiting job. A busy chat turn or a settings change
// is not a failure: the job stays waiting and the next tick picks it up again.
func (e *Engine) startAnalysisJob(account string, job store.AnalysisJob, settings store.StickerSettings, cfg *config.Config, adapter *native.Adapter) {
	ctx, cancel := context.WithTimeout(e.ctx, 90*time.Second)
	defer cancel()
	current := func(ctx context.Context) bool {
		p, err := e.store.StickerSettings(ctx, account)
		return err == nil && !p.Paused && p.Model == settings.Model && e.cfgFn() == cfg && !e.IsPaused() && ctx.Err() == nil
	}
	valid := func() bool { return current(ctx) }
	if !valid() || e.slots.busy() {
		return
	}
	ran, success, reason := e.runAnalysis(ctx, account, job, settings, cfg, adapter, current)
	if ran {
		e.finishAnalysis(ctx, account, job, success, current, reason)
	}
}

// runAnalysis executes one job to a conclusion. ran=false means the job was
// skipped without touching its state, so it stays queued for a later tick.
func (e *Engine) runAnalysis(ctx context.Context, account string, job store.AnalysisJob, settings store.StickerSettings, cfg *config.Config, adapter *native.Adapter, current func(context.Context) bool) (ran, ok bool, reason string) {
	items, err := e.store.Saved(ctx, account)
	if err != nil {
		return false, false, ""
	}
	for _, item := range items {
		if item.ID != job.ID || item.Removed {
			continue
		}
		if job.Kind == "embed" {
			c := cfg.Peripherals.Embedding
			if !c.Enabled || item.Description == "" {
				return true, false, "embedding disabled or description missing"
			}
			emb := memory.NewOpenAICompatEmbedder(c.BaseURL, c.APIKey, c.Model, c.Timeout.Std())
			v, err := emb.Embed(ctx, []string{item.EmbeddingText()})
			if err != nil {
				return true, false, "embed: " + store.ErrorClass(err)
			}
			if len(v) != 1 || !current(ctx) {
				return true, false, "embedding superseded"
			}
			if e.store.SaveVector(ctx, account, c.BaseURL+"#"+c.Model, item, v[0]) != nil {
				return true, false, "save vector failed"
			}
			return true, true, ""
		}
		describerRuntime, isDescriber := e.rt.(describer)
		if !isDescriber {
			return true, false, "engine does not support sticker description"
		}
		auth := native.Authority{Entry: "analysis", Actor: "daemon", Account: account, Allowed: native.Media, Valid: func() bool { return current(ctx) }}
		original, err := adapter.Manage(ctx, auth, native.ManagementRequest{Account: account, Action: "sticker_preview", ID: item.ID})
		if err != nil {
			return true, false, "sticker preview: " + err.Error()
		}
		if !current(ctx) {
			return true, false, "analysis superseded"
		}
		found, err := describerRuntime.DescribeSticker(usage.WithTarget(ctx, usage.Target{Channel: "native", Account: account}), settings.Model, original.Image)
		if errors.Is(err, runtime.ErrQuotaExceeded) {
			return false, false, ""
		}
		if err != nil {
			return true, false, "describe: " + err.Error()
		}
		if !current(ctx) {
			return true, false, "analysis superseded"
		}
		if e.store.MergeDescription(ctx, account, item.ID, found) != nil {
			return true, false, "save description failed"
		}
		// AutoAnalyze only gates automatic enqueue on sync. A manually queued
		// description still proceeds to embedding when available.
		if cfg.Peripherals.Embedding.Enabled {
			if err := e.store.QueueAnalysis(ctx, account, "embed", item.ID); err != nil {
				return true, false, "queue embedding failed"
			}
		}
		return true, true, ""
	}
	return true, false, "sticker not found"
}

// A timed-out job cannot use its own context to record failure. Shutdown,
// pauses and configuration changes still leave unfinished work queued.
func (e *Engine) finishAnalysis(jobCtx context.Context, account string, job store.AnalysisJob, success bool, current func(context.Context) bool, reason string) {
	ctx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
	defer cancel()
	if ctx.Err() != nil || !current(ctx) {
		return
	}
	ok := success && jobCtx.Err() == nil
	if !ok && reason == "" {
		reason = "analysis deadline exceeded"
	}
	if err := e.store.FinishAnalysis(ctx, account, job, ok, reason); err != nil && e.ctx.Err() == nil {
		if e.logger != nil {
			e.logger.Warn("could not save sticker analysis status")
		}
		return
	}
	if !ok && e.ctx.Err() == nil && e.logger != nil {
		e.logger.With("component", "sticker").Warn("sticker analysis failed", "kind", job.Kind, "sticker", job.ID, "reason", reason)
	}
}
