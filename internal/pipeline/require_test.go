package pipeline

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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
	ref, err := e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, rejected, window{})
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
	if n := e.l2.historyN.Load(); n != 2 {
		t.Errorf("History asked for %d volumes, want 2", n)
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
	got, err := e.p.stepBackRef(t.Context(), "l3", e.p.sources["l3"], e.site, "N0Q", rej, window{})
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
	_, err := e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, rej, window{})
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
	const callers = 10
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
	var started atomic.Int32
	var wg sync.WaitGroup
	got := make([]*scan.Ref, callers)
	for i := range got {
		wg.Go(func() {
			started.Add(1)
			got[i], _ = e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, vol("v2", 1, false, t1), window{})
		})
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("History never called")
	}
	// Release only once every caller is in or about to join the flight, so a
	// missing flight shows as extra History calls and not as a lucky memo hit.
	for deadline := time.Now().Add(5 * time.Second); started.Load() < callers; {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d callers started", started.Load(), callers)
		}
		runtime.Gosched()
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
		ref, _ := e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, vol("v2", 1, false, t1), window{})
		done <- ref
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("History never called")
	}
	type discovered struct {
		ref *scan.Ref
		err error
	}
	disc := make(chan discovered, 1)
	go func() {
		ref, err := e.p.discover(t.Context(), "l2", e.src, e.site, testProduct)
		disc <- discovered{ref, err}
	}()
	select {
	case d := <-disc:
		if d.err != nil || d.ref == nil || d.ref.Identity != "vol-1" {
			t.Fatalf("discover = %+v, %v, want the Latest ref vol-1", d.ref, d.err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("discover shared the History flight")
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

func TestCacheKeyTagsArchiveRefs(t *testing.T) {
	r := vol("20261130-161708", 1, true, t0)
	chunk := cacheKey(r, "png", scan.DefaultRenderOptions(), 20)
	r.Archive = true
	arch := cacheKey(r, "png", scan.DefaultRenderOptions(), 20)
	if chunk == arch || !strings.Contains(arch, "|a1|") || !strings.Contains(chunk, "|n1|") {
		t.Fatalf("keys %q / %q", chunk, arch)
	}
}

// Spec §4.5 / gate M1: an archive render never enters the rung-2 memory.
func TestArchiveRenderLeavesFullSnapshotUnchanged(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.raysFor = func(scan.Ref) int { return fullRays() } })
	ref := vol("20261130-161708", 1, true, t0)
	ref.Archive = true
	k := refKey(ref)
	if _, ok := pt.p.lastFull(k); ok {
		t.Fatal("the memory was set before any render")
	}
	resp, err := pt.p.serveRef(t.Context(), Request{}, pt.p.sources["l2"], pt.png, ref, scan.DefaultRenderOptions(), pt.cfg.GeoJSONMinDBZ, "png")
	if err != nil {
		t.Fatalf("serveRef: %v", err)
	}
	if !resp.Spans360 {
		t.Fatal("the archive render did not span 360, so the test proves nothing")
	}
	if got, ok := pt.p.lastFull(k); ok {
		t.Fatalf("an archive render entered the rung-2 memory: %+v", got)
	}
}

// --- the ladder (design §4.2-4.4) ---

func reqWith(rq scan.Require, mods ...func(*Request)) Request {
	r := req(mods...)
	r.Require = rq
	return r
}

// servedRung is the radar_require_served_total value for one label set, or 0.
func servedRung(t *testing.T, pt *parts, source, require, rung string) int {
	t.Helper()
	for l := range strings.SplitSeq(scrape(t, pt.metrics), "\n") {
		if !strings.HasPrefix(l, "radar_require_served_total{") ||
			!strings.Contains(l, `source="`+source+`"`) ||
			!strings.Contains(l, `require="`+require+`"`) ||
			!strings.Contains(l, `rung="`+rung+`"`) {
			continue
		}
		var n int
		if _, err := fmt.Sscan(l[strings.LastIndex(l, " ")+1:], &n); err != nil {
			t.Fatalf("metric line %q: %v", l, err)
		}
		return n
	}
	return 0
}

func serveErr(t *testing.T, pt *parts, r Request) error {
	t.Helper()
	_, err := pt.p.Serve(t.Context(), r)
	if err == nil {
		t.Fatal("Serve succeeded, want an error")
	}
	return err
}

func setHistory(pt *parts, h ...scan.Ref) { pt.l2.set(func(f *fakeFetcher) { f.history = h }) }

func TestNoRequireIsUnchanged(t *testing.T) {
	pt := newParts(t) // rays 1: partial
	setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, true, t0))
	resp := mustServe(t, pt.p, req())
	if string(resp.Payload) != "PNGDATA" || pt.l2.lastDownloaded().Identity != "vol-1" {
		t.Fatalf("payload %q, downloaded %q", resp.Payload, pt.l2.lastDownloaded().Identity)
	}
	if n := pt.l2.historyCalls.Load(); n != 0 {
		t.Errorf("History calls = %d, want 0", n)
	}
	ref := vol("vol-1", 1, true, t0)
	ref.Product = testProduct
	if _, ok := pt.cache.Get(cacheKey(ref, "png", scan.DefaultRenderOptions(), pt.cfg.GeoJSONMinDBZ)); !ok {
		t.Error("the Latest ref's payload is not cached under the default key")
	}
	if strings.Contains(scrape(t, pt.metrics), "radar_require_served_total") {
		t.Error("a request without require created a radar_require_served series")
	}
}

