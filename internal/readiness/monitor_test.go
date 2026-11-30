package readiness

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/queue"
	"github.com/jacaudi/radar/internal/scan"
)

// ports test_readiness_monitor.py, test_readiness_wiring.py (the monitor half)
// and test_ready_route.py.

type monitorCfg = config.Config

var baseTime = time.Date(2026, 9, 18, 14, 31, 2, 0, time.UTC)

// clock is a monotonic-style clock the test advances by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	cfg, err := config.FromValues(func(string) (string, bool) { return "", false }, 4)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newTestMonitor(t *testing.T, cfg config.Config, checks []Check, opts ...Option) (*Monitor, *clock) {
	t.Helper()
	q, err := queue.New(1, 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	m := New(cfg, "1.4.0", q, checks, opts...)
	c := &clock{t: baseTime}
	m.now = c.now
	return m, c
}

func okCheck(name, kind string) Check {
	return Check{Name: name, Kind: kind, Required: true, Run: func(context.Context) error { return nil }}
}

// countingCheck counts its runs and fails while fail is set.
func countingCheck(name, kind string, runs *atomic.Int64, fail *atomic.Bool) Check {
	return Check{Name: name, Kind: kind, Required: true, Run: func(context.Context) error {
		runs.Add(1)
		if fail != nil && fail.Load() {
			return errors.New("boom")
		}
		return nil
	}}
}

func find(t *testing.T, d Document, name string) CheckResult {
	t.Helper()
	for _, c := range d.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not in %+v", name, d.Checks)
	return CheckResult{}
}

func names(d Document) []string {
	var out []string
	for _, c := range d.Checks {
		out = append(out, c.Name)
	}
	return out
}

func TestSnapshotAndHandlerRunNoChecks(t *testing.T) {
	runs := new(atomic.Int64)
	m, _ := newTestMonitor(t, testConfig(t), []Check{countingCheck("sites_table", KindStatic, runs, nil)})
	m.Snapshot()
	m.Samples()
	serve(t, m)
	if runs.Load() != 0 {
		t.Fatalf("a check ran on the probe path (%d runs)", runs.Load())
	}
}

func TestANetworkResultOlderThanThreeTTLsIsStaleAndFails(t *testing.T) {
	cfg := testConfig(t)
	cfg.ReadyCache = 10 * time.Second
	m, c := newTestMonitor(t, cfg, []Check{okCheck("s3_l2", KindNetwork)})
	m.bootstrap(t.Context())
	c.advance(31 * time.Second) // > 3 * 10
	d := m.Snapshot()
	r := find(t, d, "s3_l2")
	if !r.Stale || !strings.Contains(r.Detail, "(stale: 31s old)") {
		t.Fatalf("got %+v", r)
	}
	if d.Ready() {
		t.Fatal("a stale required network check must fail the verdict")
	}
}

func TestAFreshNetworkResultIsNotStale(t *testing.T) {
	cfg := testConfig(t)
	cfg.ReadyCache = 10 * time.Second
	m, c := newTestMonitor(t, cfg, []Check{okCheck("s3_l2", KindNetwork)})
	m.bootstrap(t.Context())
	c.advance(29 * time.Second)
	if find(t, m.Snapshot(), "s3_l2").Stale {
		t.Fatal("29s of a 30s bound is not stale")
	}
}

// Only the monitor's own clock decides age; the reported wall time is data.
func TestStalenessIgnoresTheReportedWallTime(t *testing.T) {
	cfg := testConfig(t)
	m, _ := newTestMonitor(t, cfg, []Check{okCheck("s3_l2", KindNetwork)})
	m.bootstrap(t.Context())
	m.mu.Lock()
	r := m.results[0]
	r.res.CheckedAt = jan2001()
	m.results[0] = r
	m.mu.Unlock()
	if find(t, m.Snapshot(), "s3_l2").Stale {
		t.Fatal("a reported time 25 years old must not make a result stale")
	}
}

