package pipeline

import "context"

func (e *Engine) windowReady(ctx context.Context, window string) bool {
	if e.memory == nil {
		return true
	}
	token, err := e.memory.PendingReset(ctx, window)
	return err == nil && token == ""
}

// Called under the pipeline's chat lock, outside RunTurn. An MCP callback
// cannot reset the adapter synchronously because RunTurn owns its session lock.
func (e *Engine) applyForget(ctx context.Context, ch, chat, window string) error {
	if e.store != nil {
		token, err := e.store.RecallReset(ctx, ch, chat)
		if err != nil {
			return err
		}
		if token != "" {
			if err = e.rt.ResetSession(ctx, ch, chat); err != nil {
				return err
			}
			if err = e.store.FinishRecallReset(ctx, ch, chat, token); err != nil {
				return err
			}
		}
	}
	if e.memory == nil {
		return nil
	}
	token, err := e.memory.PendingReset(ctx, window)
	if err != nil || token == "" {
		return err
	}
	if e.store != nil {
		// A zero receipt fences cold history without discarding queued messages.
		if err = e.store.ResetHistory(ctx, ch, chat, 0); err != nil {
			return err
		}
	}
	if err = e.rt.ResetSession(ctx, ch, chat); err != nil {
		return err
	}
	return e.memory.FinishReset(ctx, window, token)
}

func (e *Engine) recallReady(ctx context.Context, ch, chat string) bool {
	if e.store == nil {
		return true
	}
	token, err := e.store.RecallReset(ctx, ch, chat)
	return err == nil && token == ""
}