func TestRequireVolumeSkipsIncompleteNewest(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	resp := mustServe(t, pt.p, reqWith(scan.RequireVolume))
	if !resp.Metadata.Complete {
		t.Error("served an incomplete volume")
	}
	if id := pt.l2.lastDownloaded().Identity; id != "v1" || pt.l2.download.Load() != 1 {
		t.Errorf("downloaded %q (%d downloads), want only v1", id, pt.l2.download.Load())
	}
	if got := servedRung(t, pt, "l2", "volume", "history"); got != 1 {
		t.Errorf("history rung = %d, want 1", got)
	}
}

func TestRequireVolumeServesRejectedOnceComplete(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 2, true, t0))
	resp := mustServe(t, pt.p, reqWith(scan.RequireVolume))
	got := pt.l2.lastDownloaded()
	if !resp.Metadata.Complete || got.Identity != "vol-1" || len(got.Locator) != 2 {
		t.Fatalf("served %s/%d complete=%v, want the finished vol-1", got.Identity, len(got.Locator), resp.Metadata.Complete)
	}
}

func TestRequireSweepNewestFull(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.rays = fullRays() })
	mustServe(t, pt.p, reqWith(scan.RequireSweep))
	if n := pt.l2.historyCalls.Load(); n != 0 {
		t.Errorf("History calls = %d, want 0", n)
	}
	if got := servedRung(t, pt, "l2", "sweep", "newest"); got != 1 {
		t.Errorf("newest rung = %d, want 1", got)
	}
}

// growFrom1To2 records a full 1-entry snapshot, then makes the newest ref a
// 2-entry partial view of the same volume.
func growFrom1To2(t *testing.T, pt *parts) {
	t.Helper()
	pt.l2.set(func(f *fakeFetcher) { f.rays = fullRays() })
	mustServe(t, pt.p, req())
	pt.l2.set(func(f *fakeFetcher) {
		f.locator = []string{"k", "k2"}
		f.raysFor = func(r scan.Ref) int {
			if len(r.Locator) == 2 {
				return 1
			}
			return fullRays()
		}
	})
}

func TestRequireSweepEarlierSnapshot(t *testing.T) {
	pt := newParts(t)
	growFrom1To2(t, pt)
	resp := mustServe(t, pt.p, reqWith(scan.RequireSweep))
	if !resp.CacheHit || !resp.Spans360 {
		t.Errorf("hit=%v spans360=%v, want the remembered full snapshot from the cache", resp.CacheHit, resp.Spans360)
	}
	if n := pt.l2.historyCalls.Load(); n != 0 {
		t.Errorf("History calls = %d, want 0", n)
	}
	if got := servedRung(t, pt, "l2", "sweep", "earlier_snapshot"); got != 1 {
		t.Errorf("earlier_snapshot rung = %d, want 1", got)
	}
}

