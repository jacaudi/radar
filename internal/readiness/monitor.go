package readiness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/metrics"
	"github.com/jacaudi/radar/internal/queue"
	"github.com/jacaudi/radar/internal/scan"
)

// staleTTLMultiple: a network result older than this many TTLs is stale.
// Three intervals tolerate two consecutive misses before the probe reacts
// (monitor.py:_STALE_TTL_MULTIPLE).
const staleTTLMultiple = 3

// Default per-check budgets. A network check gets the 5 s of service design
// §7.2; the others are local, and the smoke render is the slow one.
const (
	networkTimeout = 5 * time.Second
	staticTimeout  = 10 * time.Second
	startupTimeout = 60 * time.Second
)

// Check is one dependency probe. Run returns nil for a pass; its error text is
// the failure detail, so it should name what failed. RunDetail, when set,
// replaces Run and also returns the detail of a pass.
type Check struct {
	Name, Kind string
	Required   bool
	Run        func(ctx context.Context) error
	RunDetail  func(ctx context.Context) (string, error)
}

// run evaluates the check, returning its pass detail.
func (c Check) run(ctx context.Context) (string, error) {
	if c.RunDetail != nil {
		return c.RunDetail(ctx)
	}
	return "ok", c.Run(ctx)
}

// withDetail builds a Check from a detail-returning probe, giving it a Run too.
func withDetail(name, kind string, required bool, f func(context.Context) (string, error)) Check {
	return Check{
		Name: name, Kind: kind, Required: required, RunDetail: f,
		Run: func(ctx context.Context) error { _, err := f(ctx); return err },
	}
}

// retryPolicy is when a refresh pass evaluates a check again.
type retryPolicy int

const (
	retryAlways    retryPolicy = iota // network: every pass
	retryOnFailure                    // static: only while failing, so a fix recovers
	retryNever                        // startup: latched, pass or fail
)

// String names the policy.
func (p retryPolicy) String() string {
	return [...]string{"always", "on_failure", "never"}[p]
}

// entry is a check with its policy, fixed at New.
type entry struct {
	check   Check
	retry   retryPolicy
	timeout time.Duration
}

// latched is a check's latest result and the monitor-clock time it was taken.
type latched struct {
	res CheckResult
	at  time.Time
	set bool
}

// queueMarks is what the render_queue check reads of the queue;
// *queue.Queue provides it.
type queueMarks interface {
	Capacity() int
	Depth() int
	Busy() int
	SaturatedSince() (time.Time, bool)
	UnsaturatedSince() (time.Time, bool)
}

// Option configures New.
type Option func(*Monitor)

// WithFailureHook sets a function called with the check name and error when a
// check goes from passing (or unchecked) to failed, and again when a failing
// check's detail changes; a check that keeps failing the same way is silent. It runs on the monitor's goroutine and
// must not block.
func WithFailureHook(f func(name string, err error)) Option {
	return func(m *Monitor) { m.failHook = f }
}

// WithReadyHook sets a function called once, when Run's bootstrap has latched
// every check.
func WithReadyHook(f func()) Option { return func(m *Monitor) { m.readyHook = f } }

// WithCheckTimeout bounds every check to d instead of the per-kind defaults.
func WithCheckTimeout(d time.Duration) Option {
	return func(m *Monitor) {
		for i := range m.entries {
			m.entries[i].timeout = d
		}
	}
}

// Monitor owns every check result and the loop that refreshes them. Snapshot,
// Handler, Samples and SetDraining are safe to call while Run is running.
type Monitor struct {
	cfg     config.Config
	version string
	queue   queueMarks
	entries []entry

	failHook  func(name string, err error)
	readyHook func()

	// Test seams.
	now       func() time.Time
	newTicker func(d time.Duration) (<-chan time.Time, func())

	mu           sync.Mutex
	results      []latched
	lastPass     map[string]time.Time // retained across failures (§7.4 last_success)
	failing      map[string]string    // detail of each check's current failure, absent while it passes
	bootstrapped bool
	draining     bool
	// queueFailing is the previous render_queue verdict: the recovery half of
	// §2.5's hysteresis cannot be derived from the queue's marks alone, because
	// the queue clears saturated_since the instant it drains.
	queueFailing bool
}