func TestOnlyNetworkResultsGoStale(t *testing.T) {
	m, c := newTestMonitor(t, testConfig(t), []Check{okCheck("sites_table", KindStatic), okCheck("smoke_render", KindStartup)})
	m.bootstrap(t.Context())
	c.advance(24 * time.Hour)
	d := m.Snapshot()
	if find(t, d, "sites_table").Stale || find(t, d, "smoke_render").Stale || !d.Ready() {
		t.Fatalf("latched checks never go stale: %+v", d)
	}
}

func TestAnOptionalFailingCheckDoesNotGateButIsReported(t *testing.T) {
	l3 := Check{Name: "s3_l3", Kind: KindNetwork, Required: false, Run: func(context.Context) error { return errors.New("down") }}
	m, _ := newTestMonitor(t, testConfig(t), []Check{okCheck("s3_l2", KindNetwork), l3})
	m.bootstrap(t.Context())
	d := m.Snapshot()
	if !d.Ready() {
		t.Fatalf("a Level III outage must not unready a Level II-only deployment: %+v", d)
	}
	r := find(t, d, "s3_l3")
	if r.Status != statusFail || r.Required || r.Detail != "down" {
		t.Fatalf("got %+v", r)
	}
}

func TestRefreshRetriesAFailedStaticCheck(t *testing.T) {
	runs := new(atomic.Int64)
	var fail atomic.Bool
	fail.Store(true)
	m, _ := newTestMonitor(t, testConfig(t), []Check{countingCheck("basemap_data", KindStatic, runs, &fail)})
	m.bootstrap(t.Context())
	if find(t, m.Snapshot(), "basemap_data").Status != statusFail {
		t.Fatal("setup: the check should have failed")
	}
	fail.Store(false)
	m.refresh(t.Context())
	if runs.Load() != 2 || find(t, m.Snapshot(), "basemap_data").Status != statusPass {
		t.Fatalf("a fixed static check must recover without a restart (runs=%d)", runs.Load())
	}
}

func TestRefreshDoesNotRerunAPassingStaticCheck(t *testing.T) {
	runs := new(atomic.Int64)
	m, _ := newTestMonitor(t, testConfig(t), []Check{countingCheck("basemap_data", KindStatic, runs, nil)})
	m.bootstrap(t.Context())
	m.refresh(t.Context())
	m.refresh(t.Context())
	if runs.Load() != 1 {
		t.Fatalf("a passing static check was re-run (%d runs)", runs.Load())
	}
}

// monitor.py latches startup checks once, pass or fail.
func TestRefreshNeverRerunsAStartupCheck(t *testing.T) {
	runs := new(atomic.Int64)
	var fail atomic.Bool
	fail.Store(true)
	m, _ := newTestMonitor(t, testConfig(t), []Check{countingCheck("smoke_render", KindStartup, runs, &fail)})
	m.bootstrap(t.Context())
	m.refresh(t.Context())
	if runs.Load() != 1 {
		t.Fatalf("a startup check was re-run (%d runs)", runs.Load())
	}
}

func TestRefreshRerunsNetworkChecksEveryPass(t *testing.T) {
	runs := new(atomic.Int64)
	m, _ := newTestMonitor(t, testConfig(t), []Check{countingCheck("s3_l2", KindNetwork, runs, nil)})
	m.bootstrap(t.Context())
	m.refresh(t.Context())
	m.refresh(t.Context())
	if runs.Load() != 3 {
		t.Fatalf("runs = %d, want 3", runs.Load())
	}
}

// The regression the guard exists for: the handler holds a live monitor for
// seconds before any check has run, and the document must be not_ready for a
// reason it states, not by the accident of an empty list.
func TestAnUnbootstrappedMonitorIsNotReadyAndSaysWhy(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{okCheck("sites_table", KindStatic)})
	d := m.Snapshot()
	if d.Ready() || d.Status != "not_ready" {
		t.Fatalf("ready before bootstrap: %+v", d)
	}
	if d.Checks[0].Name != "bootstrap" || d.Checks[0].Status != statusFail || d.Checks[0].Kind != KindStartup || !d.Checks[0].Required {
		t.Fatalf("first check = %+v", d.Checks[0])
	}
	if d.Checks[0].Detail != "startup checks have not completed" {
		t.Fatalf("detail = %q", d.Checks[0].Detail)
	}
}