func TestRequireSweepFallsToHistory(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) {
		f.complete = false
		f.raysFor = func(r scan.Ref) int {
			if r.Identity == "v1" {
				return fullRays()
			}
			return 1
		}
	})
	setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	mustServe(t, pt.p, reqWith(scan.RequireSweep))
	if id := pt.l2.lastDownloaded().Identity; id != "v1" {
		t.Errorf("served %q, want v1", id)
	}
	if got := servedRung(t, pt, "l2", "sweep", "history"); got != 1 {
		t.Errorf("history rung = %d, want 1", got)
	}
}

func TestRequireSweepNeverServesPartial(t *testing.T) {
	pt := newParts(t) // every ref is one ray
	setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, true, t0))
	se := wantCode(t, serveErr(t, pt, reqWith(scan.RequireSweep)), scan.NoRecentScan)
	if se.Detail != "no l2 scan for ATX meets require=sweep" {
		t.Errorf("detail = %q", se.Detail)
	}
	for _, rung := range []string{"newest", "earlier_snapshot", "history"} {
		if got := servedRung(t, pt, "l2", "sweep", rung); got != 0 {
			t.Errorf("rung %s counted %d on a failure", rung, got)
		}
	}
}

func TestRequireDecodeFailure(t *testing.T) {
	failVol1 := func(err error) func(*fakeFetcher) {
		return func(f *fakeFetcher) {
			f.raysFor = func(r scan.Ref) int {
				if r.Identity == "v1" {
					return fullRays()
				}
				return 1
			}
			f.decodeErrFor = func(r scan.Ref) error {
				if r.Identity == "vol-1" {
					return err
				}
				return nil
			}
		}
	}
	decodeFailed := &scan.Error{Code: scan.DecodeFailed, Detail: "x"}

	t.Run("incomplete newest falls through", func(t *testing.T) {
		pt := newParts(t)
		pt.l2.set(failVol1(decodeFailed))
		pt.l2.set(func(f *fakeFetcher) { f.complete = false })
		setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
		mustServe(t, pt.p, reqWith(scan.RequireSweep))
		if id := pt.l2.lastDownloaded().Identity; id != "v1" {
			t.Errorf("served %q, want v1", id)
		}
	})
	t.Run("complete newest is a real failure", func(t *testing.T) {
		pt := newParts(t)
		pt.l2.set(failVol1(decodeFailed))
		setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, true, t0))
		se := wantCode(t, serveErr(t, pt, reqWith(scan.RequireSweep)), scan.DecodeFailed)
		if se.Detail != "x" {
			t.Errorf("detail = %q", se.Detail)
		}
	})
	t.Run("other errors are never swallowed", func(t *testing.T) {
		pt := newParts(t)
		pt.l2.set(failVol1(&scan.Error{Code: scan.Internal, Detail: "y"}))
		pt.l2.set(func(f *fakeFetcher) { f.complete = false })
		setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
		se := wantCode(t, serveErr(t, pt, reqWith(scan.RequireSweep)), scan.Internal)
		if se.Detail != "y" {
			t.Errorf("detail = %q", se.Detail)
		}
	})
}

func TestRequireLevel3ServesNewest(t *testing.T) {
	pt := newParts(t)
	pt.l3.set(func(f *fakeFetcher) { f.rays = fullRays() })
	for _, rq := range []scan.Require{scan.RequireSweep, scan.RequireVolume} {
		mustServe(t, pt.p, reqWith(rq, func(r *Request) { r.Source = "l3" }))
		if got := servedRung(t, pt, "l3", string(rq), "newest"); got != 1 {
			t.Errorf("l3 %s newest = %d, want 1", rq, got)
		}
	}
	if n := pt.l3.historyCalls.Load(); n != 0 {
		t.Errorf("l3 History calls = %d, want 0", n)
	}
}

