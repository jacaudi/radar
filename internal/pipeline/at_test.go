package pipeline

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// atTime is the at most tests ask for: ten minutes after when.
var atTime = when.Add(10 * time.Minute)

// atReq is req() asking for the scan at at.
func atReq(at time.Time, mods ...func(*Request)) Request {
	r := req(mods...)
	r.At = &at
	return r
}

// newAtParts is newParts with the clock two hours after at, so the live edge
// (design §4.3 step 2) never applies and every at goes to the archive leg.
func newAtParts(t *testing.T, at time.Time, mods ...func(*config.Config)) *parts {
	t.Helper()
	pt := newParts(t, mods...)
	pt.clock.set(at.Add(2 * time.Hour))
	return pt
}

// archiveVol is an l2 archive object of the req() site that started at start.
func archiveVol(id string, complete bool, start time.Time) *scan.Ref {
	ref := vol(id, 1, complete, start)
	ref.Archive = true
	return &ref
}

func setNewestIn(f *fakeFetcher, ref *scan.Ref) { f.set(func(ff *fakeFetcher) { ff.newestIn = ref }) }

// windowDetail is the step-4 404 detail for an l2 request at at.
func windowDetail(at time.Time) string {
	return "no l2 scan for ATX in the 20 minutes up to " + at.UTC().Format(time.RFC3339)
}

func wantWindowMiss(t *testing.T, err error, want string) {
	t.Helper()
	se := wantCode(t, err, scan.NoRecentScan)
	if se.Detail != want {
		t.Errorf("detail = %q, want %q", se.Detail, want)
	}
}

func wantServed(t *testing.T, f *fakeFetcher, id string) {
	t.Helper()
	if got := f.lastDownloaded().Identity; got != id {
		t.Errorf("served %q, want %q", got, id)
	}
}

func TestNoAtIsUnchanged(t *testing.T) {
	pt := newParts(t)
	setNewestIn(pt.l2, archiveVol("arch", true, when))
	mustServe(t, pt.p, req())
	if n := pt.l2.newestInCalls.Load(); n != 0 {
		t.Errorf("NewestIn calls = %d, want 0", n)
	}
	if _, ok := pt.cache.Get(cacheKey(vol("vol-1", 1, true, when), "png", scan.DefaultRenderOptions(), pt.cfg.GeoJSONMinDBZ)); !ok {
		t.Error("the Latest ref's payload is not cached under the default key")
	}
}

func TestAtFuture(t *testing.T) {
	pt := newParts(t)
	pt.clock.set(when)
	setNewestIn(pt.l2, archiveVol("arch", true, when))
	se := wantCode(t, serveErr(t, pt, atReq(when.Add(61*time.Second))), scan.Unsupported)
	if se.Detail != "at is in the future" {
		t.Errorf("detail = %q", se.Detail)
	}
	if n := pt.l2.newestInCalls.Load() + pt.l2.latest.Load(); n != 0 {
		t.Errorf("%d discovery calls, want 0", n)
	}
}

func TestAtLevel3AndGeoJSON(t *testing.T) {
	t.Run("l3", func(t *testing.T) {
		pt := newAtParts(t, atTime)
		site, _ := sites.Lookup("ATX")
		setNewestIn(pt.l3, &scan.Ref{
			Source: "l3", Site: site, Product: "N0B", RequestedProduct: "N0B",
			Identity: "ATX_N0B_2026_09_18_14_39_07", ScanTime: atTime.Add(-3 * time.Minute),
			UploadedAt: atTime.Add(-3 * time.Minute), Locator: []string{"k"},
		})
		mustServe(t, pt.p, atReq(atTime, func(r *Request) { r.Source = "l3" }))
		wantServed(t, pt.l3, "ATX_N0B_2026_09_18_14_39_07")
		if n, l := pt.l3.newestInCalls.Load(), pt.l3.latest.Load(); n != 1 || l != 0 {
			t.Errorf("NewestIn calls = %d, Latest calls = %d, want 1 and 0", n, l)
		}
	})
	t.Run("geojson with min_dbz", func(t *testing.T) {
		pt := newAtParts(t, atTime)
		ref := archiveVol("arch", true, atTime.Add(-3*time.Minute))
		setNewestIn(pt.l2, ref)
		floor := 25.0
		mustServe(t, pt.p, atReq(atTime, func(r *Request) { r.Format, r.MinDBZ = "geojson", &floor }))
		if n := pt.gj.calls.Load(); n != 1 {
			t.Errorf("geojson renders = %d, want 1", n)
		}
		if _, ok := pt.cache.Get(cacheKey(*ref, "geojson", scan.DefaultRenderOptions(), floor)); !ok {
			t.Error("the archive ref is not cached under the request's format and floor")
		}
	})
}