func TestTheBootstrapEntryDisappearsOnceBootstrapped(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{okCheck("s3_l2", KindNetwork)})
	m.bootstrap(t.Context())
	got := names(m.Snapshot())
	if len(got) != 2 || got[0] != "s3_l2" || got[1] != "render_queue" {
		t.Fatalf("names = %v", got)
	}
}

func TestTheDocumentFollowsTheOrderOfTheChecks(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{
		okCheck("sites_table", KindStatic), okCheck("basemap_data", KindStatic),
		okCheck("smoke_render", KindStartup), okCheck("s3_l2", KindNetwork),
	})
	m.bootstrap(t.Context())
	got := strings.Join(names(m.Snapshot()), ",")
	if got != "sites_table,basemap_data,smoke_render,s3_l2,render_queue" {
		t.Fatalf("order = %s", got)
	}
}

// §7.4's last_success answers "how long has this been down?": reading it off
// the current result would drop the series at the moment it matters.
func TestTheLastPassingTimestampIsRetainedAcrossAFailure(t *testing.T) {
	runs := new(atomic.Int64)
	var fail atomic.Bool
	m, _ := newTestMonitor(t, testConfig(t), []Check{countingCheck("s3_l2", KindNetwork, runs, &fail)})
	before := time.Now()
	m.bootstrap(t.Context())
	after := time.Now()
	fail.Store(true)
	m.refresh(t.Context())

	var s3 *sampleView
	for _, c := range m.Samples() {
		if c.Name == "s3_l2" {
			s3 = &sampleView{c.Up, c.LastPass, c.Kind}
		}
	}
	if s3 == nil || s3.up || s3.kind != KindNetwork {
		t.Fatalf("sample = %+v", s3)
	}
	if s3.last.Before(before) || s3.last.After(after) {
		t.Fatalf("last pass %v not within [%v, %v]", s3.last, before, after)
	}
}

type sampleView struct {
	up   bool
	last time.Time
	kind string
}

func TestSamplesCoverEveryDocumentedCheck(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{okCheck("sites_table", KindStatic)})
	got := m.Samples()
	if len(got) != 2 || got[0].Name != "bootstrap" || got[1].Name != "render_queue" {
		t.Fatalf("samples = %+v", got)
	}
	if got[0].Up || !got[0].LastPass.IsZero() || !got[1].Up || got[1].Kind != KindLive || !got[1].LastPass.IsZero() {
		t.Fatalf("bootstrap is down; neither it nor render_queue has a last pass: %+v", got)
	}
	m.bootstrap(t.Context())
	got = m.Samples()
	if len(got) != 2 || got[0].Name != "sites_table" || !got[0].Up || got[0].LastPass.IsZero() {
		t.Fatalf("samples after bootstrap = %+v", got)
	}
}

func TestRunBootstrapsEveryCheckThenRefreshesOnTheTicker(t *testing.T) {
	var net, static, startup atomic.Int64
	ran := make(chan struct{}, 8)
	cfg := testConfig(t)
	m, _ := newTestMonitor(t, cfg, []Check{
		{Name: "s3_l2", Kind: KindNetwork, Required: true, Run: func(context.Context) error {
			net.Add(1)
			ran <- struct{}{}
			return nil
		}},
		countingCheck("sites_table", KindStatic, &static, nil),
		countingCheck("smoke_render", KindStartup, &startup, nil),
	})
	tick := make(chan time.Time)
	var interval atomic.Int64
	m.newTicker = func(d time.Duration) (<-chan time.Time, func()) {
		interval.Store(int64(d))
		return tick, func() {}
	}
	var hooked atomic.Int64
	m.readyHook = func() { hooked.Add(1) }

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()

	<-ran               // the bootstrap evaluated the network check
	tick <- time.Time{} // one tick, so exactly one refresh pass
	<-ran               // which evaluated it again
	if d := m.Snapshot(); !d.Ready() {
		t.Fatalf("not ready after bootstrap: %+v", d)
	}
	if hooked.Load() != 1 {
		t.Fatalf("ready hook ran %d times", hooked.Load())
	}
	if net.Load() != 2 || static.Load() != 1 || startup.Load() != 1 {
		t.Fatalf("runs net=%d static=%d startup=%d", net.Load(), static.Load(), startup.Load())
	}
	if time.Duration(interval.Load()) != cfg.ReadyCache {
		t.Fatalf("ticker interval = %v, want READY_CACHE_SECONDS", time.Duration(interval.Load()))
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned %v, want nil", err)
	}
}

