package pipeline

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/scan"
)

// fakeOverlay is a storm-track overlay whose match the test sets.
type fakeOverlay struct {
	matches, loads atomic.Int32

	mu       sync.Mutex
	match    *scan.Ref // nil: no NST for the scan
	matchErr error
	loadErr  error
	cells    int
	scanned  []scan.Ref // the scans Match was asked about
	named    [][]string // the names each Load was given
}

func (o *fakeOverlay) Match(_ context.Context, ref scan.Ref) (*scan.Ref, error) {
	o.matches.Add(1)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.scanned = append(o.scanned, ref)
	if o.matchErr != nil {
		return nil, o.matchErr
	}
	if o.match == nil {
		return nil, nil //nolint:nilnil // no NST, as the real overlay answers
	}
	m := *o.match
	return &m, nil
}

func (o *fakeOverlay) Load(_ context.Context, m scan.Ref, names []string, dst *scan.Overlays) ([]scan.OverlayStatus, error) {
	o.loads.Add(1)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.named = append(o.named, slices.Clone(names))
	if o.loadErr != nil {
		return nil, o.loadErr
	}
	st := &scan.StormTracks{VolumeTime: m.ScanTime, Cells: make([]scan.StormCell, o.cells)}
	dst.StormTracks = st
	sts := make([]scan.OverlayStatus, len(names))
	for i, n := range names {
		sts[i] = scan.StormTracksStatus(n, m.ScanTime, o.cells, &st.Shown)
	}
	return sts, nil
}

func (o *fakeOverlay) set(fn func(*fakeOverlay)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	fn(o)
}

// nst is an NST object of the given volume time.
func nst(at time.Time) *scan.Ref {
	k := "ATX_NST_" + at.Format("2006_01_02_15_04_05")
	return &scan.Ref{Source: scan.SourceL3, Product: "NST", Identity: k, ScanTime: at, Locator: []string{k}}
}

// newOverlayParts is newParts with a storm-track overlay wired in.
func newOverlayParts(t *testing.T, mods ...func(*config.Config)) (*parts, *fakeOverlay) {
	t.Helper()
	pt := newParts(t, mods...)
	ov := &fakeOverlay{cells: 3}
	WithOverlay(ov, scan.OverlayStormTracks, scan.OverlayStormTrackHistory)(pt.p)
	return pt, ov
}

func withOverlays(names ...string) func(*Request) {
	return func(r *Request) { r.Overlays = names }
}

// TestNoOverlayRequestIsServedAsToday: without overlay= nothing is matched,
// the renderer draws no overlay, the metadata has no overlays member and the
// validator is the one a pipeline without overlays gives (issue #49: output
// byte-identical to today).
func TestNoOverlayRequestIsServedAsToday(t *testing.T) {
	plain := newParts(t)
	want := mustServe(t, plain.p, req())
	pt, ov := newOverlayParts(t)
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	resp := mustServe(t, pt.p, req())
	if ov.matches.Load() != 0 || ov.loads.Load() != 0 {
		t.Errorf("overlay asked %d times, loaded %d", ov.matches.Load(), ov.loads.Load())
	}
	if opts, _, _ := pt.png.seen(); opts.Overlays != (scan.Overlays{}) {
		t.Errorf("renderer got overlays %+v", opts.Overlays)
	}
	if resp.Metadata.Overlays != nil {
		t.Errorf("metadata overlays = %+v", resp.Metadata.Overlays)
	}
	if resp.Validator != want.Validator {
		t.Errorf("validator %q, without overlays %q", resp.Validator, want.Validator)
	}
}

// TestUnknownOverlayIsUnsupported lists the valid names, and nothing is
// fetched.
func TestUnknownOverlayIsUnsupported(t *testing.T) {
	pt, ov := newOverlayParts(t)
	for _, names := range [][]string{{"hail"}, {""}, {"storm_tracks", "probsevere"}, {"Storm_Tracks"}} {
		_, err := pt.p.Serve(t.Context(), req(withOverlays(names...)))
		se := wantCode(t, err, scan.Unsupported)
		if !strings.Contains(se.Detail, "[storm_track_history storm_tracks]") {
			t.Errorf("%q: detail %q does not list the valid names", names, se.Detail)
		}
	}
	if pt.l2.latest.Load() != 0 || ov.matches.Load() != 0 {
		t.Errorf("fetched before validating: %d discoveries, %d matches", pt.l2.latest.Load(), ov.matches.Load())
	}
}

