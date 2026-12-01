package queue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// eventually polls an observable state instead of sleeping a guessed interval.
func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !cond() {
		t.Fatal("queue never reached the awaited state")
	}
}

func mustNew(t *testing.T, workers, depth int, timeout time.Duration) *Queue {
	t.Helper()
	q, err := New(workers, depth, timeout)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return q
}

func mustAdmit(t *testing.T, q *Queue) func() {
	t.Helper()
	release, err := q.Admit(t.Context())
	if err != nil {
		t.Fatalf("Admit: %v", err)
	}
	return release
}

func queueFull(t *testing.T, err error) *scan.Error {
	t.Helper()
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.QueueFull {
		t.Fatalf("err = %v, want a queue_full scan.Error", err)
	}
	return se
}

func TestConcurrencyNeverExceedsWorkers(t *testing.T) {
	q := mustNew(t, 2, 8, 5*time.Second)
	first := []func(){mustAdmit(t, q), mustAdmit(t, q)}

	var wg sync.WaitGroup
	releases := make(chan func(), 4)
	for range 4 {
		wg.Go(func() {
			release, err := q.Admit(t.Context())
			if err != nil {
				t.Errorf("Admit: %v", err)
				return
			}
			releases <- release
		})
	}
	eventually(t, func() bool { return q.Depth() == 6 })
	if got := q.Busy(); got != 2 {
		t.Fatalf("Busy = %d with 6 admitted, want 2", got)
	}
	for _, r := range first {
		r()
	}
	for range 4 {
		(<-releases)()
	}
	wg.Wait()
	if q.Depth() != 0 || q.Busy() != 0 {
		t.Fatalf("Depth=%d Busy=%d after all released", q.Depth(), q.Busy())
	}
}

func TestFullQueueRejectsImmediately(t *testing.T) {
	q := mustNew(t, 1, 1, 30*time.Second) // capacity 2; a long timeout proves no wait
	if q.Capacity() != 2 {
		t.Fatalf("Capacity = %d, want 2", q.Capacity())
	}
	r1 := mustAdmit(t, q)
	defer r1()
	waiting := make(chan func(), 1)
	go func() {
		release, err := q.Admit(t.Context())
		if err != nil {
			t.Errorf("Admit: %v", err)
			close(waiting)
			return
		}
		waiting <- release
	}()
	eventually(t, func() bool { return q.Depth() == q.Capacity() })

	began := time.Now()
	_, err := q.Admit(t.Context())
	se := queueFull(t, err)
	if se.Detail != "render queue is saturated" {
		t.Fatalf("detail = %q", se.Detail)
	}
	if elapsed := time.Since(began); elapsed > 500*time.Millisecond {
		t.Fatalf("rejection took %v, must be immediate", elapsed)
	}
	r1()
	(<-waiting)()
}

func TestAdmittedButNoWorkerTimesOut(t *testing.T) {
	q := mustNew(t, 1, 4, 100*time.Millisecond)
	r1 := mustAdmit(t, q)
	defer r1()

	began := time.Now()
	_, err := q.Admit(t.Context())
	se := queueFull(t, err)
	if se.Detail != "no render worker became available in time" {
		t.Fatalf("detail = %q", se.Detail)
	}
	if elapsed := time.Since(began); elapsed < 80*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("timed out after %v, want about 100ms", elapsed)
	}
}

func TestSaturationMarksStartUnsaturated(t *testing.T) {
	q := mustNew(t, 2, 4, time.Second)
	if _, ok := q.SaturatedSince(); ok {
		t.Fatal("SaturatedSince set on a new queue")
	}
	if _, ok := q.UnsaturatedSince(); !ok {
		t.Fatal("UnsaturatedSince not set on a new queue")
	}
}

