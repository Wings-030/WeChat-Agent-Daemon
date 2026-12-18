package pipeline

import (
	"context"
	"sync"
)

// chatQueue applies backpressure at ingress. Only the head of a chat's FIFO
// competes for worker slots, so one busy conversation cannot occupy them all.
type chatQueue struct {
	mu                sync.Mutex
	jobs              map[string][]func()
	capacity, workers chan struct{}
	wg                sync.WaitGroup
	closed            bool
}

func newChatQueue(workers int) *chatQueue {
	return &chatQueue{jobs: make(map[string][]func()), capacity: make(chan struct{}, 256), workers: make(chan struct{}, workers)}
}

func (q *chatQueue) submit(ctx context.Context, key string, job func()) {
	select {
	case q.capacity <- struct{}{}:
	case <-ctx.Done():
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		<-q.capacity
		return
	}
	q.jobs[key] = append(q.jobs[key], job)
	if len(q.jobs[key]) == 1 {
		q.wg.Add(1)
		go q.run(key)
	}
}

func (q *chatQueue) run(key string) {
	defer q.wg.Done()
	for {
		q.mu.Lock()
		jobs := q.jobs[key]
		job := jobs[0]
		q.mu.Unlock()
		q.workers <- struct{}{}
		job()
		<-q.workers
		<-q.capacity
		q.mu.Lock()
		jobs = q.jobs[key]
		jobs[0] = nil
		if len(jobs) == 1 {
			delete(q.jobs, key)
			q.mu.Unlock()
			return
		}
		q.jobs[key] = jobs[1:]
		q.mu.Unlock()
	}
}

func (q *chatQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.wg.Wait()
}
