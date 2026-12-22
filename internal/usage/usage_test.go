package usage

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

type blockedStore struct{ entered, release chan struct{} }

func (s blockedStore) SaveUsage(ctx context.Context, _ []Turn) error {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func TestRecorderBackpressure(t *testing.T) {
	store := blockedStore{make(chan struct{}, 1), make(chan struct{})}
	r := NewRecorder(store, slog.New(slog.DiscardHandler))
	r.Record(Turn{})
	<-store.entered
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range cap(r.queue) + 1 {
			r.Record(Turn{})
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("queue blocked producer")
	}
	close(store.release)
	r.Close()
	r.Record(Turn{})
}

func TestUsageBounds(t *testing.T) {
	c := Counts{Input: new(int64(10)), Output: new(int64(5)), Read: new(int64(8)), Write: new(int64(0)), Total: new(int64(15))}
	if !c.Valid() || c.KnownInput() != nil {
		t.Fatal("inclusive cache counted twice")
	}
	c.Output = new(int64(-1))
	if c.Valid() {
		t.Fatal("negative count accepted")
	}
}