// TestOverlayIsUnsupportedWhenNoneIsConfigured: a pipeline without overlays
// rejects every name.
func TestOverlayIsUnsupportedWhenNoneIsConfigured(t *testing.T) {
	pt := newParts(t)
	_, err := pt.p.Serve(t.Context(), req(withOverlays(scan.OverlayStormTracks)))
	wantCode(t, err, scan.Unsupported)
}

// TestDrawnOverlayReachesTheRendererAndTheMetadata: the loaded tracks are
// drawn, the metadata reports them, and the match was for the served scan.
func TestDrawnOverlayReachesTheRendererAndTheMetadata(t *testing.T) {
	pt, ov := newOverlayParts(t)
	vt := when.Add(-6 * time.Minute)
	ov.set(func(o *fakeOverlay) { o.match = nst(vt) })
	resp := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks)))
	opts, _, _ := pt.png.seen()
	if st := opts.Overlays.StormTracks; st == nil || len(st.Cells) != 3 || !st.VolumeTime.Equal(vt) {
		t.Fatalf("renderer got storm tracks %+v", st)
	}
	got := resp.Metadata.Overlays
	if len(got) != 1 || got[0].Name != scan.OverlayStormTracks || !got[0].Drawn ||
		time.Time(*got[0].VolumeTime) != vt || *got[0].Cells != 3 {
		t.Errorf("metadata overlays = %+v", got)
	}
	// The overlay was matched against the scan being served.
	if ov.scanned[0].Identity != "vol-1" || !ov.scanned[0].ScanTime.Equal(when) {
		t.Errorf("matched against %+v", ov.scanned[0])
	}
}

// TestMissingOverlayIsServedWithoutIt: no NST for the scan still serves the
// scan, says so in the metadata, and loads nothing (owner, issue #49).
func TestMissingOverlayIsServedWithoutIt(t *testing.T) {
	pt, ov := newOverlayParts(t)
	resp := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks)))
	if opts, _, _ := pt.png.seen(); opts.Overlays.StormTracks != nil {
		t.Error("renderer got storm tracks without a match")
	}
	want := []scan.OverlayStatus{{Name: scan.OverlayStormTracks}}
	if !slices.Equal(resp.Metadata.Overlays, want) {
		t.Errorf("metadata overlays = %+v, want %+v", resp.Metadata.Overlays, want)
	}
	if ov.loads.Load() != 0 {
		t.Errorf("loads = %d, want 0", ov.loads.Load())
	}
}

// TestOverlaySetIsPartOfTheCacheKey: with and without the overlay are two
// payloads and two validators; the same overlay request twice is one.
func TestOverlaySetIsPartOfTheCacheKey(t *testing.T) {
	pt, ov := newOverlayParts(t)
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	plain := mustServe(t, pt.p, req())
	with := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks)))
	again := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks, scan.OverlayStormTracks)))
	if with.CacheHit || !again.CacheHit {
		t.Errorf("hits: with overlay %v, again %v; want false, true", with.CacheHit, again.CacheHit)
	}
	if pt.png.calls.Load() != 2 {
		t.Errorf("renders = %d, want 2", pt.png.calls.Load())
	}
	if plain.Validator == with.Validator || with.Validator != again.Validator {
		t.Errorf("validators: plain %q, with %q, again %q", plain.Validator, with.Validator, again.Validator)
	}
}

// TestMatchedNSTIsPartOfTheCacheKey: the scan served without tracks is drawn
// again once its NST is published, under a new validator.
func TestMatchedNSTIsPartOfTheCacheKey(t *testing.T) {
	pt, ov := newOverlayParts(t)
	before := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks)))
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	after := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks)))
	if after.CacheHit || pt.png.calls.Load() != 2 {
		t.Errorf("hit %v, renders %d; want a second render", after.CacheHit, pt.png.calls.Load())
	}
	if before.Validator == after.Validator {
		t.Error("the validator did not change when the NST arrived")
	}
	if !after.Metadata.Overlays[0].Drawn {
		t.Error("the second render did not draw the tracks")
	}
}