func TestRequireRungsUseRequestOptions(t *testing.T) {
	t.Run("rung 2 renders and caches under the request's PNG options", func(t *testing.T) {
		pt := newParts(t)
		growFrom1To2(t, pt)
		wide := func(r *Request) { r.Opts.Width = 1200; r.SuppliedPNGParams = []string{"width"} }
		resp := mustServe(t, pt.p, reqWith(scan.RequireSweep, wide))
		if o, _, _ := pt.png.seen(); o.Width != 1200 {
			t.Errorf("rendered at width %d, want 1200", o.Width)
		}
		if resp.CacheHit {
			t.Error("served the default-options entry as a hit")
		}
		opts := scan.DefaultRenderOptions()
		opts.Width = 1200
		ref := vol("vol-1", 1, true, t0)
		ref.Product = testProduct
		if _, ok := pt.cache.Get(cacheKey(ref, "png", opts, pt.cfg.GeoJSONMinDBZ)); !ok {
			t.Error("no entry under the request's own key")
		}
		if got := servedRung(t, pt, "l2", "sweep", "earlier_snapshot"); got != 1 {
			t.Errorf("earlier_snapshot rung = %d, want 1", got)
		}
	})
	t.Run("rung 3 renders and caches under the request's GeoJSON floor", func(t *testing.T) {
		pt := newParts(t)
		pt.l2.set(func(f *fakeFetcher) {
			f.raysFor = func(r scan.Ref) int {
				if r.Identity == "v1" {
					return fullRays()
				}
				return 1
			}
		})
		v1 := vol("v1", 3, true, t0.Add(-5*time.Minute))
		setHistory(pt, v1, vol("vol-1", 1, true, t0))
		mustServe(t, pt.p, reqWith(scan.RequireSweep, func(r *Request) {
			r.Format = "geojson"
			m := 35.0
			r.MinDBZ = &m
		}))
		if o, _, _ := pt.gj.seen(); o.Floors == nil || o.Floors.MinDBZ != 35 {
			t.Errorf("render floors = %+v, want MinDBZ 35", o.Floors)
		}
		if _, ok := pt.cache.Get(cacheKey(v1, "geojson", scan.DefaultRenderOptions(), 35)); !ok {
			t.Error("no entry for v1 under the request's key")
		}
		if got := servedRung(t, pt, "l2", "sweep", "history"); got != 1 {
			t.Errorf("history rung = %d, want 1", got)
		}
	})
}

func TestRequireUsesPublishedRef(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	pt.l2.set(func(f *fakeFetcher) { f.rays = fullRays() })
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now().Add(-10*time.Second), true)
	mustServe(t, pt.p, reqWith(scan.RequireSweep))
	if n := pt.l2.latest.Load(); n != 0 {
		t.Errorf("Latest calls = %d, want 0", n)
	}
	if got := servedRung(t, pt, "l2", "sweep", "newest"); got != 1 {
		t.Errorf("newest rung = %d, want 1", got)
	}
}

// --- listing memo: each caller picks for its own rejected snapshot (design §4.4) ---

func TestRequireLadderPicksPerCaller(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) {
		f.complete = false
		f.raysFor = func(r scan.Ref) int {
			if r.Identity == "v1" {
				return fullRays()
			}
			return 1
		}
	})
	setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 2, true, t0))
	mustServe(t, pt.p, reqWith(scan.RequireVolume))
	if got := pt.l2.lastDownloaded(); got.Identity != "vol-1" || len(got.Locator) != 2 {
		t.Fatalf("volume request served %s/%d, want vol-1/2", got.Identity, len(got.Locator))
	}
	// The newest ref is now the finished vol-1/2, which is a partial sweep.
	pt.l2.set(func(f *fakeFetcher) { f.complete, f.locator = true, []string{"k", "k2"} })
	resp := mustServe(t, pt.p, reqWith(scan.RequireSweep))
	if got := pt.l2.lastDownloaded(); got.Identity != "v1" || !resp.Spans360 {
		t.Fatalf("sweep request served %s (spans360=%v), want v1", got.Identity, resp.Spans360)
	}
}