func TestAtArchiveLegServesNewestIn(t *testing.T) {
	pt := newAtParts(t, atTime)
	ref := archiveVol("arch", false, atTime.Add(-3*time.Minute))
	setNewestIn(pt.l2, ref)
	resp := mustServe(t, pt.p, atReq(atTime))
	if string(resp.Payload) != "PNGDATA" {
		t.Errorf("payload = %q", resp.Payload)
	}
	wantServed(t, pt.l2, "arch")
	pt.l2.mu.Lock()
	from, to := pt.l2.newestInFrom, pt.l2.newestInTo
	pt.l2.mu.Unlock()
	if !from.Equal(atTime.Add(-20*time.Minute)) || !to.Equal(atTime) {
		t.Errorf("NewestIn window = [%v, %v], want [at-20m, at]", from, to)
	}
	if l, h := pt.l2.latest.Load(), pt.l2.historyCalls.Load(); l != 0 || h != 0 {
		t.Errorf("Latest calls = %d, History calls = %d, want 0 and 0", l, h)
	}
	if _, ok := pt.cache.Get(cacheKey(*ref, "png", scan.DefaultRenderOptions(), pt.cfg.GeoJSONMinDBZ)); !ok {
		t.Error("the archive ref is not cached under its own key")
	}
	line := ""
	for l := range strings.SplitSeq(scrape(t, pt.metrics), "\n") {
		if strings.HasPrefix(l, "radar_discovery_duration_seconds_count{") {
			line = l
		}
	}
	if !strings.Contains(line, `source="l2"`) || !strings.HasSuffix(line, " 1") {
		t.Errorf("duration count line = %q, want one l2 listing", line)
	}
}

func TestAtServesVolumeStartingExactlyAtAt(t *testing.T) {
	pt := newAtParts(t, atTime)
	setNewestIn(pt.l2, archiveVol("arch", false, atTime))
	mustServe(t, pt.p, atReq(atTime))
	wantServed(t, pt.l2, "arch")
}

func TestAtRejectsSourceBreakingWindow(t *testing.T) {
	pt := newAtParts(t, atTime)
	setNewestIn(pt.l2, archiveVol("arch", false, atTime.Add(time.Second)))
	wantWindowMiss(t, serveErr(t, pt, atReq(atTime)), windowDetail(atTime))
	if n := pt.l2.download.Load(); n != 0 {
		t.Errorf("%d downloads, want 0", n)
	}
}

func TestAtWindowEdges(t *testing.T) {
	t.Run("20m1s before at is out", func(t *testing.T) {
		pt := newAtParts(t, atTime)
		setNewestIn(pt.l2, archiveVol("arch", false, atTime.Add(-20*time.Minute-time.Second)))
		wantWindowMiss(t, serveErr(t, pt, atReq(atTime)), windowDetail(atTime))
	})
	t.Run("20m before at is in", func(t *testing.T) {
		pt := newAtParts(t, atTime)
		setNewestIn(pt.l2, archiveVol("arch", false, atTime.Add(-20*time.Minute)))
		mustServe(t, pt.p, atReq(atTime))
		wantServed(t, pt.l2, "arch")
	})
}

func TestAtNothingFound(t *testing.T) {
	pt := newAtParts(t, atTime)
	wantWindowMiss(t, serveErr(t, pt, atReq(atTime)), windowDetail(atTime))
}

func TestAtRequireSweepPartialIs404(t *testing.T) {
	pt := newAtParts(t, atTime)
	setNewestIn(pt.l2, archiveVol("arch", true, atTime.Add(-3*time.Minute)))
	pt.l2.set(func(f *fakeFetcher) { f.raysFor = func(scan.Ref) int { return 1 } })
	r := atReq(atTime)
	r.Require = scan.RequireSweep
	wantWindowMiss(t, serveErr(t, pt, r), windowDetail(atTime)+" meets require=sweep")
	if got := servedRung(t, pt, "l2", "sweep", "at"); got != 0 {
		t.Errorf("rung at counted %d on a miss", got)
	}
}