// TestOverlayMatchIsCachedForTheDiscoveryTTL: the NST listing is not repeated
// per request, and is repeated once the TTL has passed.
func TestOverlayMatchIsCachedForTheDiscoveryTTL(t *testing.T) {
	pt, ov := newOverlayParts(t, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	r := req(withOverlays(scan.OverlayStormTracks))
	mustServe(t, pt.p, r)
	mustServe(t, pt.p, r)
	if got := ov.matches.Load(); got != 1 {
		t.Errorf("matches = %d, want 1 inside the TTL", got)
	}
	pt.clock.advance(31 * time.Second)
	mustServe(t, pt.p, r)
	if got := ov.matches.Load(); got != 2 {
		t.Errorf("matches = %d, want 2 after the TTL", got)
	}
}

// TestOverlayFailuresFailTheRequest: a listing or a load that fails is the
// request's error, never a render cached without the tracks.
func TestOverlayFailuresFailTheRequest(t *testing.T) {
	pt, ov := newOverlayParts(t)
	r := req(withOverlays(scan.OverlayStormTracks))
	ov.set(func(o *fakeOverlay) { o.matchErr = errors.New("listing failed") })
	if _, err := pt.p.Serve(t.Context(), r); err == nil {
		t.Fatal("a failed match served")
	}
	ov.set(func(o *fakeOverlay) {
		o.matchErr, o.match = nil, nst(when)
		o.loadErr = &scan.Error{Code: scan.DecodeFailed, Detail: "bad NST"}
	})
	_, err := pt.p.Serve(t.Context(), r)
	wantCode(t, err, scan.DecodeFailed)
	ov.set(func(o *fakeOverlay) { o.loadErr = nil })
	if resp := mustServe(t, pt.p, r); resp.CacheHit || !resp.Metadata.Overlays[0].Drawn {
		t.Errorf("after the failure: hit %v, overlays %+v", resp.CacheHit, resp.Metadata.Overlays)
	}
}

// TestOverlayAppliesToGeoJSON: the overlay is format-neutral; the GeoJSON
// renderer gets it as the PNG one does.
func TestOverlayAppliesToGeoJSON(t *testing.T) {
	pt, ov := newOverlayParts(t)
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	mustServe(t, pt.p, req(func(r *Request) { r.Format = "geojson" }, withOverlays(scan.OverlayStormTracks)))
	if opts, _, _ := pt.gj.seen(); opts.Overlays.StormTracks == nil {
		t.Error("the GeoJSON renderer got no storm tracks")
	}
}

// TestOverlayNamesLists the configured overlays, sorted.
func TestOverlayNamesListsTheConfiguredOverlays(t *testing.T) {
	pt, _ := newOverlayParts(t)
	if got := pt.p.OverlayNames(); !slices.Equal(got, []string{scan.OverlayStormTrackHistory, scan.OverlayStormTracks}) {
		t.Errorf("OverlayNames = %v", got)
	}
}

// TestOverlayDecodeFailureIsNotASkippedRung: under require, an incomplete
// scan whose NST fails to decode is the request's 502, not a rung the ladder
// steps over as a volume still being written (tryRung).
func TestOverlayDecodeFailureIsNotASkippedRung(t *testing.T) {
	pt, ov := newOverlayParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	ov.set(func(o *fakeOverlay) {
		o.match = nst(when)
		o.loadErr = &scan.Error{Code: scan.DecodeFailed, Detail: "bad NST"}
	})
	_, err := pt.p.Serve(t.Context(), req(withOverlays(scan.OverlayStormTracks), func(r *Request) { r.Require = scan.RequireSweep }))
	wantCode(t, err, scan.DecodeFailed)
}

// TestAtWithoutTheTracksIsNotFinal: an at= answer that could not draw a
// requested overlay may still change once the product is published, so it
// is not marked immutable; with the tracks drawn it is.
func TestAtWithoutTheTracksIsNotFinal(t *testing.T) {
	for _, drawn := range []bool{false, true} {
		pt, ov := newOverlayParts(t)
		pt.clock.set(atTime.Add(2 * time.Hour))
		ref := archiveVol("arch", true, atTime.Add(-3*time.Minute))
		ref.Superseded = true
		setNewestIn(pt.l2, ref)
		if drawn {
			ov.set(func(o *fakeOverlay) { o.match = nst(ref.ScanTime) })
		}
		plain := mustServe(t, pt.p, atReq(atTime))
		with := mustServe(t, pt.p, atReq(atTime, withOverlays(scan.OverlayStormTracks)))
		if !plain.Final || with.Final != drawn {
			t.Errorf("drawn %v: Final without overlay %v, with %v; want true, %v", drawn, plain.Final, with.Final, drawn)
		}
	}
}

// TestOverlayWorksWithEveryProductAndTilt: the overlay is drawn over a
// velocity scan and over a Level III upper tilt as over the lowest
// reflectivity, matched against the scan actually served, and each pairing
// is its own payload.
func TestOverlayWorksWithEveryProductAndTilt(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(*Request)
	}{
		{"velocity", func(r *Request) { r.Product = "velocity" }},
		{"velocity_geojson", func(r *Request) { r.Product, r.Format = "velocity", "geojson" }},
		{"l3_tilt_2", func(r *Request) { r.Source, r.Tilt = "l3", 2 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			pt, ov := newOverlayParts(t)
			withVelocity(pt)
			ov.set(func(o *fakeOverlay) { o.match = nst(when) })
			plain := mustServe(t, pt.p, req(c.mod))
			with := mustServe(t, pt.p, req(c.mod, withOverlays(scan.OverlayStormTracks)))
			rend := pt.png
			if with.Metadata.Format == "geojson" {
				rend = pt.gj
			}
			if o, _, _ := rend.seen(); o.Overlays.StormTracks == nil {
				t.Error("the renderer got no storm tracks")
			}
			if got := with.Metadata.Overlays; len(got) != 1 || !got[0].Drawn {
				t.Errorf("metadata overlays = %+v", got)
			}
			if with.Metadata.Product != plain.Metadata.Product || with.Metadata.Tilt != plain.Metadata.Tilt {
				t.Errorf("the overlay changed what was served: %s tilt %d, without it %s tilt %d",
					with.Metadata.Product, with.Metadata.Tilt, plain.Metadata.Product, plain.Metadata.Tilt)
			}
			if with.CacheHit || with.Validator == plain.Validator {
				t.Error("the overlay request shared the plain request's payload")
			}
			ov.mu.Lock()
			asked := ov.scanned[len(ov.scanned)-1]
			ov.mu.Unlock()
			if asked.Product != with.Metadata.Product {
				t.Errorf("matched against %s, served %s", asked.Product, with.Metadata.Product)
			}
		})
	}
}

