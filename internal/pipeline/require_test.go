package pipeline

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// vol is an l2 volume of the req() site with n locator entries.
func vol(id string, n int, complete bool, at time.Time) scan.Ref {
	site, _ := sites.Lookup("ATX")
	loc := make([]string, n)
	for i := range loc {
		loc[i] = fmt.Sprintf("k%d", i)
	}
	return scan.Ref{
		Source: "l2", Site: site, Product: testProduct, RequestedProduct: testProduct,
		Identity: id, ScanTime: at, UploadedAt: at, Complete: complete, Locator: loc,
	}
}

var (
	t0 = when
	t1 = when.Add(5 * time.Minute)
	t2 = when.Add(10 * time.Minute)
)

// stepEnv is a pipeline whose l2 history is hist, with the l2 source and the
// req() site ready for stepBackRef.
type stepEnv struct {
	*parts

	src  Source
	site sites.Site
}

func newStepEnv(t *testing.T, hist []scan.Ref, mods ...func(*config.Config)) stepEnv {
	t.Helper()
	pt := newParts(t, mods...)
	pt.l2.set(func(f *fakeFetcher) { f.history = hist })
	site, _ := sites.Lookup("ATX")
	return stepEnv{parts: pt, src: pt.p.sources["l2"], site: site}
}

func (e stepEnv) step(t *testing.T, rejected scan.Ref) *scan.Ref {
	t.Helper()
	ref, err := e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, rejected)
	if err != nil {
		t.Fatalf("stepBackRef: %v", err)
	}
	return ref
}

func wantStep(t *testing.T, got *scan.Ref, id string, locators int) {
	t.Helper()
	if got == nil || got.Identity != id || len(got.Locator) != locators {
		t.Fatalf("step-back = %+v, want %s with %d locators", got, id, locators)
	}
}

func TestStepBackPicksNewestComplete(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 1, false, t1)})
	wantStep(t, e.step(t, vol("v2", 1, false, t1)), "v1", 3)
	if got := e.l2.historyCalls.Load(); got != 1 {
		t.Errorf("History calls = %d, want 1", got)
	}
}

func TestStepBackServesRejectedVolumeOnceComplete(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 4, true, t1)})
	wantStep(t, e.step(t, vol("v2", 2, false, t1)), "v2", 4)
}

func TestStepBackExcludesRejectedSnapshot(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 4, true, t1)})
	wantStep(t, e.step(t, vol("v2", 4, true, t1)), "v1", 3)
	e2 := newStepEnv(t, []scan.Ref{vol("v2", 4, true, t1)})
	if got := e2.step(t, vol("v2", 4, true, t1)); got != nil {
		t.Fatalf("step-back = %+v, want nil", got)
	}
}

func TestStepBackMemoIsPerTarget(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 1, false, t1)})
	rej := vol("v2", 1, false, t1)
	wantStep(t, e.step(t, rej), "v1", 3)
	e.l3.set(func(f *fakeFetcher) { f.history = []scan.Ref{vol("w1", 2, true, t0), vol("v2", 1, false, t1)} })
	got, err := e.p.stepBackRef(t.Context(), "l3", e.p.sources["l3"], e.site, "N0Q", rej)
	if err != nil {
		t.Fatal(err)
	}
	wantStep(t, got, "w1", 2) // not the l2 memo for the same rejected identity
	if n := e.l3.historyCalls.Load(); n != 1 {
		t.Errorf("l3 History calls = %d, want 1", n)
	}
}

func TestStepBackNone(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, false, t0), vol("v2", 1, false, t1)})
	if got := e.step(t, vol("v2", 1, false, t1)); got != nil {
		t.Fatalf("step-back = %+v, want nil", got)
	}
	e2 := newStepEnv(t, nil)
	if got := e2.step(t, vol("v2", 1, false, t1)); got != nil {
		t.Fatalf("empty history: step-back = %+v, want nil", got)
	}
}

func TestStepBackMemoReusedForSameVolume(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 1, false, t1)})
	wantStep(t, e.step(t, vol("v2", 1, false, t1)), "v1", 3)
	wantStep(t, e.step(t, vol("v2", 2, false, t1)), "v1", 3)
	if got := e.l2.historyCalls.Load(); got != 1 {
		t.Errorf("History calls = %d, want 1", got)
	}
}

func TestStepBackMemoNotReusedForOtherVolume(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 1, false, t1)})
	wantStep(t, e.step(t, vol("v2", 1, false, t1)), "v1", 3)
	e.l2.set(func(f *fakeFetcher) { f.history = []scan.Ref{vol("v2", 5, true, t1), vol("v3", 1, false, t2)} })
	wantStep(t, e.step(t, vol("v3", 1, false, t2)), "v2", 5)
	if got := e.l2.historyCalls.Load(); got != 2 {
		t.Errorf("History calls = %d, want 2", got)
	}
}