func TestAtRequireVolumeJudgesFile(t *testing.T) {
	r := atReq(atTime)
	r.Require = scan.RequireVolume
	t.Run("incomplete", func(t *testing.T) {
		pt := newAtParts(t, atTime)
		setNewestIn(pt.l2, archiveVol("arch", false, atTime.Add(-3*time.Minute)))
		wantWindowMiss(t, serveErr(t, pt, r), windowDetail(atTime)+" meets require=volume")
		if got := servedRung(t, pt, "l2", "volume", "at"); got != 0 {
			t.Errorf("rung at counted %d on a miss", got)
		}
	})
	t.Run("complete", func(t *testing.T) {
		pt := newAtParts(t, atTime)
		setNewestIn(pt.l2, archiveVol("arch", true, atTime.Add(-3*time.Minute)))
		mustServe(t, pt.p, r)
		wantServed(t, pt.l2, "arch")
		if got := servedRung(t, pt, "l2", "volume", "at"); got != 1 {
			t.Errorf("rung at = %d, want 1", got)
		}
	})
}

func TestAtDecodeFailureIs502WithRequire(t *testing.T) {
	for _, rq := range []scan.Require{"", scan.RequireVolume} {
		t.Run(cmpOrNone(rq), func(t *testing.T) {
			pt := newAtParts(t, atTime)
			setNewestIn(pt.l2, archiveVol("arch", false, atTime.Add(-3*time.Minute)))
			pt.l2.set(func(f *fakeFetcher) {
				f.decodeErrFor = func(scan.Ref) error { return &scan.Error{Code: scan.DecodeFailed, Detail: "x"} }
			})
			r := atReq(atTime)
			r.Require = rq
			wantCode(t, serveErr(t, pt, r), scan.DecodeFailed)
		})
	}
}

func cmpOrNone(rq scan.Require) string {
	if rq == "" {
		return "none"
	}
	return string(rq)
}

func TestAtSingleFlight(t *testing.T) {
	pt := newAtParts(t, atTime)
	setNewestIn(pt.l2, archiveVol("arch", true, atTime.Add(-3*time.Minute)))
	src, site := pt.p.sources["l2"], vol("x", 1, true, when).Site
	const callers = 5
	entered, release := make(chan struct{}, 1), make(chan struct{})
	pt.l2.set(func(f *fakeFetcher) {
		f.onNewestIn = func() {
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
			got[i], _ = pt.p.newestIn(t.Context(), "l2", src, site, testProduct, atWindow(atTime))
		})
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("NewestIn never called")
	}
	// Every caller has started; give them time to reach the flight, which is
	// still held, so each one joins it rather than starting its own.
	for deadline := time.Now().Add(5 * time.Second); started.Load() < callers; {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d callers started", started.Load(), callers)
		}
		runtime.Gosched()
	}
	for range 100 {
		runtime.Gosched()
	}
	// Counted while the flight is held: a caller arriving after release may
	// start a new flight, since nothing is memoised.
	if n := pt.l2.newestInCalls.Load(); n != 1 {
		t.Errorf("NewestIn calls while the flight is held = %d, want 1", n)
	}
	close(release)
	wg.Wait()
	for _, r := range got {
		if r == nil || r.Identity != "arch" {
			t.Errorf("newestIn = %+v, want arch", r)
		}
	}
}

func TestAtFlightKeyedByAt(t *testing.T) {
	pt := newAtParts(t, atTime)
	src, site := pt.p.sources["l2"], vol("x", 1, true, when).Site
	entered, release := make(chan struct{}, 2), make(chan struct{})
	pt.l2.set(func(f *fakeFetcher) {
		f.newestInFor = func(_, to time.Time) *scan.Ref {
			return archiveVol(to.Format(time.RFC3339), true, to.Add(-time.Minute))
		}
		f.onNewestIn = func() {
			entered <- struct{}{}
			<-release
		}
	})
	ats := []time.Time{atTime, atTime.Add(-time.Minute)}
	got := make([]*scan.Ref, len(ats))
	var wg sync.WaitGroup
	for i, at := range ats {
		wg.Go(func() { got[i], _ = pt.p.newestIn(t.Context(), "l2", src, site, testProduct, atWindow(at)) })
	}
	for range ats {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("two windows did not run two flights at once")
		}
	}
	if n := pt.l2.newestInCalls.Load(); n != 2 {
		t.Errorf("NewestIn calls = %d, want 2", n)
	}
	close(release)
	wg.Wait()
	for i, at := range ats {
		if want := at.Format(time.RFC3339); got[i] == nil || got[i].Identity != want {
			t.Errorf("newestIn at %s = %+v, want %s", want, got[i], want)
		}
	}
}

