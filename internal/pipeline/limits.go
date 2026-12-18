package pipeline

import (
	"context"
	"sync"
)

type turnLimit struct {
	mu            sync.Mutex
	limit, active int
	changed       chan struct{}
}

func newTurnLimit(n int) *turnLimit { return &turnLimit{limit: n, changed: make(chan struct{})} }
func (l *turnLimit) signal()        { close(l.changed); l.changed = make(chan struct{}) }
func (e *Engine) SetConcurrency(n int) {
	l := e.slots
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = max(n, 1)
	l.signal()
}
func (l *turnLimit) acquire(ctx context.Context) bool {
	for ctx.Err() == nil {
		l.mu.Lock()
		if l.active < l.limit {
			l.active++
			l.mu.Unlock()
			return true
		}
		changed := l.changed
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
	return false
}
func (l *turnLimit) release()   { l.mu.Lock(); defer l.mu.Unlock(); l.active--; l.signal() }
func (l *turnLimit) busy() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.active != 0 }
