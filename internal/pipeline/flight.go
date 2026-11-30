package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/jacaudi/radar/internal/scan"
)

// renderFlightGrace is added to RENDER_QUEUE_TIMEOUT for a render flight's own
// deadline: the queue wait plus the time to download, decode and render.
const renderFlightGrace = 60 * time.Second

// flightFunc is the work of one flight. It runs under the flight's context and
// calls admitted once it holds a worker; from then on the flight is no longer
// cancelled when its last waiter leaves.
type flightFunc func(ctx context.Context, admitted func()) (Response, error)

// flight is one shared render: how many callers wait for it, whether it holds
// a worker, and how to cancel it. All fields are guarded by flights.mu.
type flight struct {
	waiters  int
	admitted bool
	cancel   context.CancelFunc
	work     func() (any, error)
}

// flights is single-flight per key without shared cancellation (design §6.1).
// One mutex covers the key map and every join and leave, so no caller can join
// a flight that its last waiter has just cancelled.
type flights struct {
	mu    sync.Mutex
	group singleflight.Group
	m     map[string]*flight
}

func newFlights() *flights { return &flights{m: make(map[string]*flight)} }

// join adds a waiter to the flight for key, starting it when there is none.
// The flight runs under ctx (the service root context) with its own deadline,
// never a caller's. Every join must be paired with a leave.
func (f *flights) join(ctx context.Context, key string, timeout time.Duration, run flightFunc) (*flight, <-chan singleflight.Result) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.m[key]
	if !ok {
		fctx, cancel := context.WithTimeout(ctx, timeout)
		fl = &flight{cancel: cancel}
		fl.work = func() (any, error) {
			defer f.finish(key, fl)
			return guard(func() (any, error) {
				return run(fctx, func() { f.markAdmitted(fl) })
			})
		}
		f.m[key] = fl
	}
	fl.waiters++
	return fl, f.group.DoChan(key, fl.work)
}

// leave removes one waiter. The last one out cancels a flight that has not
// been admitted and removes it, so a later caller starts a fresh flight rather
// than receive the cancelled one's error. An admitted flight is left to finish
// under its own deadline and fill the cache.
func (f *flights) leave(key string, fl *flight) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl.waiters--
	if fl.waiters > 0 || fl.admitted || f.m[key] != fl {
		return
	}
	fl.cancel()
	f.group.Forget(key)
	delete(f.m, key)
}

// finish ends a flight's bookkeeping when its work returns.
func (f *flights) finish(key string, fl *flight) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m[key] == fl {
		delete(f.m, key)
	}
	fl.cancel()
}

func (f *flights) markAdmitted(fl *flight) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl.admitted = true
}

// ended is the error for a caller whose own context ended before the flight
// did: queue_full while the flight still waited for a worker, internal after.
func (f *flights) ended(fl *flight, cause error) error {
	f.mu.Lock()
	admitted := fl.admitted
	f.mu.Unlock()
	if !admitted {
		return &scan.Error{Code: scan.QueueFull, Detail: "request ended while waiting for a render worker", Err: cause}
	}
	return &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: cause}
}

func (f *flights) has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.m[key]
	return ok
}

func (f *flights) waiters(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fl, ok := f.m[key]; ok {
		return fl.waiters
	}
	return 0
}

func (f *flights) size() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.m)
}

// deadlineDetail is the envelope detail for a request or flight that ran out
// of time.
const deadlineDetail = "request deadline exceeded"

// envelope maps a bare context error (a flight's own deadline or shutdown) to
// the internal envelope; a typed error passes through untouched.
func envelope(err error) error {
	if se, ok := errors.AsType[*scan.Error](err); ok && se != nil {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: err}
	}
	return err
}

// guard runs a flight's work and turns a panic into an internal error. The
// singleflight group would re-raise a panic in a fresh goroutine and take the
// process down; the detail is fixed so the panic value never reaches a client.
func guard(fn func() (any, error)) (v any, err error) {
	defer func() {
		if r := recover(); r != nil {
			v, err = nil, &scan.Error{Code: scan.Internal, Detail: "internal error", Err: fmt.Errorf("panic in flight: %v", r)}
		}
	}()
	return fn()
}
