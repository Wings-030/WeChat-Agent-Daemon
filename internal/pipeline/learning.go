package pipeline

import (
	"context"
	"errors"
	"strings"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

type classifier interface {
	SelectFacts(context.Context, []string) (map[int]string, error)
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
			if e.IsPaused() || e.slots.busy() {
				continue
			}
			ctx, cancel := context.WithTimeout(e.ctx, 90*time.Second)
			interval := time.Duration(e.cfgFn().Pipeline.IdleReview)
			last := e.lastActivity.Load()
			idle := interval > 0 && time.Since(time.UnixMilli(last)) >= interval && e.lastActivity.CompareAndSwap(last, time.Now().UnixMilli())
			err := e.learn(ctx, c, idle, cooldown)
			if idle && err == nil && !e.IsPaused() {
				err = e.memory.ArchiveDuplicates(ctx)
			}
			cancel()
			if err != nil {
				e.logger.Warn("background memory consolidation deferred")
			}
		}
	}
}
func (e *Engine) learn(ctx context.Context, c classifier, idle bool, cooldown map[string]time.Time) (err error) {
	cfg := e.cfgFn()
	dm, g := cfg.Pipeline.MemoryDMRounds, cfg.Pipeline.MemoryGroupMessages
	if dm <= 0 {
		dm = 10
	}
	if g <= 0 {
		g = 50
	}
	if idle {
		dm, g = 1, 1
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
	batch, err := e.store.LearningBatch(ctx, dm, g, skip...)
	if err != nil || len(batch) == 0 {
		return err
	}
	// The single learning loop owns this map. Pending samples stay durable.
	defer func() {
		if err != nil && !errors.Is(err, context.Canceled) && !e.IsPaused() && e.cfgFn() == cfg {
			cooldown[batch[0].Window] = time.Now().Add(10 * time.Minute)
		}
	}()
	valid := func(r store.Sample) (memory.Audience, bool) {
		group := strings.HasSuffix(r.Chat, "@chatroom")
		ev := channel.InboundEvent{Channel: r.Channel, AccountID: r.Account, ChatID: r.Chat, SenderID: r.Sender, IsGroup: group}
		p := runtime.DetermineProfile(cfg.Admins, r.Channel, r.Sender, group)
		a := audience(cfg, r.Channel, r.Account, r.Chat, r.Sender, group, p)
		a.Source = r.Message
		a.Text = r.Body
		recalled, err := e.store.IsRecalled(ctx, r.Channel, r.Chat, r.Message)
		return a, err == nil && !recalled && a.Person != "" && e.access(cfg, ev, p) && !e.IsPaused() && e.cfgFn() == cfg
	}
	texts := make([]string, len(batch))
	eligible := false
	for i, r := range batch {
		blocked, err := e.memory.BlockedSource(ctx, r.Window, r.Message)
		if err != nil {
			return err
		}
		if blocked || strings.HasPrefix(strings.TrimSpace(r.Body), "更正为：") {
			if err := e.store.CompleteSample(ctx, r.ID); err != nil {
				return err
			}
			continue
		}
		if _, ok := valid(r); ok {
			eligible = true
			texts[i] = learningText(r)
		}
	}
	var choices map[int]string
	if eligible {
		if !e.slots.acquire(ctx) {
			return ctx.Err()
		}
		choices, err = c.SelectFacts(ctx, texts)
		e.slots.release()
		if err != nil {
			return err
		}
	}
	if e.IsPaused() || e.cfgFn() != cfg {
		return context.Canceled
	}
	for i, r := range batch {
		kind := choices[i]
		if a, ok := valid(r); ok && texts[i] != "" && (kind == "person" || kind == "event") {
			if _, err := e.memory.Record(ctx, a, r.Body, kind, "", 0.7); err != nil && !errors.Is(err, memory.ErrScopeForbidden) && !errors.Is(err, memory.ErrPendingConfirmation) {
				return err
			}
		}
		if err := e.store.CompleteSample(ctx, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// learningText presents each sample to the classifier with both sides of the
// exchange, so derived facts can rely on the full context.
func learningText(r store.Sample) string {
	if strings.HasSuffix(r.Chat, "@chatroom") {
		return "群友说: " + r.Body
	}
	if r.Reply != "" {
		return "对方说: " + r.Body + "\n我回复: " + r.Reply
	}
	return "对方说: " + r.Body
}
