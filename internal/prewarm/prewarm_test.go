package prewarm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

var _ Pipeline = (*pipeline.Pipeline)(nil)

type fakePipeline struct {
	mu        sync.Mutex
	events    []string
	discover  func(site string) (*scan.Ref, error)
	status    func(ref scan.Ref) (cached, inFlight, spans360 bool)
	renderIdl func(ref scan.Ref) (rendered, spans360 bool, err error)
	active    atomic.Int32
	maxActive atomic.Int32
}

func (f *fakePipeline) log(s string) {
	f.mu.Lock()
	f.events = append(f.events, s)
	f.mu.Unlock()
}

func (f *fakePipeline) enter() func() {
	n := f.active.Add(1)
	for {
		m := f.maxActive.Load()
		if n <= m || f.maxActive.CompareAndSwap(m, n) {
			break
		}
	}
	return func() { f.active.Add(-1) }
}

func (f *fakePipeline) Discover(_ context.Context, _ string, site sites.Site, _ string) (*scan.Ref, error) {
	leave := f.enter()
	defer leave()
	f.log("discover " + site.Code)
	return f.discover(site.Code)
}

func (f *fakePipeline) Status(ref scan.Ref, _ string) (cached, inFlight, spans360 bool) {
	return f.status(ref)
}

func (f *fakePipeline) RenderIdle(_ context.Context, ref scan.Ref, _ string) (rendered, spans360 bool, err error) {
	leave := f.enter()
	defer leave()
	f.log("render " + ref.Site.Code)
	return f.renderIdl(ref)
}

func (f *fakePipeline) Record(t config.Target, ref *scan.Ref, _ time.Time, published bool) {
	id := "nil"
	if ref != nil {
		id = ref.Identity
	}
	f.log(fmt.Sprintf("record %s %s %v", t.Site.Code, id, published))
}

func (f *fakePipeline) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := f.events
	f.events = nil
	return e
}

type fakeRec struct {
	mu       sync.Mutex
	outcomes []string
	errs     []error
}

func (r *fakeRec) Prewarm(site, source, format, outcome string) {
	r.mu.Lock()
	r.outcomes = append(r.outcomes, site+":"+source+":"+format+":"+outcome)
	r.mu.Unlock()
}

func (r *fakeRec) Error(_ config.Target, err error) {
	r.mu.Lock()
	r.errs = append(r.errs, err)
	r.mu.Unlock()
}

func (r *fakeRec) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.outcomes
	r.outcomes = nil
	return o
}

const interval = 30 * time.Second

var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func target(code string) config.Target {
	return config.Target{Site: sites.Site{Code: code, ICAO: "K" + code}, Source: "l2", Format: "png"}
}

func ref(code, id string, complete bool, chunks int) *scan.Ref {
	loc := make([]string, chunks)
	for i := range loc {
		loc[i] = fmt.Sprintf("k%d", i)
	}
	return &scan.Ref{Site: scan.Site{Code: code}, Identity: id, Complete: complete, Locator: loc}
}

// harness drives n cycles: after each cycle, step(i) may mutate the fakes, then
// the fake clock advances by the requested wait and the next cycle starts.
type harness struct {
	t     *testing.T
	p     *fakePipeline
	rec   *fakeRec
	clock time.Time
	waits []time.Duration
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return &harness{
		t: t, clock: t0, rec: &fakeRec{},
		p: &fakePipeline{
			status:    func(scan.Ref) (bool, bool, bool) { return false, false, false },
			renderIdl: func(scan.Ref) (bool, bool, error) { return true, true, nil },
		},
	}
}

// cycles runs n cycles. cycle(i) is called before cycle i; it returns the
// events and outcomes the cycle produced via the harness's take helpers.
func (h *harness) cycles(n int, targets []config.Target, minRerender time.Duration, before func(i int), after func(i int, events, outcomes []string)) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(h.t.Context())
	defer cancel()
	i := 0
	before(0)
	fakeAfter := func(d time.Duration) <-chan time.Time {
		h.waits = append(h.waits, d)
		after(i, h.p.take(), h.rec.take())
		i++
		if i >= n {
			cancel()
		} else {
			before(i)
		}
		h.clock = h.clock.Add(d)
		ch := make(chan time.Time, 1)
		ch <- h.clock
		return ch
	}
	clock := func() time.Time { return h.clock }
	if err := run(ctx, h.p, targets, map[string]string{"l2": "reflectivity"}, interval, minRerender, h.rec, clock, fakeAfter); err != nil {
		h.t.Fatalf("run: %v", err)
	}
	if i != n {
		h.t.Errorf("ran %d cycles, want %d", i, n)
	}
}

