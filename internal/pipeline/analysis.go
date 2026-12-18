package pipeline

import (
	"context"
	"sync"
	"time"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/store"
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
		started := 0
		for _, job := range jobs {
			if job.State != "waiting" {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(e.ctx, 90*time.Second)
				defer cancel()
				valid := func() bool {
					p, err := e.store.StickerSettings(ctx, account)
					return err == nil && !p.Paused && p.Model == settings.Model && e.cfgFn() == cfg && !e.IsPaused() && ctx.Err() == nil
				}
				if !valid() || e.slots.busy() {
					return
				}
				success := false
				defer func() {
					if valid() {
						_ = e.store.FinishAnalysis(ctx, account, job, success)
					}
				}()
				items, err := e.store.Saved(ctx, account)
				if err != nil {
					return
				}
				for _, item := range items {
					if item.ID != job.ID || item.Removed {
						continue
					}
					if job.Kind == "embed" {
						c := cfg.Peripherals.Embedding
						if !c.Enabled || item.Description == "" {
							return
						}
						emb := memory.NewOpenAICompatEmbedder(c.BaseURL, c.APIKey, c.Model, c.Timeout.Std())
						v, err := emb.Embed(ctx, []string{item.Description})
						if err == nil && len(v) == 1 && valid() {
							success = e.store.SaveVector(ctx, account, c.BaseURL+"#"+c.Model, item, v[0]) == nil
						}
						return
					}
					if item.Description != "" {
						success = true
						return
					}
					runtime, ok := e.rt.(describer)
					if !ok {
						return
					}
					auth := native.Authority{Entry: "analysis", Actor: "daemon", Account: account, Allowed: native.Media, Valid: valid}
					original, err := adapter.Manage(ctx, auth, native.ManagementRequest{Account: account, Action: "sticker_preview", ID: item.ID})
					if err != nil || !valid() {
						return
					}
					found, err := runtime.DescribeSticker(ctx, settings.Model, original.Image)
					if err == nil && valid() {
						success = e.store.MergeDescription(ctx, account, item.ID, found) == nil
						// AutoAnalyze only gates automatic enqueue on sync. A manually
						// queued description still proceeds to embedding when available.
						if success && cfg.Peripherals.Embedding.Enabled {
							_ = e.store.QueueAnalysis(ctx, account, "embed", item.ID)
						}
					}
					return
				}
			}()
			started++
			if started >= settings.Concurrency {
				break
			}
		}
		wg.Wait()
	}
}