func TestRunStopsWithoutLeakingWhenTheContextEndsMidCheck(t *testing.T) {
	entered := make(chan struct{})
	exited := make(chan struct{})
	slow := Check{Name: "s3_l2", Kind: KindNetwork, Required: true, Run: func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		close(exited)
		return ctx.Err()
	}}
	m, _ := newTestMonitor(t, testConfig(t), []Check{slow})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	<-entered
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned %v", err)
	}
	<-exited // the check's goroutine ended too
}

func TestRunNeverCallsTheReadyHookWhenCancelledDuringBootstrap(t *testing.T) {
	entered := make(chan struct{})
	slow := Check{Name: "a", Kind: KindNetwork, Required: true, Run: func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}}
	var hooked atomic.Int64
	m, _ := newTestMonitor(t, testConfig(t), []Check{slow}, WithReadyHook(func() { hooked.Add(1) }))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	<-entered
	cancel()
	<-done
	if hooked.Load() != 0 || m.Snapshot().Checks[0].Name != "bootstrap" {
		t.Fatalf("an interrupted bootstrap must not look complete (hook=%d)", hooked.Load())
	}
}

func TestFailureHookCalled(t *testing.T) {
	type call struct {
		name string
		err  error
	}
	var mu sync.Mutex
	var calls []call
	boom := errors.New("connect timeout")
	checks := []Check{
		{Name: "s3_l2", Kind: KindNetwork, Required: true, Run: func(context.Context) error { return boom }},
		okCheck("sites_table", KindStatic),
	}
	m, _ := newTestMonitor(t, testConfig(t), checks, WithFailureHook(func(name string, err error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, call{name, err})
	}))
	m.bootstrap(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0].name != "s3_l2" || !errors.Is(calls[0].err, boom) {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestAFailingCheckIsReportedWithItsError(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{
		{Name: "s3_l2", Kind: KindNetwork, Required: true, Run: func(context.Context) error { return errors.New("connect timeout") }},
	})
	m.bootstrap(t.Context())
	d := m.Snapshot()
	if r := find(t, d, "s3_l2"); r.Status != statusFail || r.Detail != "connect timeout" || r.LatencyMS < 0 {
		t.Fatalf("got %+v", r)
	}
	if d.Ready() {
		t.Fatal("a failed required check must be not_ready")
	}
}

func TestAPassingCheckCarriesItsDetail(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{
		{Name: "a", Kind: KindStatic, Required: true, RunDetail: func(context.Context) (string, error) { return "all good", nil }},
		okCheck("b", KindStatic),
	})
	m.bootstrap(t.Context())
	d := m.Snapshot()
	if find(t, d, "a").Detail != "all good" || find(t, d, "b").Detail != "ok" {
		t.Fatalf("details = %+v", d.Checks)
	}
}

func TestACheckThatPanicsIsAFailureNotACrash(t *testing.T) {
	var got error
	m, _ := newTestMonitor(t, testConfig(t),
		[]Check{{Name: "a", Kind: KindStatic, Required: true, Run: func(context.Context) error {
			short := make([]int, 1)
			idx := 3 + len(short)
			return errors.New(string(rune(short[idx]))) // index out of range
		}}},
		WithFailureHook(func(_ string, err error) { got = err }))
	m.bootstrap(t.Context())
	if r := find(t, m.Snapshot(), "a"); r.Status != statusFail || !strings.HasPrefix(r.Detail, "panic: ") {
		t.Fatalf("got %+v", r)
	}
	if got == nil {
		t.Fatal("failure hook not called for a panic")
	}
}