func TestSaturationMarksFlip(t *testing.T) {
	q := mustNew(t, 1, 1, 5*time.Second)
	r1 := mustAdmit(t, q)
	if _, ok := q.SaturatedSince(); ok {
		t.Fatal("saturated at 1 of 2")
	}
	done := make(chan func(), 1)
	go func() {
		release, _ := q.Admit(t.Context())
		done <- release
	}()
	eventually(t, func() bool { return q.Depth() == q.Capacity() })
	if _, ok := q.SaturatedSince(); !ok {
		t.Fatal("SaturatedSince unset at capacity")
	}
	if _, ok := q.UnsaturatedSince(); ok {
		t.Fatal("UnsaturatedSince set at capacity")
	}

	r1()
	(<-done)()
	if _, ok := q.SaturatedSince(); ok {
		t.Fatal("SaturatedSince still set after draining")
	}
	if _, ok := q.UnsaturatedSince(); !ok {
		t.Fatal("UnsaturatedSince unset after draining")
	}
}

// TestFailurePathsReturnTheirSlot repeats the worker-timeout rejection: if the
// first leaked its capacity slot, a later one would be rejected at admission
// ("saturated") instead of at the worker wait. The cancelled path is covered
// the same way.
func TestFailurePathsReturnTheirSlot(t *testing.T) {
	q := mustNew(t, 1, 1, 20*time.Millisecond)
	r1 := mustAdmit(t, q)
	for attempt := range 3 {
		_, err := q.Admit(t.Context())
		if se := queueFull(t, err); se.Detail != "no render worker became available in time" {
			t.Errorf("attempt %d: detail %q — a previous timeout leaked its slot", attempt, se.Detail)
		}
	}
	for attempt := range 3 {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := q.Admit(ctx)
		if se := queueFull(t, err); se.Detail != "request ended while waiting for a render worker" {
			t.Errorf("cancel attempt %d: detail %q", attempt, se.Detail)
		}
	}
	if q.Depth() != 1 {
		t.Fatalf("Depth = %d with only the first admission held, want 1", q.Depth())
	}
	r1()
	if q.Depth() != 0 || q.Busy() != 0 {
		t.Fatalf("Depth=%d Busy=%d after release", q.Depth(), q.Busy())
	}
}

func TestCancelledWhileWaitingIsQueueFull(t *testing.T) {
	q := mustNew(t, 1, 2, time.Minute)
	r1 := mustAdmit(t, q)
	defer r1()

	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() {
		_, err := q.Admit(ctx)
		errc <- err
	}()
	eventually(t, func() bool { return q.Depth() == 2 })
	cancel()
	se := queueFull(t, <-errc)
	if se.Detail != "request ended while waiting for a render worker" {
		t.Fatalf("detail = %q", se.Detail)
	}
	eventually(t, func() bool { return q.Depth() == 1 })
}

func TestReleaseIsIdempotent(t *testing.T) {
	q := mustNew(t, 1, 1, time.Second)
	r1 := mustAdmit(t, q)
	r1()
	r1()
	r1()
	if q.Depth() != 0 || q.Busy() != 0 {
		t.Fatalf("Depth=%d Busy=%d after releasing once", q.Depth(), q.Busy())
	}
	// A double release must not have created spare capacity.
	a := mustAdmit(t, q)
	waiting := make(chan func(), 1)
	go func() {
		release, _ := q.Admit(t.Context())
		waiting <- release
	}()
	eventually(t, func() bool { return q.Depth() == 2 })
	_, err := q.Admit(t.Context())
	queueFull(t, err) // a third admission on a capacity-2 queue
	a()
	(<-waiting)()
}