func TestStepBackNoneExpires(t *testing.T) {
	ttl := func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second }
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, false, t0), vol("v2", 1, false, t1)}, ttl)
	rej := vol("v2", 1, false, t1)
	calls := func(want int32) {
		t.Helper()
		if got := e.l2.historyCalls.Load(); got != want {
			t.Fatalf("History calls = %d, want %d", got, want)
		}
	}
	if e.step(t, rej) != nil {
		t.Fatal("want nil")
	}
	calls(1)
	e.step(t, rej)
	calls(1) // reused within the TTL
	e.clock.advance(31 * time.Second)
	e.step(t, rej)
	calls(2) // expired
	e.step(t, vol("v3", 1, false, t2))
	calls(3) // another volume lists at once

	e0 := newStepEnv(t, []scan.Ref{vol("v1", 3, false, t0)})
	e0.step(t, rej)
	e0.step(t, rej)
	if got := e0.l2.historyCalls.Load(); got != 2 {
		t.Errorf("DISCOVERY_TTL=0: History calls = %d, want 2 (a none is never reused)", got)
	}
}

func TestStepBackStaleUsesStaleTTL(t *testing.T) {
	stale := vol("v2", 1, false, t1)
	stale.Fallback = scan.FallbackStale
	hist := []scan.Ref{vol("v1", 3, false, t0), stale}
	e := newStepEnv(t, hist, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	rej := vol("v2", 1, false, t1)
	e.step(t, rej)
	e.clock.advance(5 * time.Minute)
	e.step(t, rej)
	if got := e.l2.historyCalls.Load(); got != 1 {
		t.Fatalf("at +5m History calls = %d, want 1", got)
	}
	e.clock.advance(6 * time.Minute)
	e.step(t, rej)
	if got := e.l2.historyCalls.Load(); got != 2 {
		t.Fatalf("at +11m History calls = %d, want 2", got)
	}

	e0 := newStepEnv(t, hist)
	e0.step(t, rej)
	e0.step(t, rej)
	if got := e0.l2.historyCalls.Load(); got != 2 {
		t.Errorf("DISCOVERY_TTL=0 stale none: History calls = %d, want 2", got)
	}
}

func TestHistoryErrorIsNotMemoised(t *testing.T) {
	// A TTL, so a memoised error stored as "none" would be reused (Review Focus 5).
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0)}, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	e.l2.set(func(f *fakeFetcher) { f.historyErr = &scan.Error{Code: scan.Internal, Detail: "boom"} })
	rej := vol("v2", 1, false, t1)
	_, err := e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, rej)
	se, ok := errors.AsType[*scan.Error](err)
	if !ok || se.Code != scan.Internal || se.Detail != "boom" {
		t.Fatalf("error = %v, want internal/boom", err)
	}
	e.l2.set(func(f *fakeFetcher) { f.historyErr = nil })
	wantStep(t, e.step(t, rej), "v1", 3)
	if got := e.l2.historyCalls.Load(); got != 2 {
		t.Errorf("History calls = %d, want 2", got)
	}
}

func TestStepBackSingleFlight(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 1, false, t1)})
	entered, release := make(chan struct{}, 1), make(chan struct{})
	e.l2.set(func(f *fakeFetcher) {
		f.onHistory = func() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
	})
	var wg sync.WaitGroup
	got := make([]*scan.Ref, 10)
	for i := range got {
		wg.Go(func() {
			got[i], _ = e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, vol("v2", 1, false, t1))
		})
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("History never called")
	}
	close(release)
	wg.Wait()
	for _, r := range got {
		wantStep(t, r, "v1", 3)
	}
	if n := e.l2.historyCalls.Load(); n != 1 {
		t.Errorf("History calls = %d, want 1", n)
	}
}

func TestHistoryFlightDoesNotShareDiscoveryKey(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 1, false, t1)})
	entered, release := make(chan struct{}), make(chan struct{})
	e.l2.set(func(f *fakeFetcher) {
		f.onHistory = func() {
			close(entered)
			<-release
		}
	})
	done := make(chan *scan.Ref, 1)
	go func() {
		ref, _ := e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, vol("v2", 1, false, t1))
		done <- ref
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("History never called")
	}
	ref, err := e.p.discover(t.Context(), "l2", e.src, e.site, testProduct)
	if err != nil || ref == nil || ref.Identity != "vol-1" {
		t.Fatalf("discover = %+v, %v, want the Latest ref vol-1", ref, err)
	}
	if got := e.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1", got)
	}
	close(release)
	select {
	case r := <-done:
		wantStep(t, r, "v1", 3)
	case <-time.After(5 * time.Second):
		t.Fatal("stepBackRef never returned")
	}
}