func TestStepBackJoinerPicksForItsOwnSnapshot(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, true, t0), vol("v2", 4, true, t1)})
	entered, release := make(chan struct{}), make(chan struct{})
	e.l2.set(func(f *fakeFetcher) {
		f.onHistory = func() {
			close(entered)
			<-release
		}
	})
	type result struct {
		ref *scan.Ref
		err error
	}
	call := func(rej scan.Ref) chan result {
		ch := make(chan result, 1)
		go func() {
			ref, err := e.p.stepBackRef(t.Context(), "l2", e.src, e.site, testProduct, rej, window{})
			ch <- result{ref, err}
		}()
		return ch
	}
	leader := call(vol("v2", 2, false, t1))
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("History never called")
	}
	joiner := call(vol("v2", 4, true, t1))
	runtime.Gosched()
	close(release)
	for name, ch := range map[string]chan result{"leader": leader, "joiner": joiner} {
		select {
		case r := <-ch:
			if r.err != nil {
				t.Fatalf("%s: %v", name, r.err)
			}
			if name == "leader" {
				wantStep(t, r.ref, "v2", 4)
			} else {
				wantStep(t, r.ref, "v1", 3)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s never returned", name)
		}
	}
}

func TestStepBackListingServesAlternatingRejected(t *testing.T) {
	ttl := func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second }
	e := newStepEnv(t, []scan.Ref{vol("v1", 3, false, t0), vol("v2", 1, false, t1)}, ttl)
	for range 5 {
		if e.step(t, vol("v1", 3, false, t0)) != nil || e.step(t, vol("v2", 1, false, t1)) != nil {
			t.Fatal("want no step-back")
		}
	}
	if got := e.l2.historyCalls.Load(); got != 1 {
		t.Errorf("History calls = %d, want 1 for callers alternating between two listed volumes", got)
	}
}

func TestRequireRungThreeAsksForTwoVolumes(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	setHistory(pt, vol("v0", 3, true, t0.Add(-10*time.Minute)), vol("v1", 1, false, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	se := wantCode(t, serveErr(t, pt, reqWith(scan.RequireVolume)), scan.NoRecentScan)
	if se.Detail != "no l2 scan for ATX meets require=volume" {
		t.Errorf("detail = %q", se.Detail)
	}
	if n := pt.l2.historyN.Load(); n != 2 {
		t.Errorf("History asked for %d volumes, want 2", n)
	}
	if got := pt.l2.download.Load(); got != 0 {
		t.Errorf("%d downloads, want 0: the third-newest volume is out of reach", got)
	}
}

// --- the time window (at= design §4.3 step 2.2) ---

func TestWindowContains(t *testing.T) {
	for _, tm := range []time.Time{{}, t0, t2.Add(time.Hour)} {
		if !(window{}).contains(tm) {
			t.Errorf("the zero window does not contain %v", tm)
		}
	}
	w := window{notBefore: t0, notAfter: t1}
	for tm, want := range map[time.Time]bool{
		t0: true, t1: true, t0.Add(-time.Second): false, t1.Add(time.Second): false,
	} {
		if got := w.contains(tm); got != want {
			t.Errorf("[t0, t1].contains(%v) = %v, want %v", tm, got, want)
		}
	}
}

func TestPickStepBackHonoursWindow(t *testing.T) {
	refs := []scan.Ref{vol("a", 3, true, t0), vol("c", 3, true, t2)}
	rejected := vol("b", 1, false, t1)
	if got := pickStepBack(refs, rejected, window{notBefore: t0.Add(-scan.StaleAfter), notAfter: t1}); got == nil || got.Identity != "a" {
		t.Errorf("[t0-20m, t1]: picked %+v, want a (t0)", got)
	}
	if got := pickStepBack(refs, rejected, window{notBefore: t1, notAfter: t1}); got != nil {
		t.Errorf("[t1, t1]: picked %+v, want nil", got)
	}
	if got := pickStepBack(refs, rejected, window{}); got == nil || got.Identity != "c" {
		t.Errorf("zero window: picked %+v, want c (t2)", got)
	}
}

// serveWindowed runs the ladder for require=volume on the incomplete newest
// ref vol-1 at when, bounded by the 20 minutes up to at.
func serveWindowed(t *testing.T, e stepEnv, at time.Time) (Response, error) {
	t.Helper()
	n := vol("vol-1", 1, false, when)
	w := window{notBefore: at.Add(-scan.StaleAfter), notAfter: at}
	return e.p.serveRequire(t.Context(), reqWith(scan.RequireVolume), "l2", e.src, e.p.renderers["png"], e.site, testProduct, n, scan.DefaultRenderOptions(), e.cfg.GeoJSONMinDBZ, "png", w)
}

func TestServeRequireWindowFloor(t *testing.T) {
	at := when.Add(15 * time.Minute)
	t.Run("21 minutes before at is out", func(t *testing.T) {
		e := newStepEnv(t, []scan.Ref{vol("p", 3, true, when.Add(-6*time.Minute)), vol("vol-1", 1, false, when)})
		_, err := serveWindowed(t, e, at)
		se := wantCode(t, err, scan.NoRecentScan)
		if want := "no l2 scan for ATX in the 20 minutes up to 2026-09-18T14:47:07Z meets require=volume"; se.Detail != want {
			t.Errorf("detail = %q, want %q", se.Detail, want)
		}
		if n := e.l2.download.Load(); n != 0 {
			t.Errorf("%d downloads (last %q), want 0", n, e.l2.lastDownloaded().Identity)
		}
	})
	t.Run("19 minutes before at is in", func(t *testing.T) {
		e := newStepEnv(t, []scan.Ref{vol("p", 3, true, when.Add(-4*time.Minute)), vol("vol-1", 1, false, when)})
		if _, err := serveWindowed(t, e, at); err != nil {
			t.Fatalf("serveRequire: %v", err)
		}
		if id := e.l2.lastDownloaded().Identity; id != "p" {
			t.Errorf("served %q, want p", id)
		}
		if got := servedRung(t, e.parts, "l2", "volume", "history"); got != 1 {
			t.Errorf("history rung = %d, want 1", got)
		}
	})
}

func TestServeRequireWindowCeiling(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("vol-1", 1, false, when), vol("late", 3, true, when.Add(10*time.Minute))})
	_, err := serveWindowed(t, e, when.Add(time.Minute))
	wantCode(t, err, scan.NoRecentScan)
	if n := e.l2.download.Load(); n != 0 {
		t.Errorf("%d downloads (last %q), want 0: late starts after at", n, e.l2.lastDownloaded().Identity)
	}
}

