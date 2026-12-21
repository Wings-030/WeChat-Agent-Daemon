package pipeline

import (
	"context"
	"strings"
	"sync"
	"time"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

func (e *Engine) taskAllowed(c *config.Config, t scheduler.Target) bool {
	ev := channel.InboundEvent{Channel: t.Channel, AccountID: t.Account, ChatID: t.Chat, SenderID: t.Chat, IsGroup: strings.HasSuffix(t.Chat, "@chatroom")}
	admin := runtime.IsAdmin(c.Admins, ev.Channel, ev.ChatID, ev.IsGroup)
	return !e.IsPaused() && mcp.ScheduleAllowed(c, t) && e.access(c, ev, admin)
}
func (e *Engine) dispatchTask(ctx context.Context, t *scheduler.Task) error {
	status := "denied"
	cfg := e.cfgFn()
	if e.taskAllowed(cfg, t.Target) {
		if e.quotaBlocked(cfg.Runtime.Agy.ModelFor(t.Channel, t.Chat)) {
			e.store.RecordIncident(store.Incident{Feature: "scheduled", Model: cfg.Runtime.Agy.ModelFor(t.Channel, t.Chat), Category: "quota", Stage: "quota_check", Reason: "quota_paused", Source: "wxagd", Outcome: "not_sent"})
			return e.store.FinishTask(ctx, t.ID, "skipped")
		}
		turn, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		result, err := e.TriggerProactive(turn, ProactiveRequest{Channel: t.Channel, ChatID: t.Chat, Prompt: t.Prompt, scheduled: t})
		status = "unconfirmed"
		if err == nil {
			status = "completed"
			if result.Skipped {
				status = "skipped"
			}
		}
	}
	if status == "denied" {
		e.store.RecordIncident(store.Incident{Feature: "scheduled", Category: "permission", Stage: "prepare", Reason: "task_denied", Source: "wxagd", Outcome: "not_sent"})
	}
	return e.store.FinishTask(ctx, t.ID, status)
}
func (e *Engine) RunSchedules(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	limit := 32
	done := make(chan scheduler.Target, limit)
	active := make(map[scheduler.Target]bool)
	var jobs sync.WaitGroup
	defer jobs.Wait()
	for {
		for ctx.Err() == nil && !e.IsPaused() && len(active) < min(limit, e.cfgFn().Runtime.GlobalConcurrency) {
			busy := make([]scheduler.Target, 0, len(active))
			for target := range active {
				busy = append(busy, target)
			}
			task, err := e.store.ClaimTask(ctx, time.Now(), busy...)
			if err != nil || task == nil {
				if err != nil && ctx.Err() == nil {
					e.logger.Warn("schedule claim failed")
				}
				break
			}
			active[task.Target] = true
			jobs.Go(func() {
				defer func() { done <- task.Target }()
				if err := e.dispatchTask(ctx, task); err != nil && ctx.Err() == nil {
					e.logger.Warn("schedule checkpoint failed")
				}
			})
		}
		select {
		case <-ctx.Done():
			return
		case target := <-done:
			delete(active, target)
		case <-tick.C:
		}
	}
}
