package readiness

import (
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/queue"
)

// ports test_readiness_queue.py: symmetric hysteresis on queue saturation.

// fakeMarks is the five reads the render_queue check makes of the queue.
type fakeMarks struct {
	capacity, depth, busy int
	saturated, unsat      time.Time // zero means "not set"
}

func (f *fakeMarks) Capacity() int { return f.capacity }
func (f *fakeMarks) Depth() int    { return f.depth }
func (f *fakeMarks) Busy() int     { return f.busy }
func (f *fakeMarks) SaturatedSince() (time.Time, bool) {
	return f.saturated, !f.saturated.IsZero()
}
func (f *fakeMarks) UnsaturatedSince() (time.Time, bool) {
	return f.unsat, !f.unsat.IsZero()
}

// saturate is what the queue does when it fills.
func (f *fakeMarks) saturate(at time.Time) {
	f.depth, f.saturated, f.unsat = f.capacity, at, time.Time{}
}

// drain is what the queue does the instant it drops below capacity.
func (f *fakeMarks) drain(at time.Time) {
	f.depth, f.saturated, f.unsat = f.capacity-1, time.Time{}, at
}

func queueMonitor(t *testing.T, q *fakeMarks, mutate func(*monitorCfg)) (*Monitor, *clock) {
	t.Helper()
	cfg := testConfig(t)
	if mutate != nil {
		mutate(&cfg)
	}
	m, c := newTestMonitor(t, cfg, nil)
	m.queue = q
	return m, c
}

func newFake() *fakeMarks {
	return &fakeMarks{capacity: 8, unsat: baseTime.Add(-time.Hour)}
}

func renderQueue(t *testing.T, m *Monitor) CheckResult {
	t.Helper()
	checks := m.Snapshot().Checks
	last := checks[len(checks)-1]
	if last.Name != "render_queue" {
		t.Fatalf("last check = %q, want render_queue", last.Name)
	}
	return last
}

func TestAnIdleQueuePasses(t *testing.T) {
	m, _ := queueMonitor(t, newFake(), nil)
	r := renderQueue(t, m)
	if r.Status != statusPass || r.Kind != KindLive {
		t.Fatalf("got %+v", r)
	}
}

func TestTheDetailReportsDepthAndWorkers(t *testing.T) {
	q := newFake()
	q.depth, q.busy = 3, 4
	m, _ := queueMonitor(t, q, nil)
	if got := renderQueue(t, m).Detail; got != "3/8 queued, 4 workers busy" {
		t.Fatalf("detail = %q", got)
	}
}

func TestBriefSaturationDoesNotFlipIt(t *testing.T) {
	q := newFake()
	m, c := queueMonitor(t, q, nil)
	q.saturate(c.now().Add(-5 * time.Second)) // full for 5s against a 15s window
	if r := renderQueue(t, m); r.Status != statusPass {
		t.Fatalf("flipped early: %+v", r)
	}
}

func TestSustainedSaturationFlipsIt(t *testing.T) {
	q := newFake()
	m, c := queueMonitor(t, q, nil)
	q.saturate(c.now().Add(-20 * time.Second))
	r := renderQueue(t, m)
	if r.Status != statusFail || !strings.Contains(strings.ToLower(r.Detail), "saturated") {
		t.Fatalf("got %+v", r)
	}
	if want := "saturated for 20s (>= 15s window); 8/8 queued, 0 workers busy"; r.Detail != want {
		t.Fatalf("detail = %q, want %q", r.Detail, want)
	}
}

// saturated_since is cleared the instant the queue drains, so a check that
// reads only that mark snaps back to pass at once: the oscillation §2.5
// forbids. Below full for 5s of a 15s window must still read fail.
func TestRecoveryRequiresTheFullWindowBelowCapacity(t *testing.T) {
	q := newFake()
	m, c := queueMonitor(t, q, nil)
	q.saturate(c.now().Add(-20 * time.Second))
	if renderQueue(t, m).Status != statusFail {
		t.Fatal("did not flip")
	}
	q.drain(c.now())
	c.advance(5 * time.Second)
	r := renderQueue(t, m)
	if r.Status != statusFail {
		t.Fatalf("recovered without the window: %+v", r)
	}
	if !strings.Contains(r.Detail, "recovering") || !strings.Contains(r.Detail, "5s of 15s") {
		t.Fatalf("detail = %q", r.Detail)
	}
}

func TestRecoveryCompletesAfterTheFullWindow(t *testing.T) {
	q := newFake()
	m, c := queueMonitor(t, q, nil)
	q.saturate(c.now().Add(-20 * time.Second))
	if renderQueue(t, m).Status != statusFail {
		t.Fatal("did not flip")
	}
	q.drain(c.now())
	c.advance(16 * time.Second)
	if r := renderQueue(t, m); r.Status != statusPass {
		t.Fatalf("did not recover: %+v", r)
	}
}

func TestASaturationBlipDuringRecoveryRestartsTheWindow(t *testing.T) {
	q := newFake()
	m, c := queueMonitor(t, q, nil)
	q.saturate(c.now().Add(-20 * time.Second))
	if renderQueue(t, m).Status != statusFail {
		t.Fatal("did not flip")
	}
	q.drain(c.now())
	c.advance(10 * time.Second)
	q.saturate(c.now()) // the blip
	c.advance(time.Second)
	q.drain(c.now()) // the window restarts here
	c.advance(9 * time.Second)
	if r := renderQueue(t, m); r.Status != statusFail {
		t.Fatalf("only 9s since the restart: %+v", r)
	}
}

// §2.5: the check is always reported, independent of whether it gates.
func TestFailOnQueueFullFalseReportsTheFailureWithoutGatingIt(t *testing.T) {
	q := newFake()
	m, c := queueMonitor(t, q, func(cfg *monitorCfg) { cfg.ReadyFailOnQueueFull = false })
	q.saturate(c.now().Add(-time.Hour))
	r := renderQueue(t, m)
	if r.Status != statusFail || r.Required {
		t.Fatalf("got %+v", r)
	}
	if !newDocument("v", []CheckResult{r}).Ready() {
		t.Fatal("a demoted check must not flip the verdict")
	}
}

func TestAZeroWindowFlipsImmediately(t *testing.T) {
	q := newFake()
	m, c := queueMonitor(t, q, func(cfg *monitorCfg) { cfg.ReadyQueueSaturated = 0 })
	q.saturate(c.now())
	if r := renderQueue(t, m); r.Status != statusFail {
		t.Fatalf("got %+v", r)
	}
}

func TestItWorksAgainstARealQueue(t *testing.T) {
	cfg := testConfig(t)
	q, err := queue.New(1, 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg, "v", q, nil)
	if r := renderQueue(t, m); r.Status != statusPass || r.Detail != "0/2 queued, 0 workers busy" {
		t.Fatalf("got %+v", r)
	}
}

func TestTheLiveCheckIsTheLastEntryInTheDocument(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{okCheck("a", KindStatic)})
	m.bootstrap(t.Context())
	checks := m.Snapshot().Checks
	if checks[len(checks)-1].Name != "render_queue" {
		t.Fatalf("last = %q", checks[len(checks)-1].Name)
	}
}
