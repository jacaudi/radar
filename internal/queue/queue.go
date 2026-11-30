package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/jacaudi/radar/internal/scan"
)

// Queue admits renders: an admitted count capped at workers+depth rejects at
// once when full, then a worker semaphore of workers bounds concurrency, waited on
// for at most the timeout, as in renderqueue.py:46-69 and 114-137.
type Queue struct {
	timeout  time.Duration
	capacity int
	workers  *semaphore.Weighted // running work

	mu             sync.Mutex
	admitted       int
	busy           int
	saturatedSince time.Time // zero while not saturated
	unsatSince     time.Time // zero while saturated
}

// New returns a queue of the given worker count, waiting depth and
// worker-wait timeout. All three must be positive (renderqueue.py:48-53).
func New(workers, depth int, timeout time.Duration) (*Queue, error) {
	if workers < 1 {
		return nil, errors.New("queue: workers must be >= 1")
	}
	if depth < 1 {
		return nil, errors.New("queue: depth must be >= 1")
	}
	if timeout <= 0 {
		return nil, fmt.Errorf("queue: timeout must be > 0, got %v", timeout)
	}
	capacity := workers + depth // renderqueue.py:61
	return &Queue{
		timeout:    timeout,
		capacity:   capacity,
		workers:    semaphore.NewWeighted(int64(workers)),
		unsatSince: time.Now(), // renderqueue.py:72
	}, nil
}

// Capacity is workers+depth, the most work that can be admitted at once.
func (q *Queue) Capacity() int { return q.capacity }

// Depth is the admitted work not yet released, running or waiting.
func (q *Queue) Depth() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.admitted
}

// Busy is the number of workers currently held.
func (q *Queue) Busy() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.busy
}

// SaturatedSince is when the queue became full; ok is false when it is not.
func (q *Queue) SaturatedSince() (since time.Time, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.saturatedSince, !q.saturatedSince.IsZero()
}

// UnsaturatedSince is when the queue stopped being full; ok is false while it
// is full.
func (q *Queue) UnsaturatedSince() (since time.Time, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.unsatSince, !q.unsatSince.IsZero()
}

// Admit takes a capacity slot at once or fails with queue_full, then waits up
// to the timeout for a worker. The returned release is idempotent and must be
// called when the render ends; it gives back the worker and the slot.
func (q *Queue) Admit(ctx context.Context) (release func(), err error) {
	if !q.admit(false) {
		return nil, &scan.Error{Code: scan.QueueFull, Detail: "render queue is saturated"}
	}

	waitCtx, cancel := context.WithTimeout(ctx, q.timeout)
	defer cancel()
	if err := q.workers.Acquire(waitCtx, 1); err != nil {
		q.onRelease()
		if ctx.Err() != nil {
			return nil, &scan.Error{Code: scan.QueueFull, Detail: "request ended while waiting for a render worker", Err: err}
		}
		return nil, &scan.Error{Code: scan.QueueFull, Detail: "no render worker became available in time", Err: err}
	}
	q.onBusy()
	return q.releaser(), nil
}

// AdmitIdle admits one pre-render only when nothing at all is admitted, and
// holds one worker, so on-demand renders keep workers-1 workers and capacity-1
// slots (design §6.11). The decision is made on the admitted counter under the
// queue's mutex, so a concurrent Admit is never rejected merely because an idle
// admission is being decided.
func (q *Queue) AdmitIdle() (release func(), ok bool) {
	if !q.admit(true) {
		return nil, false
	}
	// Nothing else was admitted and release returns the worker before the
	// count, so every worker is free and this does not fail; a concurrent
	// Admit that already holds a worker is the only way it could, and then
	// the admission is undone.
	if !q.workers.TryAcquire(1) {
		q.onRelease()
		return nil, false
	}
	q.onBusy()
	return q.releaser(), true
}

// releaser returns the idempotent release for an admission and its worker.
func (q *Queue) releaser() func() {
	return sync.OnceFunc(func() {
		q.onIdle()
		q.workers.Release(1) // before the count: nothing admitted implies every worker free
		q.onRelease()
	})
}

// admit counts an admission and marks saturation when it reaches capacity
// (renderqueue.py:156-161). It refuses when the queue is full or, for an idle
// admission, when anything at all is admitted.
func (q *Queue) admit(idle bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if idle && q.admitted != 0 || q.admitted >= q.capacity {
		return false
	}
	q.admitted++
	if q.admitted >= q.capacity && q.saturatedSince.IsZero() {
		q.saturatedSince = time.Now()
		q.unsatSince = time.Time{}
	}
	return true
}

// onRelease uncounts an admission and marks the queue unsaturated when it
// drops below capacity (renderqueue.py:163-168).
func (q *Queue) onRelease() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.admitted--
	if q.admitted < q.capacity && q.unsatSince.IsZero() {
		q.unsatSince = time.Now()
		q.saturatedSince = time.Time{}
	}
}

func (q *Queue) onBusy() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.busy++
}

func (q *Queue) onIdle() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.busy--
}