// New returns a monitor over checks, reported in the order given, followed by
// the inline render_queue check. Nothing runs until Run. q must not be nil.
func New(cfg config.Config, version string, q *queue.Queue, checks []Check, opts ...Option) *Monitor {
	m := &Monitor{
		cfg: cfg, version: version, queue: q,
		now:       time.Now,
		newTicker: newRealTicker,
		results:   make([]latched, len(checks)),
		lastPass:  map[string]time.Time{},
		failing:   map[string]string{},
	}
	policies := map[string]retryPolicy{KindStatic: retryOnFailure, KindStartup: retryNever}
	timeouts := map[string]time.Duration{KindNetwork: networkTimeout, KindStartup: startupTimeout}
	for _, c := range checks {
		e := entry{check: c, retry: policies[c.Kind], timeout: staticTimeout}
		if d, ok := timeouts[c.Kind]; ok {
			e.timeout = d
		}
		m.entries = append(m.entries, e)
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

func newRealTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// Run bootstraps (every check once), then refreshes every READY_CACHE_SECONDS
// until ctx is done. It returns nil.
func (m *Monitor) Run(ctx context.Context) error {
	if err := m.bootstrap(ctx); err != nil {
		return nil
	}
	tick, stop := m.newTicker(max(m.cfg.ReadyCache, time.Second))
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick:
			if err := m.refresh(ctx); err != nil {
				return nil
			}
		}
	}
}

// bootstrap evaluates every check once, in order. Until it finishes the
// document reports a failing bootstrap check.
func (m *Monitor) bootstrap(ctx context.Context) error {
	for i := range m.entries {
		if err := m.evaluate(ctx, i); err != nil {
			return err // interrupted: the bootstrap did not complete
		}
	}
	m.mu.Lock()
	m.bootstrapped = true
	m.mu.Unlock()
	if m.readyHook != nil {
		m.readyHook()
	}
	return nil
}

// refresh is one pass: every network check, plus any static check that is
// failing. Passing static checks are not re-run, and startup checks never are.
func (m *Monitor) refresh(ctx context.Context) error {
	for i := range m.entries {
		switch m.entries[i].retry {
		case retryNever:
			continue
		case retryOnFailure:
			m.mu.Lock()
			l := m.results[i]
			m.mu.Unlock()
			if l.set && l.res.Status == statusPass {
				continue
			}
		case retryAlways:
		}
		if err := m.evaluate(ctx, i); err != nil {
			return err
		}
	}
	return nil
}

// evaluate runs check i under its timeout, latches the result and reports a
// failure to the hook.
func (m *Monitor) evaluate(ctx context.Context, i int) error {
	e := m.entries[i]
	started := time.Now()
	detail, err := m.execute(ctx, e)
	if err := ctx.Err(); err != nil {
		return err // shutting down: an interrupted check says nothing about the dependency
	}
	res := CheckResult{
		Name: e.check.Name, Kind: e.check.Kind, Required: e.check.Required,
		Status: statusPass, Detail: detail,
		CheckedAt: scan.Timestamp(time.Now()),
	}
	if err != nil {
		res.Status, res.Detail = statusFail, err.Error()
	}
	res.LatencyMS = roundMS(float64(time.Since(started)) / float64(time.Millisecond))
	m.record(i, res, err)
	return nil
}

// record latches a result and reports a failure to the hook.
func (m *Monitor) record(i int, res CheckResult, err error) {
	m.mu.Lock()
	m.results[i] = latched{res: res, at: m.now(), set: true}
	if res.Status == statusPass {
		m.lastPass[res.Name] = time.Time(res.CheckedAt)
	}
	// Edge-triggered: a check that stays down for an hour is reported when it
	// goes down, and again only if its detail changes (a new cause).
	prev, wasFailing := m.failing[res.Name]
	report := err != nil && (!wasFailing || prev != res.Detail)
	if err != nil {
		m.failing[res.Name] = res.Detail
	} else {
		delete(m.failing, res.Name)
	}
	m.mu.Unlock()
	if report && m.failHook != nil {
		m.failHook(res.Name, err)
	}
}

// execute runs one check with a deadline, without ever raising or hanging: a
// panic or a check that ignores its context becomes a failure.
func (m *Monitor) execute(ctx context.Context, e entry) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	type outcome struct {
		detail string
		err    error
	}
	done := make(chan outcome, 1) // buffered: an abandoned check still ends
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- outcome{err: fmt.Errorf("panic: %v", r)}
			}
		}()
		d, err := e.check.run(cctx)
		done <- outcome{d, err}
	}()
	var o outcome
	select {
	case o = <-done:
	case <-cctx.Done():
		o = outcome{err: cctx.Err()}
	}
	if o.err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		o.err = fmt.Errorf("timed out after %s: %w", e.timeout, context.DeadlineExceeded)
	}
	return o.detail, o.err
}

