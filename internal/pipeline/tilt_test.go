package pipeline

import (
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// Tests of the tilt selector (issue #47).

func withTilt(n int) func(*Request) { return func(r *Request) { r.Tilt = n } }

func l3Req(mods ...func(*Request)) Request {
	return req(append([]func(*Request){func(r *Request) { r.Source = "l3" }}, mods...)...)
}

// notScanned is the error the Level II decoder returns for a tilt the
// volume stopped before.
func notScanned() error {
	return &scan.Error{Code: scan.NoRecentScan, Detail: "the volume has not scanned tilt 3 (1.3°); it has 1=0.5°", Err: scan.ErrTiltNotScanned}
}

// failTiltOn makes the fake decoder refuse a tilted decode of volume id.
func failTiltOn(id string, err error) func(*fakeFetcher) {
	return func(f *fakeFetcher) {
		f.decodeErrFor = func(r scan.Ref) error {
			if r.Identity == id && r.Tilt > 1 {
				return err
			}
			return nil
		}
	}
}

// A request without a tilt keeps today's cache key, and tilt 1 is the same
// request: one render, one validator.
func TestTiltOneIsTheDefaultRequest(t *testing.T) {
	pt := newParts(t)
	first := mustServe(t, pt.p, req())
	second := mustServe(t, pt.p, req(withTilt(1)))
	if !second.CacheHit || second.Validator != first.Validator {
		t.Errorf("tilt=1: hit %v, validator %q vs %q; want the default's entry", second.CacheHit, second.Validator, first.Validator)
	}
	if regexp.MustCompile(`\|t\d+\|`).MatchString(first.Validator) {
		t.Errorf("default validator %q carries a tilt field", first.Validator)
	}
	if got := first.Metadata.Tilt; got != 1 {
		t.Errorf("metadata tilt = %d, want 1", got)
	}
}

// Two tilts never share a payload; the tilt reaches the decoder and the
// metadata.
func TestTiltIsPartOfTheCacheKey(t *testing.T) {
	pt := newParts(t)
	base := mustServe(t, pt.p, req())
	got := mustServe(t, pt.p, req(withTilt(3)))
	if got.CacheHit || got.Validator == base.Validator {
		t.Fatalf("tilt 3: hit %v, same validator %v; want its own entry", got.CacheHit, got.Validator == base.Validator)
	}
	if r := pt.l2.lastDownloaded(); r.Tilt != 3 {
		t.Errorf("decoded ref tilt = %d, want 3", r.Tilt)
	}
	if got.Metadata.Tilt != 3 {
		t.Errorf("metadata tilt = %d, want 3", got.Metadata.Tilt)
	}
	if again := mustServe(t, pt.p, req(withTilt(3))); !again.CacheHit || again.Validator != got.Validator {
		t.Error("a second tilt-3 request is not served from the tilt-3 entry")
	}
}

// Level III selects the tilt's own product key from the catalogue.
func TestLevel3TiltServesItsCatalogueKey(t *testing.T) {
	pt := newParts(t)
	got := mustServe(t, pt.p, l3Req(withTilt(3)))
	r := pt.l3.lastDownloaded()
	if r.Product != "N1B" || r.Tilt != 3 {
		t.Errorf("served %s at tilt %d, want N1B at tilt 3", r.Product, r.Tilt)
	}
	if got.Metadata.Product != "N1B" || got.Metadata.Tilt != 3 {
		t.Errorf("metadata product %q tilt %d, want N1B 3", got.Metadata.Product, got.Metadata.Tilt)
	}
}

// A Level III tilt past the product's catalogue is unsupported, naming the
// range and the keys, before any listing.
func TestLevel3TiltPastTheCatalogueIsUnsupported(t *testing.T) {
	pt := newParts(t)
	_, err := pt.p.Serve(t.Context(), l3Req(withTilt(7)))
	se := wantCode(t, err, scan.Unsupported)
	for _, want := range []string{"tilt must be 1 to 6", "N0B NAB N1B NBB N2B N3B"} {
		if !strings.Contains(se.Detail, want) {
			t.Errorf("detail %q lacks %q", se.Detail, want)
		}
	}
	if n := pt.l3.latest.Load(); n != 0 {
		t.Errorf("Latest called %d times for an unsupported tilt", n)
	}
	// N0Q has one tilt.
	_, err = pt.p.Serve(t.Context(), l3Req(withTilt(2), func(r *Request) { r.Product = "N0Q" }))
	if se := wantCode(t, err, scan.Unsupported); !strings.Contains(se.Detail, "tilt must be 1 to 1") {
		t.Errorf("N0Q detail %q", se.Detail)
	}
}

func TestNegativeTiltIsUnsupported(t *testing.T) {
	pt := newParts(t)
	_, err := pt.p.Serve(t.Context(), req(withTilt(-1)))
	wantCode(t, err, scan.Unsupported)
}

// The newest volume, still being written, has not reached the tilt: the
// newest complete volume before it is served.
func TestTiltNotScannedYetServesTheVolumeBefore(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	pt.l2.set(failTiltOn("vol-1", notScanned()))
	setHistory(pt, vol("v0", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	got := mustServe(t, pt.p, req(withTilt(3)))
	if id := pt.l2.lastDownloaded().Identity; id != "v0" || got.Metadata.Tilt != 3 {
		t.Errorf("served %q at tilt %d, want v0 at tilt 3", id, got.Metadata.Tilt)
	}
}

// With no earlier volume to fall back to, the not-scanned 404 stands.
func TestTiltNotScannedWithNothingBeforeIs404(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	pt.l2.set(failTiltOn("vol-1", notScanned()))
	setHistory(pt, vol("vol-1", 1, false, t0))
	_, err := pt.p.Serve(t.Context(), req(withTilt(3)))
	if se := wantCode(t, err, scan.NoRecentScan); !strings.Contains(se.Detail, "has not scanned tilt 3") {
		t.Errorf("detail %q", se.Detail)
	}
}

// A complete volume without the tilt (the VCP lacks it, or AVSET ended the
// volume early) is the 404 itself: nothing is listed.
func TestTiltMissingFromACompleteVolumeIs404(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(failTiltOn("vol-1", notScanned()))
	_, err := pt.p.Serve(t.Context(), req(withTilt(3)))
	wantCode(t, err, scan.NoRecentScan)
	if n := pt.l2.historyCalls.Load(); n != 0 {
		t.Errorf("History called %d times for a complete volume", n)
	}
}

// require=sweep steps past a newest volume that has not reached the tilt,
// and judges the full circle on the selected tilt's sweep.
func TestRequireSweepStepsPastAnUnscannedTilt(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	pt.l2.set(failTiltOn("vol-1", notScanned()))
	pt.l2.set(func(f *fakeFetcher) { f.rays = fullRays() })
	setHistory(pt, vol("v0", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	got := mustServe(t, pt.p, req(withTilt(3), func(r *Request) { r.Require = scan.RequireSweep }))
	if id := pt.l2.lastDownloaded().Identity; id != "v0" || got.Metadata.Tilt != 3 {
		t.Errorf("served %q at tilt %d, want v0 at tilt 3", id, got.Metadata.Tilt)
	}
}

// at= inside the live window steps back the same way.
func TestTiltAtLiveEdgeServesTheVolumeBefore(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	pt.l2.set(failTiltOn("vol-1", notScanned()))
	setHistory(pt, vol("v0", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	at := pt.clock.Now().UTC().Truncate(time.Second)
	got := mustServe(t, pt.p, req(withTilt(3), func(r *Request) { r.At = &at }))
	if id := pt.l2.lastDownloaded().Identity; id != "v0" || got.Metadata.Tilt != 3 {
		t.Errorf("served %q at tilt %d, want v0 at tilt 3", id, got.Metadata.Tilt)
	}
}

// The poller publishes the lowest tilt only, so a tilted request discovers.
func TestTiltedRequestDoesNotUseThePublishedScan(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now().Add(-100*time.Second), true)
	mustServe(t, pt.p, req(withTilt(2)))
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1", got)
	}
}

// A snapshot known not to have reached the tilt is not downloaded and
// decoded again by the next request (review finding 1): the not-scanned
// answer is remembered per snapshot and tilt.
func TestUnscannedSnapshotIsDecodedOnce(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	var tries atomic.Int32
	pt.l2.set(func(f *fakeFetcher) {
		f.decodeErrFor = func(r scan.Ref) error {
			if r.Identity == "vol-1" && r.Tilt > 1 {
				tries.Add(1)
				return notScanned()
			}
			return nil
		}
	})
	setHistory(pt, vol("v0", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	for range 3 {
		if id := mustServe(t, pt.p, req(withTilt(3))).Metadata; id.Tilt != 3 {
			t.Fatalf("metadata tilt %d", id.Tilt)
		}
	}
	if n := tries.Load(); n != 1 {
		t.Errorf("the unscanned snapshot was decoded %d times, want 1", n)
	}
	// The same volume grown by a chunk is a new snapshot and is tried again.
	pt.l2.set(func(f *fakeFetcher) { f.locator = []string{"k", "k2"} })
	mustServe(t, pt.p, req(withTilt(3)))
	if n := tries.Load(); n != 2 {
		t.Errorf("after a new chunk: decoded %d times, want 2", n)
	}
}

// require=sweep on a complete volume that lacks the tilt (AVSET) is the 404
// itself: a complete volume is never stepped past for a missing tilt.
func TestRequireSweepOnACompleteVolumeWithoutTheTiltIs404(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(failTiltOn("vol-1", notScanned()))
	setHistory(pt, vol("v0", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, true, t0))
	_, err := pt.p.Serve(t.Context(), req(withTilt(3), func(r *Request) { r.Require = scan.RequireSweep }))
	wantCode(t, err, scan.NoRecentScan)
	if id := pt.l2.lastDownloaded().Identity; id != "vol-1" {
		t.Errorf("downloaded %q, want only vol-1", id)
	}
}

// A tilted render is not remembered as the target's full-circle snapshot,
// and a tilted require=sweep does not try the lowest tilt's memory (review
// finding 4).
func TestTiltedRendersStayOutOfTheFullSnapshotMemory(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.rays = fullRays() })
	mustServe(t, pt.p, req(withTilt(3)))
	site, _ := sites.Lookup("ATX")
	if _, ok := pt.p.lastFull(discKey{source: "l2", site: site.Code, product: testProduct}); ok {
		t.Error("a tilt-3 render was recorded as the full-circle snapshot")
	}
}

// A tilted require=sweep does not try the earlier snapshot the lowest tilt
// remembered (review finding 4): it steps back through History instead.
func TestTiltedRequireSweepSkipsTheLowestTiltsMemory(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) {
		f.complete = false
		f.raysFor = func(r scan.Ref) int {
			if r.Identity == "vol-1" && len(r.Locator) == 2 {
				return 1 // the grown snapshot is a partial sweep
			}
			return fullRays()
		}
	})
	sweep := func(r *Request) { r.Require = scan.RequireSweep }
	mustServe(t, pt.p, req(sweep)) // remembers vol-1 at one chunk as full
	pt.l2.set(func(f *fakeFetcher) { f.locator = []string{"k", "k2"} })
	setHistory(pt, vol("v0", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 2, false, t0))
	mustServe(t, pt.p, req(withTilt(3), sweep))
	if r := pt.l2.lastDownloaded(); r.Identity != "v0" {
		t.Errorf("served %q with %d chunks, want v0 from History", r.Identity, len(r.Locator))
	}
}