func TestAtFlightApartFromDiscovery(t *testing.T) {
	pt := newAtParts(t, atTime)
	setNewestIn(pt.l2, archiveVol("arch", true, atTime.Add(-3*time.Minute)))
	src, site := pt.p.sources["l2"], vol("x", 1, true, when).Site
	entered, release := make(chan struct{}), make(chan struct{})
	pt.l2.set(func(f *fakeFetcher) {
		f.onNewestIn = func() {
			close(entered)
			<-release
		}
	})
	done := make(chan *scan.Ref, 1)
	go func() {
		ref, _ := pt.p.newestIn(t.Context(), "l2", src, site, testProduct, atWindow(atTime))
		done <- ref
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("NewestIn never called")
	}
	type discovered struct {
		ref *scan.Ref
		err error
	}
	disc := make(chan discovered, 1)
	go func() {
		ref, err := pt.p.discover(t.Context(), "l2", src, site, testProduct)
		disc <- discovered{ref, err}
	}()
	select {
	case d := <-disc:
		if d.err != nil || d.ref == nil || d.ref.Identity != "vol-1" {
			t.Fatalf("discover = %+v, %v, want the Latest ref vol-1", d.ref, d.err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("discover shared the at flight")
	}
	close(release)
	select {
	case r := <-done:
		if r == nil || r.Identity != "arch" {
			t.Errorf("newestIn = %+v, want arch", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("newestIn never returned")
	}
}

// TestAtListingsLeaveDiscoverySlots: a burst of distinct at listings holds at
// most maxConcurrentAtListings discovery slots, so newest-scan discovery still
// runs while they are held.
func TestAtListingsLeaveDiscoverySlots(t *testing.T) {
	pt := newAtParts(t, atTime)
	setNewestIn(pt.l2, archiveVol("arch", true, atTime.Add(-3*time.Minute)))
	src, site := pt.p.sources["l2"], vol("x", 1, true, when).Site
	release := make(chan struct{})
	releaseAll := sync.OnceFunc(func() { close(release) })
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)    // cleanups run last-in first-out:
	t.Cleanup(releaseAll) // release first, so a failed test still winds down
	pt.l2.set(func(f *fakeFetcher) { f.onNewestIn = func() { <-release } })
	const callers = maxConcurrentDiscoveries
	errs := make([]error, callers)
	for i := range callers {
		w := atWindow(atTime.Add(-time.Duration(i) * time.Second))
		wg.Go(func() { _, errs[i] = pt.p.newestIn(t.Context(), "l2", src, site, testProduct, w) })
	}
	eventually(t, "at listings to start", func() bool { return pt.l2.newestInCalls.Load() >= maxConcurrentAtListings })
	for range 100 {
		runtime.Gosched()
	}
	time.Sleep(10 * time.Millisecond)
	if n := pt.l2.newestInCalls.Load(); n != maxConcurrentAtListings {
		t.Errorf("NewestIn calls while held = %d, want %d", n, maxConcurrentAtListings)
	}
	latest := pt.l2.latest.Load()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := pt.p.Serve(ctx, req()); err != nil {
		t.Errorf("Serve while at listings held = %v, want success", err)
	}
	if got := pt.l2.latest.Load(); got <= latest {
		t.Errorf("Latest calls = %d, want > %d", got, latest)
	}
	releaseAll()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("newestIn %d = %v, want nil", i, err)
		}
	}
	if n := pt.l2.newestInCalls.Load(); n != callers {
		t.Errorf("NewestIn calls = %d, want %d", n, callers)
	}
}

func TestAtNewestInErrorNotMemoised(t *testing.T) {
	// A TTL, so a memoised error would be reused.
	pt := newAtParts(t, atTime, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	pt.l2.set(func(f *fakeFetcher) { f.newestInErr = &scan.Error{Code: scan.Internal, Detail: "boom"} })
	err := serveErr(t, pt, atReq(atTime))
	se, ok := errors.AsType[*scan.Error](err)
	if !ok || se.Code != scan.Internal || se.Detail != "boom" {
		t.Fatalf("error = %v, want internal/boom", err)
	}
	pt.l2.set(func(f *fakeFetcher) {
		f.newestInErr = nil
		f.newestIn = archiveVol("arch", true, atTime.Add(-3*time.Minute))
	})
	mustServe(t, pt.p, atReq(atTime))
	if n := pt.l2.newestInCalls.Load(); n != 2 {
		t.Errorf("NewestIn calls = %d, want 2", n)
	}
}

// --- the live edge (design §4.3 step 2); newParts' clock is when+10s ---

// archDecoy gives the archive leg an answer of its own, so a request the live
// edge should have served is caught serving "arch" instead.
func archDecoy(pt *parts, start time.Time) { setNewestIn(pt.l2, archiveVol("arch", true, start)) }

func wantNewestInCalls(t *testing.T, pt *parts, want int32) {
	t.Helper()
	if n := pt.l2.newestInCalls.Load(); n != want {
		t.Errorf("NewestIn calls = %d, want %d", n, want)
	}
}

func TestAtLiveServesNewestSharingCache(t *testing.T) {
	pt := newParts(t)
	archDecoy(pt, when)
	mustServe(t, pt.p, req())
	resp := mustServe(t, pt.p, atReq(when.Add(5*time.Second)))
	if !resp.CacheHit {
		t.Error("at after N did not hit the entry the request without at filled")
	}
	wantNewestInCalls(t, pt, 0)
}

func TestAtEqualToNewestStartIsNewest(t *testing.T) {
	pt := newParts(t)
	archDecoy(pt, when)
	mustServe(t, pt.p, atReq(when))
	wantServed(t, pt.l2, "vol-1")
	wantNewestInCalls(t, pt, 0)
}

func TestAtLiveServesPreviousVolume(t *testing.T) {
	pt := newParts(t)
	archDecoy(pt, when.Add(-2*time.Minute))
	setHistory(pt, vol("P", 3, true, when.Add(-5*time.Minute)), vol("vol-1", 1, true, when))
	mustServe(t, pt.p, atReq(when.Add(-time.Minute)))
	wantServed(t, pt.l2, "P")
	wantNewestInCalls(t, pt, 0)
}

func TestAtLiveServesAbortedPreviousVolume(t *testing.T) {
	at := when.Add(-time.Minute)
	setup := func(t *testing.T) *parts {
		t.Helper()
		pt := newParts(t)
		archDecoy(pt, when.Add(-2*time.Minute))
		setHistory(pt, vol("P", 3, false, when.Add(-5*time.Minute)), vol("vol-1", 1, true, when))
		return pt
	}
	t.Run("no require", func(t *testing.T) {
		pt := setup(t)
		mustServe(t, pt.p, atReq(at))
		wantServed(t, pt.l2, "P")
		wantNewestInCalls(t, pt, 0)
	})
	t.Run("require volume", func(t *testing.T) {
		pt := setup(t)
		r := atReq(at)
		r.Require = scan.RequireVolume
		wantWindowMiss(t, serveErr(t, pt, r), windowDetail(at)+" meets require=volume")
		wantNewestInCalls(t, pt, 0)
	})
}

// TestAtLiveFallsThrough is a regression guard: every case reaches the
// archive leg.
func TestAtLiveFallsThrough(t *testing.T) {
	t.Run("previous volume after at", func(t *testing.T) {
		pt := newParts(t)
		archDecoy(pt, when.Add(-3*time.Minute))
		setHistory(pt, vol("P", 3, true, when.Add(-time.Minute)), vol("vol-1", 1, true, when))
		mustServe(t, pt.p, atReq(when.Add(-2*time.Minute)))
		wantServed(t, pt.l2, "arch")
		wantNewestInCalls(t, pt, 1)
	})
	t.Run("history holds only N", func(t *testing.T) {
		pt := newParts(t)
		archDecoy(pt, when.Add(-3*time.Minute))
		setHistory(pt, vol("vol-1", 1, true, when))
		mustServe(t, pt.p, atReq(when.Add(-time.Minute)))
		wantServed(t, pt.l2, "arch")
		wantNewestInCalls(t, pt, 1)
	})
	t.Run("no newest ref", func(t *testing.T) {
		pt := newParts(t)
		archDecoy(pt, when.Add(-3*time.Minute))
		pt.l2.set(func(f *fakeFetcher) { f.none = true })
		mustServe(t, pt.p, atReq(when.Add(-time.Minute)))
		wantServed(t, pt.l2, "arch")
		wantNewestInCalls(t, pt, 1)
	})
}

func TestAtLiveStepBackErrorReturned(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.historyErr = &scan.Error{Code: scan.Internal, Detail: "boom"} })
	wantCode(t, serveErr(t, pt, atReq(when.Add(-time.Minute))), scan.Internal)
	wantNewestInCalls(t, pt, 0)
}