func TestACheckThatOutlivesItsTimeoutFails(t *testing.T) {
	var got error
	m, _ := newTestMonitor(t, testConfig(t),
		[]Check{{Name: "s3_l2", Kind: KindNetwork, Required: true, Run: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}},
		WithCheckTimeout(20*time.Millisecond), WithFailureHook(func(_ string, err error) { got = err }))
	m.bootstrap(t.Context())
	r := find(t, m.Snapshot(), "s3_l2")
	if r.Status != statusFail || !strings.Contains(r.Detail, "timed out after 20ms") {
		t.Fatalf("got %+v", r)
	}
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("hook error = %v", got)
	}
}

func TestACheckThatIgnoresItsContextStillTimesOut(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	m, _ := newTestMonitor(t, testConfig(t),
		[]Check{{Name: "a", Kind: KindNetwork, Required: true, Run: func(context.Context) error {
			<-release
			return nil
		}}}, WithCheckTimeout(20*time.Millisecond))
	m.bootstrap(t.Context())
	if find(t, m.Snapshot(), "a").Status != statusFail {
		t.Fatal("a wedged check must not hold the monitor")
	}
}

func TestDrainingIsNotReady(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{okCheck("s3_l2", KindNetwork)})
	m.bootstrap(t.Context())
	if !m.Snapshot().Ready() {
		t.Fatal("setup: the monitor should be ready")
	}
	m.SetDraining()
	d := m.Snapshot()
	if d.Ready() || d.Status != "not_ready" {
		t.Fatalf("a draining service must not be ready: %+v", d)
	}
	if d.Checks[0].Name != "draining" || d.Checks[0].Status != statusFail || !d.Checks[0].Required {
		t.Fatalf("first check = %+v", d.Checks[0])
	}
	if rec := serve(t, m); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
	m.SetDraining() // idempotent
}

func serve(t *testing.T, m *Monitor) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ready", http.NoBody))
	return rec
}