func TestAdmitIdleOnlyWhenEmpty(t *testing.T) {
	q := mustNew(t, 2, 2, time.Second)

	r1 := mustAdmit(t, q)
	if _, ok := q.AdmitIdle(); ok {
		t.Fatal("AdmitIdle succeeded with a render admitted")
	}
	if q.Depth() != 1 {
		t.Fatalf("failed AdmitIdle changed Depth to %d", q.Depth())
	}
	r1()

	idle, ok := q.AdmitIdle()
	if !ok {
		t.Fatal("AdmitIdle failed on an empty queue")
	}
	if q.Depth() != 1 || q.Busy() != 1 {
		t.Fatalf("Depth=%d Busy=%d while idle-admitted, want 1 and 1", q.Depth(), q.Busy())
	}
	if _, ok := q.AdmitIdle(); ok {
		t.Fatal("second AdmitIdle succeeded while one is held")
	}
	idle()
	idle()
	if q.Depth() != 0 || q.Busy() != 0 {
		t.Fatalf("Depth=%d Busy=%d after release", q.Depth(), q.Busy())
	}
	// The whole capacity is back: an idle admission needs all of it.
	again, ok := q.AdmitIdle()
	if !ok {
		t.Fatal("AdmitIdle failed after the idle admission was released")
	}
	again()
}

func TestAdmitIdleDoesNotBlockOnDemand(t *testing.T) {
	q := mustNew(t, 4, 4, 50*time.Millisecond)
	idle, ok := q.AdmitIdle()
	if !ok {
		t.Fatal("AdmitIdle failed on an empty queue")
	}
	var rs []func()
	for range 3 {
		rs = append(rs, mustAdmit(t, q)) // each would time out if a worker were held back
	}
	if q.Busy() != 4 {
		t.Fatalf("Busy = %d, want 4", q.Busy())
	}
	_, err := q.Admit(t.Context())
	queueFull(t, err)
	idle()
	for _, r := range rs {
		r()
	}
}

func TestIdleAdmissionCountsTowardSaturation(t *testing.T) {
	q := mustNew(t, 1, 1, time.Minute) // capacity 2
	idle, ok := q.AdmitIdle()
	if !ok {
		t.Fatal("AdmitIdle failed on an empty queue")
	}
	if _, sat := q.SaturatedSince(); sat {
		t.Fatal("saturated at 1 of 2")
	}
	// A second admission fills the queue (and times out waiting for the one worker).
	second := make(chan func(), 1)
	go func() {
		release, _ := q.Admit(t.Context())
		second <- release
	}()
	eventually(t, func() bool { return q.Depth() == 2 })
	if _, sat := q.SaturatedSince(); !sat {
		t.Fatal("not saturated at capacity")
	}
	idle() // frees the worker for the waiting admission
	(<-second)()
	if _, ok := q.UnsaturatedSince(); !ok {
		t.Fatal("UnsaturatedSince unset after everything drained")
	}
}

func TestInvalidConstruction(t *testing.T) {
	for name, args := range map[string][3]int64{
		"zero_workers": {0, 1, int64(time.Second)},
		"zero_depth":   {1, 0, int64(time.Second)},
		"zero_timeout": {1, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if q, err := New(int(args[0]), int(args[1]), time.Duration(args[2])); err == nil || q != nil {
				t.Fatalf("New = %v, %v, want an error", q, err)
			}
		})
	}
}

// TestAdmitIdleNeverSpuriouslyRejectsAdmit hammers Admit while AdmitIdle cycles
// on an otherwise idle queue: at most 2 admits plus 1 idle admission are ever
// outstanding, below the capacity of 4, so no Admit may see queue_full.
func TestAdmitIdleNeverSpuriouslyRejectsAdmit(t *testing.T) {
	t.Parallel()
	q := mustNew(t, 2, 2, 5*time.Second)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var rejected []error

	for range 2 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				release, err := q.Admit(t.Context())
				if err != nil {
					mu.Lock()
					rejected = append(rejected, err)
					mu.Unlock()
					return
				}
				release()
			}
		})
	}
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if release, ok := q.AdmitIdle(); ok {
				release()
			}
		}
	})
	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()
	if len(rejected) > 0 {
		t.Fatalf("Admit rejected %d times below capacity, first: %v", len(rejected), rejected[0])
	}
}