func TestAtRadarDown(t *testing.T) {
	pt := newParts(t)
	at := when.Add(25 * time.Minute)
	pt.clock.set(at)
	wantWindowMiss(t, serveErr(t, pt, atReq(at)), windowDetail(at))
	if n := pt.l2.download.Load(); n != 0 {
		t.Errorf("%d downloads, want 0: N is outside the window", n)
	}
	wantNewestInCalls(t, pt, 0)
}

func TestAtLiveRequireUsesWindowedLadder(t *testing.T) {
	pt := newParts(t)
	archDecoy(pt, when)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	setHistory(pt, vol("v1", 3, true, when.Add(-5*time.Minute)), vol("vol-1", 1, false, when))
	r := atReq(when.Add(5 * time.Second))
	r.Require = scan.RequireVolume
	mustServe(t, pt.p, r)
	wantServed(t, pt.l2, "v1")
	if got := servedRung(t, pt, "l2", "volume", "history"); got != 1 {
		t.Errorf("history rung = %d, want 1", got)
	}
	wantNewestInCalls(t, pt, 0)
}

func TestAtJustAheadIsNewest(t *testing.T) {
	pt := newParts(t)
	archDecoy(pt, when)
	mustServe(t, pt.p, atReq(when.Add(10*time.Second+59*time.Second)))
	wantServed(t, pt.l2, "vol-1")
	wantNewestInCalls(t, pt, 0)
}