// Snapshot is the document. It performs no I/O. It is not a pure read: the
// render_queue check advances its hysteresis latch, which is safe because the
// latch is a function of (previous verdict, the queue's marks, now), so an
// extra evaluation can only fire a transition at the earliest instant its
// condition already holds.
func (m *Monitor) Snapshot() Document {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	staleAfter := m.cfg.ReadyCache * staleTTLMultiple
	var checks []CheckResult
	if m.draining {
		checks = append(checks, m.leadFailure("draining", KindLive, "shutting down; withdrawn from rotation"))
	}
	if !m.bootstrapped {
		// First, so an operator reading the startup probe's 503 sees the
		// reason before the partial results; it disappears once bootstrap
		// latches, leaving the steady-state order untouched.
		checks = append(checks, m.leadFailure("bootstrap", KindStartup, "startup checks have not completed"))
	}
	for i := range m.results {
		l := &m.results[i]
		if !l.set {
			continue
		}
		r := l.res
		if age := now.Sub(l.at); r.Kind == KindNetwork && age > staleAfter {
			r.Detail = fmt.Sprintf("%s (stale: %.0fs old)", r.Detail, age.Seconds())
			r.Stale = true
		}
		checks = append(checks, r)
	}
	// Last, as service design §7.2's example body.
	checks = append(checks, m.renderQueueCheck(now))
	return newDocument(m.version, checks)
}

// leadFailure is a required failing entry the monitor adds itself.
func (m *Monitor) leadFailure(name, kind, detail string) CheckResult {
	return CheckResult{
		Name: name, Kind: kind, Required: true, Status: statusFail, Detail: detail,
		CheckedAt: scan.Timestamp(time.Now()),
	}
}

// renderQueueCheck is saturation with hysteresis in both directions, from the
// queue's marks. It is evaluated inline, unlike every other check, because a
// 30-second sampler cannot observe a 15-second continuity window. m.mu is held.
func (m *Monitor) renderQueueCheck(now time.Time) CheckResult {
	window := m.cfg.ReadyQueueSaturated
	enabled := m.cfg.ReadyFailOnQueueFull
	depth, capacity, busy := m.queue.Depth(), m.queue.Capacity(), m.queue.Busy()
	satSince, saturated := m.queue.SaturatedSince()
	unsatSince, unsaturated := m.queue.UnsaturatedSince()

	// The latch runs whether or not the check gates: it is always reported,
	// and required=enabled does the demotion. Forcing a pass here would
	// silence the report, and dependency_up would read 1 for a queue that has
	// been full for minutes.
	if m.queueFailing {
		// Recover only after continuously below full for the window.
		if !saturated && unsaturated && now.Sub(unsatSince) >= window {
			m.queueFailing = false
		}
	} else if saturated && now.Sub(satSince) >= window {
		m.queueFailing = true
	}

	status, detail := statusPass, fmt.Sprintf("%d/%d queued, %d workers busy", depth, capacity, busy)
	switch {
	case m.queueFailing && saturated:
		status = statusFail
		detail = fmt.Sprintf("saturated for %.0fs (>= %.0fs window); %s",
			now.Sub(satSince).Seconds(), window.Seconds(), detail)
	case m.queueFailing:
		// Latched failing, but the queue has drained: the recovery window is
		// counting down, so say that rather than claim a saturation it lacks.
		status = statusFail
		var below time.Duration
		if unsaturated {
			below = now.Sub(unsatSince)
		}
		detail = fmt.Sprintf("recovering: below capacity for %.0fs of %.0fs window; %s",
			below.Seconds(), window.Seconds(), detail)
	}
	return CheckResult{
		Name: "render_queue", Kind: KindLive, Required: enabled, Status: status, Detail: detail,
		CheckedAt: scan.Timestamp(time.Now()),
	}
}

// SetDraining marks the service not ready, for shutdown. It is permanent.
func (m *Monitor) SetDraining() {
	m.mu.Lock()
	m.draining = true
	m.mu.Unlock()
}

// Handler serves the /ready document: 200 when ready, else 503, never cached.
// The 503 body is the same document, not the error envelope.
func (m *Monitor) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		d := m.Snapshot()
		body, err := json.Marshal(d)
		if err != nil { // unreachable: the document is plain data
			http.Error(w, "internal", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if d.Ready() {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = w.Write(body) //nolint:errcheck // the client may be gone; there is nothing to do with a failed write
	})
}

// Samples is every check of the document as the metrics scrape sees it. The
// last pass is retained across failures, so how long a dependency has been
// down stays answerable.
func (m *Monitor) Samples() []metrics.CheckSample {
	d := m.Snapshot()
	m.mu.Lock()
	last := maps.Clone(m.lastPass)
	m.mu.Unlock()
	out := make([]metrics.CheckSample, 0, len(d.Checks))
	for _, c := range d.Checks {
		out = append(out, metrics.CheckSample{
			Name: c.Name, Kind: c.Kind, Up: c.Passing(),
			Latency:  time.Duration(c.LatencyMS * float64(time.Millisecond)),
			LastPass: last[c.Name],
		})
	}
	return out
}