func TestDependencyDeadlineIsAnError(t *testing.T) {
	h := newHarness(t)
	h.p.discover = func(string) (*scan.Ref, error) {
		return nil, fmt.Errorf("x: %w", context.DeadlineExceeded) // the dependency's own timeout
	}
	h.cycles(2, []config.Target{target("TLX")}, 120*time.Second, func(int) {}, func(_ int, _, out []string) {
		eq(t, "outcomes", out, []string{"TLX:l2:png:error"})
	})
	if len(h.rec.errs) != 2 || !errors.Is(h.rec.errs[0], context.DeadlineExceeded) {
		t.Errorf("rec.Error got %v, want two deadline errors", h.rec.errs)
	}
}

func TestCancelDuringRenderIsSilent(t *testing.T) {
	p := &fakePipeline{
		discover: func(string) (*scan.Ref, error) { return ref("TLX", "a", true, 3), nil },
		status:   func(scan.Ref) (bool, bool, bool) { return false, false, false },
	}
	ctx, cancel := context.WithCancel(t.Context())
	entered := make(chan struct{})
	p.renderIdl = func(scan.Ref) (bool, bool, error) {
		close(entered)
		<-ctx.Done()
		return false, false, ctx.Err()
	}
	rec := &fakeRec{}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, p, []config.Target{target("TLX")}, map[string]string{"l2": "reflectivity"}, interval, time.Minute, rec, func() time.Time { return t0 }, func(time.Duration) <-chan time.Time { return make(chan time.Time) })
	}()
	<-entered
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
	if o := rec.take(); len(o) != 0 || len(rec.errs) != 0 {
		t.Errorf("outcomes %q, errors %v; want none", o, rec.errs)
	}
}