// TestAtOutsideLiveWindowSkipsLiveCalls is a regression guard.
func TestAtOutsideLiveWindowSkipsLiveCalls(t *testing.T) {
	pt := newParts(t)
	pt.clock.set(when.Add(31 * time.Minute))
	archDecoy(pt, when.Add(-time.Minute))
	mustServe(t, pt.p, atReq(when))
	if l, h := pt.l2.latest.Load(), pt.l2.historyCalls.Load(); l != 0 || h != 0 {
		t.Errorf("Latest calls = %d, History calls = %d, want 0 and 0", l, h)
	}
	wantNewestInCalls(t, pt, 1)
}

func TestAtLiveLadderHeldToWindow(t *testing.T) {
	pt := newParts(t)
	archDecoy(pt, when)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	setHistory(pt, vol("v21", 3, true, when.Add(-21*time.Minute)), vol("vol-1", 1, false, when))
	var mu sync.Mutex
	var downloaded []string
	pt.l2.set(func(f *fakeFetcher) {
		f.onDownload = func() {
			mu.Lock()
			defer mu.Unlock()
			downloaded = append(downloaded, pt.l2.lastDownloaded().Identity)
		}
	})
	r := atReq(when.Add(5 * time.Second))
	r.Require = scan.RequireVolume
	wantWindowMiss(t, serveErr(t, pt, r),
		"no l2 scan for ATX in the 20 minutes up to 2026-09-18T14:32:12Z meets require=volume")
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(downloaded, "v21") {
		t.Errorf("downloaded %v, want the volume 21 minutes before at never downloaded", downloaded)
	}
	wantNewestInCalls(t, pt, 0)
}

func TestAtLiveWindowEdgeIsLive(t *testing.T) {
	pt := newParts(t)
	pt.clock.set(when.Add(30 * time.Minute))
	archDecoy(pt, when.Add(-time.Minute))
	mustServe(t, pt.p, atReq(when))
	wantServed(t, pt.l2, "vol-1")
	if l := pt.l2.latest.Load(); l != 1 {
		t.Errorf("Latest calls = %d, want 1", l)
	}
	wantNewestInCalls(t, pt, 0)
}
