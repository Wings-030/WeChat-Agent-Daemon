// Package usage defines runtime-independent accounting. Nil counts are unknown.
package usage

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

type Counts struct {
	Input  *int64 `json:"inputTokens"`
	Output *int64 `json:"outputTokens"`
	Read   *int64 `json:"cachedReadTokens"`
	Write  *int64 `json:"cachedWriteTokens"`
	Total  *int64 `json:"totalTokens"`
}

// Valid bounds external counters before summation.
func (c Counts) Valid() bool {
	for _, n := range []*int64{c.Input, c.Output, c.Read, c.Write, c.Total} {
		if n != nil && (*n < 0 || *n > 1<<42) {
			return false
		}
	}
	return true
}

// KnownInput returns a denominator only for disjoint, fully reported counters.
func (c Counts) KnownInput() *int64 {
	if c.Input == nil || c.Read == nil || c.Write == nil {
		return nil
	}
	n := *c.Input + *c.Read + *c.Write
	if c.Total != nil && c.Output != nil && *c.Total != n+*c.Output {
		return nil
	}
	return &n
}

type Target struct {
	Channel, Account, Chat, ChatType, Task string
}

// Background operations have no SessionSpec. Propagate only attribution,
// never the chat text or the sender's authorization.
type targetKey struct{}

func WithTarget(ctx context.Context, t Target) context.Context {
	return context.WithValue(ctx, targetKey{}, t)
}
func TargetFrom(ctx context.Context) Target { t, _ := ctx.Value(targetKey{}).(Target); return t }

type Step struct {
	Index int64
	Model string
	Counts
}
type Cursor struct {
	Offset, LastStep int64
	Generation       string
}
type Turn struct {
	ID, Trace, Engine, Model, Purpose, Session, Mode, Status string
	Target
	Started, Finished, Elapsed, Tools int64
	Reused                            bool
	Counts
	Reported, StepTotal *int64
	Source, Quality     string
	Steps               []Step
	Cursor              *Cursor `json:"-"`
}

type Sink interface{ Record(Turn) }
type Writer interface {
	SaveUsage(context.Context, []Turn) error
}

// Recorder never blocks model execution on database I/O. Close drains accepted
// records up to a deadline; a slow store cannot indefinitely delay shutdown.
type Recorder struct {
	mu     sync.Mutex
	closed bool
	queue  chan Turn
	done   chan struct{}
	writer Writer
	log    *slog.Logger
	cancel context.CancelFunc
}

func NewRecorder(w Writer, log *slog.Logger) *Recorder {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Recorder{queue: make(chan Turn, 256), done: make(chan struct{}), writer: w, log: log, cancel: cancel}
	go r.run(ctx)
	return r
}

func (r *Recorder) Record(t Turn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	select {
	case r.queue <- t:
	default:
		r.log.Warn("usage queue full", "trace", t.Trace)
	}
}

func (r *Recorder) Close() {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.queue)
	}
	r.mu.Unlock()
	defer r.cancel()
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
		r.log.Warn("usage drain timed out")
	}
}

func (r *Recorder) run(ctx context.Context) {
	defer close(r.done)
	for t := range r.queue {
		if ctx.Err() != nil {
			return
		}
		batch := []Turn{t}
		for range min(len(r.queue), 15) {
			batch = append(batch, <-r.queue)
		}
		if err := r.writer.SaveUsage(ctx, batch); err != nil {
			// Retry separately so one malformed row doesn't discard its neighbours.
			for _, one := range batch {
				if ctx.Err() != nil {
					return
				}
				if err := r.writer.SaveUsage(ctx, []Turn{one}); err != nil {
					r.log.Warn("usage persistence failed", "trace", one.Trace)
				}
			}
		}
	}
}