// TestStormTrackNamesShareOneMatchAndOneLoad: storm_tracks and
// storm_track_history are one overlay family, so asking for both lists and
// loads the NST once, and Load is told both names, sorted.
func TestStormTrackNamesShareOneMatchAndOneLoad(t *testing.T) {
	pt, ov := newOverlayParts(t)
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	resp := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks, scan.OverlayStormTrackHistory)))
	if ov.matches.Load() != 1 || ov.loads.Load() != 1 {
		t.Errorf("matches %d, loads %d; want 1 and 1", ov.matches.Load(), ov.loads.Load())
	}
	want := []string{scan.OverlayStormTrackHistory, scan.OverlayStormTracks}
	if !slices.Equal(ov.named[0], want) {
		t.Errorf("Load was given %v, want %v", ov.named[0], want)
	}
	got := resp.Metadata.Overlays
	if len(got) != 2 || got[0].Name != want[0] || got[1].Name != want[1] || !got[0].Drawn || !got[1].Drawn {
		t.Errorf("metadata overlays = %+v", got)
	}
}

// TestEachStormTrackSetIsItsOwnPayload: the forecast tracks, the history and
// both are three payloads and three validators.
func TestEachStormTrackSetIsItsOwnPayload(t *testing.T) {
	pt, ov := newOverlayParts(t)
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	seen := map[string]bool{}
	for _, names := range [][]string{
		{scan.OverlayStormTracks}, {scan.OverlayStormTrackHistory},
		{scan.OverlayStormTracks, scan.OverlayStormTrackHistory}, {scan.OverlayStormTrackHistory, scan.OverlayStormTracks},
	} {
		seen[mustServe(t, pt.p, req(withOverlays(names...))).Validator] = true
	}
	if len(seen) != 3 || pt.png.calls.Load() != 3 {
		t.Errorf("%d validators, %d renders; want 3 and 3", len(seen), pt.png.calls.Load())
	}
}

