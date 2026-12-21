package pipeline

import (
	"context"
	"errors"
	"strings"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

type classifier interface {
	SelectFacts(context.Context, []string) ([]runtime.MemoryFact, error)
}

func (e *Engine) sample(ctx context.Context, ev channel.InboundEvent, reply string) {
	if ev.Kind == channel.KindSticker || e.memory == nil || e.store == nil || ev.MessageID == "" || ev.SenderID == "" || ev.Text == "" || !memory.SafeInput(ev.Text) || len(ev.Text) > 4096 {
		return
	}
	if len(reply) > 4096 || !memory.SafeInput(reply) {
		reply = ""
	}
	if _, ok := e.rt.(classifier); !ok {
		return
	}
	r := store.Sample{Window: memory.Window(ev.Channel, ev.AccountID, ev.ChatID), Channel: ev.Channel, Account: ev.AccountID, Chat: ev.ChatID, Sender: ev.SenderID, Message: ev.MessageID, Body: ev.Text, Reply: reply}
	if err := e.store.EnqueueSample(ctx, r); err != nil {
		e.logger.Warn("queue memory sample", "error", err)
	}
}
func (e *Engine) learnLoop(c classifier) {
	defer close(e.learnDone)
	cooldown := make(map[string]time.Time)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-ticker.C:
			if e.IsPaused() || e.slots.busy() || e.quotaBlocked(e.cfgFn().Runtime.Agy.DefaultModel) {
				continue
			}
			ctx, cancel := context.WithTimeout(e.ctx, 90*time.Second)
			interval := time.Duration(e.cfgFn().Pipeline.IdleReview)
			last := e.lastActivity.Load()
			idle := interval > 0 && time.Since(time.UnixMilli(last)) >= interval
			worked, err := e.learn(ctx, c, idle, cooldown)
			if idle && !worked && len(cooldown) == 0 && err == nil && !e.IsPaused() && e.lastActivity.Load() == last {
				err = e.memory.ArchiveDuplicates(ctx)
				if err == nil {
					e.lastActivity.CompareAndSwap(last, time.Now().UnixMilli())
				}
			}
			cancel()
			if err != nil {
				e.logger.With("component", "learning").Warn("background memory consolidation deferred", "class", store.ErrorClass(err))
			}
		}
	}
}
func (e *Engine) learn(ctx context.Context, c classifier, partial bool, cooldown map[string]time.Time) (worked bool, err error) {
	cfg := e.cfgFn()
	dm, g := cfg.Pipeline.MemoryDMRounds, cfg.Pipeline.MemoryGroupMessages
	if dm <= 0 {
		dm = 10
	}
	if g <= 0 {
		g = 50
	}
	now := time.Now()
	var skip []string
	for window, until := range cooldown {
		if now.Before(until) {
			skip = append(skip, window)
		} else {
			delete(cooldown, window)
		}
	}
	batch, err := e.store.LearningBatch(ctx, dm, g, partial, skip...)
	if err != nil || len(batch) == 0 {
		return false, err
	}
	err = e.learnBatch(ctx, c, cfg, batch, cooldown)
	return true, err
}

func (e *Engine) learnBatch(ctx context.Context, c classifier, cfg *config.Config, batch []store.Sample, cooldown map[string]time.Time) (err error) {
	// The single learning loop owns this map. Pending samples stay durable.
	defer func() {
		if err != nil && !errors.Is(err, runtime.ErrQuotaExceeded) && !errors.Is(err, context.Canceled) && !e.IsPaused() && e.cfgFn() == cfg {
			cooldown[batch[0].Window] = time.Now().Add(10 * time.Minute)
		}
	}()
	valid := func(r store.Sample) (memory.Audience, bool) {
		group := strings.HasSuffix(r.Chat, "@chatroom")
		ev := channel.InboundEvent{Channel: r.Channel, AccountID: r.Account, ChatID: r.Chat, SenderID: r.Sender, IsGroup: group}
		admin := runtime.IsAdmin(cfg.Admins, r.Channel, r.Sender, group)
		a := audience(cfg, r.Channel, r.Account, r.Chat, r.Sender, group, admin)
		a.Source = r.Message
		a.Text = r.Body
		recalled, err := e.store.IsRecalled(ctx, r.Channel, r.Chat, r.Message)
		return a, err == nil && !recalled && a.Person != "" && e.access(cfg, ev, admin) && !e.IsPaused() && e.cfgFn() == cfg
	}
	texts := make([]string, len(batch))
	eligible := false
	for i, r := range batch {
		blocked, err := e.memory.BlockedSource(ctx, r.Window, r.Message)
		if err != nil {
			return err
		}
		if blocked || strings.HasPrefix(strings.TrimSpace(r.Body), prompt.CorrectionPrefix) {
			if err := e.store.CompleteSample(ctx, r.ID); err != nil {
				return err
			}
			continue
		}
		if _, ok := valid(r); ok {
			eligible = true
			texts[i] = prompt.LearningSample(strings.HasSuffix(r.Chat, "@chatroom"), r.Body, r.Reply)
		}
	}
	var facts []runtime.MemoryFact
	if eligible {
		if !e.slots.acquire(ctx) {
			return ctx.Err()
		}
		facts, err = c.SelectFacts(ctx, texts)
		e.slots.release()
		if err != nil {
			return err
		}
	}
	if e.IsPaused() || e.cfgFn() != cfg {
		return context.Canceled
	}
	for _, fact := range facts {
		e.recordFact(ctx, batch, valid, fact)
	}
	for _, r := range batch {
		if err := e.store.CompleteSample(ctx, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// recordFact stores one classifier proposal. Only indices inside this batch
// are accepted as sources; privacy level, audience and scope are recomputed by
// the memory store from the real speakers and original messages.
func (e *Engine) recordFact(ctx context.Context, batch []store.Sample, valid func(store.Sample) (memory.Audience, bool), fact runtime.MemoryFact) {
	indexes := fact.Sources
	if len(indexes) == 0 {
		indexes = []int{fact.Index}
	}
	if len(indexes) == 0 || len(indexes) > 16 {
		return
	}
	var primary memory.Audience
	refs := make([]memory.FactSource, 0, len(indexes))
	for i, idx := range indexes {
		if idx < 0 || idx >= len(batch) {
			return
		}
		r := batch[idx]
		a, ok := valid(r)
		if !ok {
			return
		}
		if i == 0 {
			primary = a
		}
		refs = append(refs, memory.FactSource{MessageID: r.Message, Text: r.Body, Person: a.Person})
	}
	content := strings.TrimSpace(fact.Content)
	if content == "" || strings.TrimSpace(fact.Kind) == "" {
		return
	}
	proposal := memory.Fact{
		Kind:       strings.TrimSpace(fact.Kind),
		Content:    content,
		Other:      strings.TrimSpace(fact.Other),
		Importance: fact.Importance,
		Confidence: fact.Confidence,
	}
	if _, err := e.memory.RecordFact(ctx, primary, proposal, refs); err != nil && !errors.Is(err, memory.ErrScopeForbidden) && !errors.Is(err, memory.ErrPendingConfirmation) {
		if e.logger != nil {
			e.logger.Warn("record memory fact", "error", err)
		}
	}
}