func eq(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func TestPublishesAfterRender(t *testing.T) {
	h := newHarness(t)
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", true, 3), nil }
	h.cycles(1, []config.Target{target("TLX")}, 120*time.Second, func(int) {}, func(_ int, ev, out []string) {
		eq(t, "events", ev, []string{"discover TLX", "render TLX", "record TLX a true"})
		eq(t, "outcomes", out, []string{"TLX:l2:png:published"})
	})
}

func TestUnchangedConfirmsWithoutRender(t *testing.T) {
	h := newHarness(t)
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", true, 3), nil }
	h.cycles(2, []config.Target{target("TLX")}, 120*time.Second, func(int) {}, func(i int, ev, out []string) {
		if i == 0 {
			return
		}
		eq(t, "events", ev, []string{"discover TLX", "record TLX a false"})
		eq(t, "outcomes", out, []string{"TLX:l2:png:unchanged"})
	})
}

func TestPartialSweepRerendersEveryCycle(t *testing.T) {
	h := newHarness(t)
	h.p.renderIdl = func(scan.Ref) (bool, bool, error) { return true, false, nil } // sweep still < 360°
	chunks := 2
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", false, chunks), nil }
	h.cycles(3, []config.Target{target("TLX")}, 120*time.Second, func(i int) { chunks = 2 + i }, func(_ int, _, out []string) {
		eq(t, "outcomes", out, []string{"TLX:l2:png:published"})
	})
}

func TestThrottleAfterFullSweep(t *testing.T) {
	h := newHarness(t) // render reports spans360 true
	chunks := 2
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", false, chunks), nil }
	want := []string{"published", "unchanged", "unchanged", "unchanged", "published"}
	h.cycles(5, []config.Target{target("TLX")}, 120*time.Second, func(i int) { chunks = 2 + i }, func(i int, _, out []string) {
		eq(t, fmt.Sprintf("cycle %d", i), out, []string{"TLX:l2:png:" + want[i]})
	})
	// cycles run at 0, 30, 60, 90, 120 s: the render at 120 s is the first one
	// at least 120 s after the render that started at 0 s.
}

func TestSkippedBusy(t *testing.T) {
	h := newHarness(t)
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", true, 3), nil }
	busy := true
	h.p.renderIdl = func(scan.Ref) (bool, bool, error) { return !busy, true, nil }
	h.cycles(2, []config.Target{target("TLX")}, 120*time.Second, func(i int) { busy = i == 0 }, func(i int, ev, out []string) {
		if i == 0 {
			eq(t, "outcomes", out, []string{"TLX:l2:png:skipped_busy"})
			eq(t, "events", ev, []string{"discover TLX", "render TLX"}) // no confirm, no publish
			return
		}
		eq(t, "outcomes", out, []string{"TLX:l2:png:published"})
		eq(t, "events", ev, []string{"discover TLX", "render TLX", "record TLX a true"})
	})
}

func TestInFlightDefersPublish(t *testing.T) {
	h := newHarness(t)
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", true, 3), nil }
	h.p.status = func(scan.Ref) (bool, bool, bool) { return false, true, false }
	h.cycles(2, []config.Target{target("TLX")}, 120*time.Second, func(i int) {
		if i == 1 {
			h.p.status = func(scan.Ref) (bool, bool, bool) { return true, false, true }
		}
	}, func(i int, ev, out []string) {
		if i == 0 {
			eq(t, "outcomes", out, []string{"TLX:l2:png:in_flight"})
			eq(t, "events", ev, []string{"discover TLX"})
			return
		}
		eq(t, "outcomes", out, []string{"TLX:l2:png:published"})
		eq(t, "events", ev, []string{"discover TLX", "record TLX a true"})
	})
}

func TestNoScanAndError(t *testing.T) {
	h := newHarness(t)
	boom := errors.New("boom")
	h.p.discover = func(site string) (*scan.Ref, error) {
		if site == "TLX" {
			return nil, nil
		}
		return nil, boom
	}
	h.cycles(1, []config.Target{target("TLX"), target("ATX")}, 120*time.Second, func(int) {}, func(_ int, ev, out []string) {
		eq(t, "events", ev, []string{"discover TLX", "discover ATX"})
		eq(t, "outcomes", out, []string{"TLX:l2:png:no_scan", "ATX:l2:png:error"})
	})
	if len(h.rec.errs) != 1 || !errors.Is(h.rec.errs[0], boom) {
		t.Errorf("rec.Error got %v, want [boom]", h.rec.errs)
	}
}

func TestRenderErrorReported(t *testing.T) {
	h := newHarness(t)
	boom := errors.New("render failed")
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", true, 3), nil }
	h.p.renderIdl = func(scan.Ref) (bool, bool, error) { return false, false, boom }
	h.cycles(1, []config.Target{target("TLX")}, 120*time.Second, func(int) {}, func(_ int, ev, out []string) {
		eq(t, "events", ev, []string{"discover TLX", "render TLX"}) // a failed render does not confirm
		eq(t, "outcomes", out, []string{"TLX:l2:png:error"})
	})
	if len(h.rec.errs) != 1 || !errors.Is(h.rec.errs[0], boom) {
		t.Errorf("rec.Error got %v", h.rec.errs)
	}
}

func TestCachedPublishesWithoutRender(t *testing.T) {
	h := newHarness(t)
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", true, 3), nil }
	h.p.status = func(scan.Ref) (bool, bool, bool) { return true, false, true }
	h.cycles(1, []config.Target{target("TLX")}, 120*time.Second, func(int) {}, func(_ int, ev, out []string) {
		eq(t, "events", ev, []string{"discover TLX", "record TLX a true"})
		eq(t, "outcomes", out, []string{"TLX:l2:png:published"})
	})
}

// A cached scan is published without the poller starting a render, so the
// throttle keeps measuring from the render the poller did start (design §6.9).
func TestCachedBranchKeepsRenderStart(t *testing.T) {
	h := newHarness(t) // render reports spans360 true
	id, chunks := "a", 2
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", id, false, chunks), nil }
	want := []string{"published", "published", "unchanged", "unchanged", "published"}
	h.cycles(5, []config.Target{target("TLX")}, 120*time.Second, func(i int) {
		chunks = 2 + i
		id = "a"
		if i > 0 {
			id = "b" // a new volume at t=30s, already cached: published, no render
		}
		h.p.status = func(scan.Ref) (bool, bool, bool) { return i == 1, false, i == 1 }
	}, func(i int, ev, out []string) {
		eq(t, fmt.Sprintf("cycle %d", i), out, []string{"TLX:l2:png:" + want[i]})
		if i == 1 && slices.Contains(ev, "render TLX") {
			t.Errorf("cycle 1 rendered: %q", ev)
		}
	})
	// Cycle 4 (t=120s) is 120 s after the render of cycle 0, so it renders; had
	// the cached cycle reset the start to 30 s it would be throttled.
}

func TestCompleteFlipRerenders(t *testing.T) {
	h := newHarness(t)
	complete := false
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", complete, 3), nil }
	h.cycles(2, []config.Target{target("TLX")}, 120*time.Second, func(i int) { complete = i == 1 }, func(_ int, _, out []string) {
		eq(t, "outcomes", out, []string{"TLX:l2:png:published"})
	})
}

func TestOneTargetAtATime(t *testing.T) {
	h := newHarness(t)
	h.p.discover = func(site string) (*scan.Ref, error) { return ref(site, "a", true, 3), nil }
	h.cycles(2, []config.Target{target("TLX"), target("ATX")}, 120*time.Second, func(int) {}, func(i int, ev, _ []string) {
		if i == 0 {
			eq(t, "events", ev, []string{
				"discover TLX", "render TLX", "record TLX a true",
				"discover ATX", "render ATX", "record ATX a true",
			})
		}
	})
	if m := h.p.maxActive.Load(); m != 1 {
		t.Errorf("max concurrent pipeline calls = %d, want 1", m)
	}
}

func TestIntervalAndOverrun(t *testing.T) {
	h := newHarness(t)
	h.p.discover = func(string) (*scan.Ref, error) { return ref("TLX", "a", true, 3), nil }
	h.p.renderIdl = func(scan.Ref) (bool, bool, error) {
		h.clock = h.clock.Add(40 * time.Second) // overruns the 30 s interval
		return true, true, nil
	}
	h.cycles(2, []config.Target{target("TLX")}, 120*time.Second, func(int) {}, func(int, []string, []string) {})
	if h.waits[0] != 0 {
		t.Errorf("wait after an overrun = %v, want 0", h.waits[0])
	}
	h2 := newHarness(t)
	h2.p.discover = h.p.discover
	h2.cycles(1, []config.Target{target("TLX")}, 120*time.Second, func(int) {}, func(int, []string, []string) {})
	if h2.waits[0] != interval {
		t.Errorf("wait after a fast cycle = %v, want %v", h2.waits[0], interval)
	}
}

func TestReturnsNilOnCancel(t *testing.T) {
	p := &fakePipeline{discover: func(string) (*scan.Ref, error) { return nil, nil }}
	ctx, cancel := context.WithCancel(t.Context())
	waiting := make(chan struct{})
	never := func(time.Duration) <-chan time.Time {
		close(waiting)
		return make(chan time.Time)
	}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, p, []config.Target{target("TLX")}, map[string]string{"l2": "reflectivity"}, interval, time.Minute, &fakeRec{}, func() time.Time { return t0 }, never)
	}()
	<-waiting
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run after cancel = %v, want nil", err)
	}
}

func TestRunRejectsInvalidArguments(t *testing.T) {
	ctx := t.Context()
	p := &fakePipeline{}
	rec := &fakeRec{}
	ts := []config.Target{target("TLX")}
	prods := map[string]string{"l2": "reflectivity"}
	now := func() time.Time { return t0 }
	cases := map[string]func() error{
		"nil_pipeline": func() error { return Run(ctx, nil, ts, prods, interval, time.Minute, rec, now) },
		"nil_recorder": func() error { return Run(ctx, p, ts, prods, interval, time.Minute, nil, now) },
		"nil_clock":    func() error { return Run(ctx, p, ts, prods, interval, time.Minute, rec, nil) },
		"zero_interval": func() error {
			return Run(ctx, p, ts, prods, 0, time.Minute, rec, now)
		},
		"negative_rerender": func() error {
			return Run(ctx, p, ts, prods, interval, -time.Second, rec, now)
		},
		"no_targets": func() error { return Run(ctx, p, nil, prods, interval, time.Minute, rec, now) },
		"missing_product": func() error {
			return Run(ctx, p, ts, map[string]string{}, interval, time.Minute, rec, now)
		},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			if err := f(); err == nil {
				t.Error("want an error")
			}
		})
	}
}