// TestMissingStormTracksReportEveryName: no NST reports each requested name
// as not drawn.
func TestMissingStormTracksReportEveryName(t *testing.T) {
	pt, _ := newOverlayParts(t)
	resp := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks, scan.OverlayStormTrackHistory)))
	want := []scan.OverlayStatus{{Name: scan.OverlayStormTrackHistory}, {Name: scan.OverlayStormTracks}}
	if !slices.Equal(resp.Metadata.Overlays, want) {
		t.Errorf("metadata overlays = %+v, want %+v", resp.Metadata.Overlays, want)
	}
}

func withTrackLimit(l scan.TrackLimit) func(*Request) {
	return func(r *Request) { r.TrackLimit = &l }
}

// TestTrackLimitNeedsAStormTrackOverlay: track_limit alone, even auto, is
// unsupported, and nothing is fetched (owner, issue #49).
func TestTrackLimitNeedsAStormTrackOverlay(t *testing.T) {
	pt, _ := newOverlayParts(t)
	_, err := pt.p.Serve(t.Context(), req(withTrackLimit(scan.TrackLimit{})))
	se := wantCode(t, err, scan.Unsupported)
	if !strings.Contains(se.Detail, "track_limit") {
		t.Errorf("detail %q", se.Detail)
	}
	if pt.l2.latest.Load() != 0 {
		t.Error("the request reached discovery")
	}
}

// TestTrackLimitReachesTheRendererAndTheMetadata: the limit is the
// renderer's, and the metadata reports the cells it drew.
func TestTrackLimitReachesTheRendererAndTheMetadata(t *testing.T) {
	pt, ov := newOverlayParts(t)
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	pt.png.onDraw = func(o scan.RenderOptions) { o.Overlays.StormTracks.Shown = 2 }
	resp := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks), withTrackLimit(scan.TrackLimit{N: 5})))
	if o, _, _ := pt.png.seen(); o.TrackLimit != (scan.TrackLimit{N: 5}) {
		t.Errorf("renderer got limit %+v", o.TrackLimit)
	}
	if st := resp.Metadata.Overlays[0]; st.Shown == nil || *st.Shown != 2 || *st.Cells != 3 {
		t.Errorf("status %+v, want cells 3 shown 2", st)
	}
}

// TestTrackLimitJoinsTheCacheKeyOnlyWhenNotAuto: auto, sent or not, is one
// payload; all and n are their own.
func TestTrackLimitJoinsTheCacheKeyOnlyWhenNotAuto(t *testing.T) {
	pt, ov := newOverlayParts(t)
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	tracks := withOverlays(scan.OverlayStormTracks)
	none := mustServe(t, pt.p, req(tracks))
	auto := mustServe(t, pt.p, req(tracks, withTrackLimit(scan.TrackLimit{})))
	all := mustServe(t, pt.p, req(tracks, withTrackLimit(scan.TrackLimit{All: true})))
	five := mustServe(t, pt.p, req(tracks, withTrackLimit(scan.TrackLimit{N: 5})))
	if !auto.CacheHit || auto.Validator != none.Validator {
		t.Error("an explicit auto is not the request without track_limit")
	}
	if all.CacheHit || five.CacheHit || all.Validator == none.Validator || five.Validator == all.Validator {
		t.Error("all or n shared a payload")
	}
}

// TestShownSurvivesTheCache: a cache hit reports the cells the render drew,
// copied out of the render's overlay, not read from it later.
func TestShownSurvivesTheCache(t *testing.T) {
	pt, ov := newOverlayParts(t)
	ov.set(func(o *fakeOverlay) { o.match = nst(when) })
	var drawn *scan.StormTracks
	pt.png.onDraw = func(o scan.RenderOptions) { drawn = o.Overlays.StormTracks; drawn.Shown = 2 }
	r := req(withOverlays(scan.OverlayStormTracks))
	mustServe(t, pt.p, r)
	drawn.Shown = 99 // the render's overlay changing afterwards changes nothing
	hit := mustServe(t, pt.p, r)
	if st := hit.Metadata.Overlays[0]; !hit.CacheHit || st.Shown == nil || *st.Shown != 2 {
		t.Errorf("hit %v, status %+v; want a hit reporting shown 2", hit.CacheHit, st)
	}
}