func TestStepBackCountsDiscoveryMetrics(t *testing.T) {
	newest := vol("v2", 1, false, t1)
	newest.Fallback = scan.FallbackRotation
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), newest})
	e.step(t, vol("v2", 1, false, t1))
	line := ""
	for l := range strings.SplitSeq(scrape(t, e.metrics), "\n") {
		if strings.HasPrefix(l, "radar_discovery_duration_seconds_count{") {
			line = l
		}
	}
	if !strings.Contains(line, `source="l2"`) || !strings.HasSuffix(line, " 1") {
		t.Errorf("duration count line = %q", line)
	}
	if got := e.hooked.all(); len(got) != 1 || got[0] != [3]string{"l2", "ATX", "rotation"} {
		t.Errorf("hook calls = %v", got)
	}
}

func TestStepBackMapsStayBounded(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 1, false, t1)})
	for i := 1; i <= 100; i++ {
		e.step(t, vol("v2", i, false, t1))
		full := vol("v2", i, true, t1)
		e.p.recordFull(full)
	}
	e.p.mu.Lock()
	defer e.p.mu.Unlock()
	if len(e.p.steps) != 1 || len(e.p.fullSnap) != 1 {
		t.Errorf("len(steps)=%d len(fullSnap)=%d, want 1 and 1", len(e.p.steps), len(e.p.fullSnap))
	}
}

func TestResponseCarriesSpans360(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.rays = fullRays() })
	miss := mustServe(t, pt.p, req())
	hit := mustServe(t, pt.p, req())
	if !miss.Spans360 || !hit.Spans360 || !hit.CacheHit {
		t.Fatalf("miss.Spans360=%v hit.Spans360=%v hit.CacheHit=%v", miss.Spans360, hit.Spans360, hit.CacheHit)
	}
	pt2 := newParts(t) // default rays: 1, not a full sweep
	if r := mustServe(t, pt2.p, req()); r.Spans360 {
		t.Fatal("a one-ray sweep reported Spans360")
	}
}

func TestRenderRecordsFullSnapshotOnly(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req()) // one ray: partial
	if _, ok := pt.p.lastFull(discKey{"l2", "ATX", testProduct}); ok {
		t.Fatal("a partial render was recorded")
	}
	pt.l2.set(func(f *fakeFetcher) { f.rays, f.locator = fullRays(), []string{"k", "k2"} })
	mustServe(t, pt.p, req())
	got, ok := pt.p.lastFull(discKey{"l2", "ATX", testProduct})
	if !ok || got.Identity != "vol-1" || len(got.Locator) != 2 {
		t.Fatalf("lastFull = %+v, %v", got, ok)
	}
}

func TestFullSnapshotNeverMovesBackwards(t *testing.T) {
	pt := newParts(t)
	site, _ := sites.Lookup("ATX") // as at pipeline_test.go:924
	k := discKey{"l2", site.Code, testProduct}
	newer := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v2", ScanTime: when.Add(5 * time.Minute), Locator: []string{"a", "b"}}
	older := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v1", ScanTime: when, Locator: []string{"a", "b", "c"}}
	shorter := newer
	shorter.Locator = []string{"a"}
	longer := newer
	longer.Locator = []string{"a", "b", "c"}
	pt.p.recordFull(newer)
	pt.p.recordFull(older)   // older volume: ignored
	pt.p.recordFull(shorter) // same volume, shorter locator: ignored
	if got, _ := pt.p.lastFull(k); got.Identity != "v2" || len(got.Locator) != 2 {
		t.Fatalf("moved backwards: %+v", got)
	}
	pt.p.recordFull(longer)
	if got, _ := pt.p.lastFull(k); len(got.Locator) != 3 {
		t.Fatalf("did not advance: %+v", got)
	}
}

func TestFullSnapshotConcurrentWrites(t *testing.T) {
	// A fresh pipeline, so the memory starts empty and every write races.
	// Run with -race (task test does); the survivor is always `longer`.
	pt := newParts(t)
	site, _ := sites.Lookup("ATX")
	k := discKey{"l2", site.Code, testProduct}
	older := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v1", ScanTime: when, Locator: []string{"a", "b", "c"}}
	newer := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v2", ScanTime: when.Add(5 * time.Minute), Locator: []string{"a", "b"}}
	longer := newer
	longer.Locator = []string{"a", "b", "c"}
	var wg sync.WaitGroup
	for i := range 60 {
		wg.Go(func() { pt.p.recordFull([]scan.Ref{older, newer, longer}[i%3]) })
	}
	wg.Wait()
	if got, _ := pt.p.lastFull(k); got.Identity != "v2" || len(got.Locator) != 3 {
		t.Fatalf("after concurrent writes: %+v", got)
	}
}