func TestServeRequireWindowPicksOlderInWindow(t *testing.T) {
	e := newStepEnv(t, []scan.Ref{vol("p", 3, true, when.Add(-4*time.Minute)), vol("late", 3, true, when.Add(10*time.Minute))})
	if _, err := serveWindowed(t, e, when.Add(time.Minute)); err != nil {
		t.Fatalf("serveRequire: %v", err)
	}
	if id, n := e.l2.lastDownloaded().Identity, e.l2.download.Load(); id != "p" || n != 1 {
		t.Errorf("downloaded %q (%d downloads), want only p", id, n)
	}
	if got := servedRung(t, e.parts, "l2", "volume", "history"); got != 1 {
		t.Errorf("history rung = %d, want 1", got)
	}
}

func TestServeRequireWindowSkipsNewestOutside(t *testing.T) {
	n := vol("vol-1", 1, true, when)
	e := newStepEnv(t, []scan.Ref{n})
	w := window{notBefore: when.Add(time.Minute), notAfter: when.Add(21 * time.Minute)}
	_, err := e.p.serveRequire(t.Context(), reqWith(scan.RequireVolume), "l2", e.src, e.p.renderers["png"], e.site, testProduct, n, scan.DefaultRenderOptions(), e.cfg.GeoJSONMinDBZ, "png", w)
	se := wantCode(t, err, scan.NoRecentScan)
	if want := "no l2 scan for ATX in the 20 minutes up to 2026-09-18T14:53:07Z meets require=volume"; se.Detail != want {
		t.Errorf("detail = %q, want %q", se.Detail, want)
	}
	if n := e.l2.download.Load(); n != 0 {
		t.Errorf("%d downloads (last %q), want 0: the complete newest started before the window", n, e.l2.lastDownloaded().Identity)
	}
}