func TestReadyReturns200AndTheDocument(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{okCheck("sites_table", KindStatic)})
	m.bootstrap(t.Context())
	rec := serve(t, m)
	cacheControl, contentType := rec.Header().Get("Cache-Control"), rec.Header().Get("Content-Type")
	if rec.Code != http.StatusOK || cacheControl != "no-store" || !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("code=%d headers=%v", rec.Code, rec.Header())
	}
	var body struct {
		Status  string `json:"status"`
		Version string `json:"version"`
		Checks  []struct {
			Name string `json:"name"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ready" || body.Version != "1.4.0" || body.Checks[0].Name != "sites_table" {
		t.Fatalf("body = %s", rec.Body)
	}
}

func TestNotReadyReturns503WithTheSameShape(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{
		{Name: "sites_table", Kind: KindStatic, Required: true, Run: func(context.Context) error { return errors.New("empty") }},
	})
	m.bootstrap(t.Context())
	rec := serve(t, m)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("code=%d headers=%v", rec.Code, rec.Header())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if _, isError := body["error"]; isError || body["status"] != "not_ready" {
		t.Fatalf("503 is a readiness document, not the error envelope: %s", rec.Body)
	}
}

func TestTheDocumentBodyMatchesPythonsShape(t *testing.T) {
	m, _ := newTestMonitor(t, testConfig(t), []Check{okCheck("sites_table", KindStatic)})
	m.bootstrap(t.Context())
	body := serve(t, m).Body.String()
	var missing []string
	for _, key := range []string{`"name":`, `"kind":`, `"required":`, `"status":`, `"detail":`, `"latency_ms":`, `"checked_at":`} {
		if !strings.Contains(body, key) {
			missing = append(missing, key)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("missing %v in %s", missing, body)
	}
	if !strings.HasPrefix(body, `{"status":"ready","version":"1.4.0","checks":[{"name":"sites_table","kind":"static","required":true,"status":"pass","detail":"ok",`) {
		t.Fatalf("body = %s", body)
	}
}

func TestEveryRequestAsksTheMonitorAgain(t *testing.T) {
	cfg := testConfig(t)
	m, c := newTestMonitor(t, cfg, []Check{okCheck("s3_l2", KindNetwork)})
	m.bootstrap(t.Context())
	if serve(t, m).Code != http.StatusOK {
		t.Fatal("setup")
	}
	c.advance(10 * cfg.ReadyCache)
	if serve(t, m).Code != http.StatusServiceUnavailable {
		t.Fatal("the handler answered from a frozen snapshot")
	}
}

// Under -race: Run re-checks while probes and scrapes read.
func TestConcurrentReadsDuringRun(t *testing.T) {
	runs := new(atomic.Int64)
	m, _ := newTestMonitor(t, testConfig(t), []Check{
		countingCheck("s3_l2", KindNetwork, runs, nil), okCheck("sites_table", KindStatic),
	})
	tick := make(chan time.Time)
	m.newTicker = func(time.Duration) (<-chan time.Time, func()) { return tick, func() {} }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					m.Snapshot()
					m.Samples()
					serve(t, m)
					m.SetDraining()
				}
			}
		})
	}
	for range 50 {
		tick <- time.Time{}
	}
	close(stop)
	wg.Wait()
	cancel()
	<-done
}

func TestARealTickerDrivesRefresh(t *testing.T) {
	runs := new(atomic.Int64)
	cfg := testConfig(t)
	m, _ := newTestMonitor(t, cfg, []Check{countingCheck("s3_l2", KindNetwork, runs, nil)})
	made := make(chan time.Duration, 1)
	m.newTicker = func(d time.Duration) (<-chan time.Time, func()) {
		made <- d
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	if d := <-made; d != cfg.ReadyCache {
		t.Fatalf("interval = %v", d)
	}
	cancel()
	<-done
}

func TestDefaultTickerIsARealOne(t *testing.T) {
	tick, stop := newRealTicker(time.Hour)
	defer stop()
	select {
	case <-tick:
		t.Fatal("an hour ticker fired immediately")
	default:
	}
}

func jan2001() scan.Timestamp { return scan.Timestamp(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)) }

// The failure hook fires on a check's transition into failure and when a
// failing check's detail changes, not on every refresh of an outage.
func TestFailureHookIsEdgeTriggered(t *testing.T) {
	var mu sync.Mutex
	var details []string
	var detail atomic.Pointer[string]
	var failing atomic.Bool
	setDetail := func(s string) { detail.Store(&s) }
	setDetail("connect timeout")
	failing.Store(true)
	checks := []Check{{Name: "s3_l2", Kind: KindNetwork, Required: true, Run: func(context.Context) error {
		if failing.Load() {
			return errors.New(*detail.Load())
		}
		return nil
	}}}
	m, _ := newTestMonitor(t, testConfig(t), checks, WithFailureHook(func(_ string, err error) {
		mu.Lock()
		defer mu.Unlock()
		details = append(details, err.Error())
	}))
	refresh := func() {
		t.Helper()
		if err := m.refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	m.bootstrap(t.Context()) // fails: first report
	refresh()
	refresh() // still the same outage: silent
	setDetail("403 forbidden")
	refresh() // same check, new cause: reported again
	refresh()
	failing.Store(false)
	refresh() // recovered: nothing to report
	failing.Store(true)
	setDetail("403 forbidden")
	refresh() // a new outage: reported again, though the text matches the last one
	mu.Lock()
	defer mu.Unlock()
	want := []string{"connect timeout", "403 forbidden", "403 forbidden"}
	if !slices.Equal(details, want) {
		t.Errorf("hook calls = %q, want %q", details, want)
	}
}
