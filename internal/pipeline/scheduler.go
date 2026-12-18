package pipeline

import (
	"context"
	"strings"
	"time"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
)

func (e *Engine) taskAllowed(c *config.Config, t scheduler.Target) bool {
	ev := channel.InboundEvent{Channel: t.Channel, AccountID: t.Account, ChatID: t.Chat, SenderID: t.Owner, IsGroup: strings.HasSuffix(t.Chat, "@chatroom")}
	return !e.IsPaused() && mcp.ScheduleAllowed(c, t) && e.access(c, ev, runtime.Profile(t.Profile))
}
func (e *Engine) dispatchTask(ctx context.Context, now time.Time) error {
	if e.IsPaused() {
		return nil
	}
	t, err := e.store.ClaimTask(ctx, now)
	if err != nil || t == nil {
		return err
	}
	status := "denied"
	if e.taskAllowed(e.cfgFn(), t.Target) {
		turn, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		result, err := e.TriggerProactive(turn, ProactiveRequest{Channel: t.Channel, ChatID: t.Chat, Prompt: t.Prompt, scheduled: &t.Target})
		status = "unconfirmed"
		if err == nil {
			status = "completed"
			if result.Skipped {
				status = "skipped"
			}
		}
	}
	return e.store.FinishTask(ctx, t.ID, status)
}
func (e *Engine) RunSchedules(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := e.dispatchTask(ctx, time.Now()); err != nil && ctx.Err() == nil {
				e.logger.Warn("schedule checkpoint failed")
			}
		}
	}
}
