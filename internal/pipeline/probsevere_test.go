package pipeline

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// fakeProbSevere is a ProbSevere overlay that always matches one file.
type fakeProbSevere struct{ matches, loads atomic.Int32 }

func (o *fakeProbSevere) Match(_ context.Context, ref scan.Ref) (*scan.Ref, error) {
	o.matches.Add(1)
	t := ref.ScanTime.Add(-2 * time.Minute)
	k := "ProbSevere/" + t.Format("20060102_150405")
	return &scan.Ref{Source: "mrms", Identity: k, ScanTime: t, Locator: []string{k}}, nil
}

func (o *fakeProbSevere) Load(_ context.Context, m scan.Ref, names []string, dst *scan.Overlays) ([]scan.OverlayStatus, error) {
	o.loads.Add(1)
	ps := &scan.ProbSevere{ValidTime: m.ScanTime, Product: "ProbSevere 3.0", Objects: make([]scan.ProbSevereObject, 4)}
	dst.ProbSevere = ps
	sts := make([]scan.OverlayStatus, len(names))
	for i, n := range names {
		sts[i] = scan.ProbSevereStatus(n, ps.ValidTime, ps.Product, &ps.InView, &ps.Shown)
	}
	return sts, nil
}

// newProbSevereParts wires both overlays, as cmd/radar does.
func newProbSevereParts(t *testing.T) (*parts, *fakeOverlay, *fakeProbSevere) {
	t.Helper()
	pt, st := newOverlayParts(t)
	ps := &fakeProbSevere{}
	WithOverlay(ps, scan.OverlayProbSevere)(pt.p)
	return pt, st, ps
}

func withProbMin(m scan.ProbMin) func(*Request) {
	return func(r *Request) { r.ProbMin = &m }
}

// TestProbMinNeedsTheProbSevereOverlay: prob_min alone, or with storm tracks
// only, even auto, is unsupported, and nothing is fetched (issue #50).
func TestProbMinNeedsTheProbSevereOverlay(t *testing.T) {
	pt, _, ps := newProbSevereParts(t)
	for _, names := range [][]string{nil, {scan.OverlayStormTracks}} {
		_, err := pt.p.Serve(t.Context(), req(withOverlays(names...), withProbMin(scan.ProbMin{})))
		se := wantCode(t, err, scan.Unsupported)
		if !strings.Contains(se.Detail, "[prob_min] needs overlay=prob_severe") {
			t.Errorf("%v: detail %q", names, se.Detail)
		}
	}
	if pt.l2.latest.Load() != 0 || ps.matches.Load() != 0 {
		t.Error("the request reached discovery")
	}
}

// TestProbSevereReachesTheRendererAndTheMetadata: the threshold is the
// renderer's, and the metadata reports the file and the counts the renderer
// set, copied out so a cache hit reports them too.
func TestProbSevereReachesTheRendererAndTheMetadata(t *testing.T) {
	pt, _, _ := newProbSevereParts(t)
	var drawn *scan.ProbSevere
	pt.png.onDraw = func(o scan.RenderOptions) { drawn = o.Overlays.ProbSevere; drawn.InView, drawn.Shown = 3, 2 }
	r := req(withOverlays(scan.OverlayProbSevere), withProbMin(scan.ProbMin{Set: true, N: 50}))
	resp := mustServe(t, pt.p, r)
	if o, _, _ := pt.png.seen(); o.ProbMin != (scan.ProbMin{Set: true, N: 50}) {
		t.Errorf("renderer got threshold %+v", o.ProbMin)
	}
	drawn.InView, drawn.Shown = 99, 99
	hit := mustServe(t, pt.p, r)
	for _, got := range []Response{resp, hit} {
		st := got.Metadata.Overlays[0]
		if st.Name != scan.OverlayProbSevere || !st.Drawn || st.Objects == nil || *st.Objects != 3 || st.Shown == nil || *st.Shown != 2 ||
			st.ValidTime == nil || !time.Time(*st.ValidTime).Equal(when.Add(-2*time.Minute)) || *st.Product != "ProbSevere 3.0" {
			t.Errorf("status %+v", st)
		}
	}
	if !hit.CacheHit {
		t.Error("the second request was not a hit")
	}
}

// TestProbMinJoinsTheCacheKeyOnlyWhenNotAuto: auto, sent or not, is one
// payload; every explicit threshold its own.
func TestProbMinJoinsTheCacheKeyOnlyWhenNotAuto(t *testing.T) {
	pt, _, _ := newProbSevereParts(t)
	ov := withOverlays(scan.OverlayProbSevere)
	none := mustServe(t, pt.p, req(ov))
	auto := mustServe(t, pt.p, req(ov, withProbMin(scan.ProbMin{})))
	zero := mustServe(t, pt.p, req(ov, withProbMin(scan.ProbMin{Set: true})))
	thirty := mustServe(t, pt.p, req(ov, withProbMin(scan.ProbMin{Set: true, N: 30})))
	if !auto.CacheHit || auto.Validator != none.Validator {
		t.Error("an explicit auto is not the request without prob_min")
	}
	if zero.CacheHit || thirty.CacheHit || zero.Validator == none.Validator || thirty.Validator == zero.Validator || thirty.Validator == none.Validator {
		t.Error("explicit thresholds shared a payload")
	}
}

// TestBothOverlaysTogether: storm tracks and ProbSevere are matched and
// loaded once each, drawn together, and reported in name order.
func TestBothOverlaysTogether(t *testing.T) {
	pt, st, ps := newProbSevereParts(t)
	st.set(func(o *fakeOverlay) { o.match = nst(when) })
	resp := mustServe(t, pt.p, req(withOverlays(scan.OverlayStormTracks, scan.OverlayProbSevere)))
	if st.loads.Load() != 1 || ps.loads.Load() != 1 {
		t.Errorf("loads: storm tracks %d, ProbSevere %d", st.loads.Load(), ps.loads.Load())
	}
	if o, _, _ := pt.png.seen(); o.Overlays.StormTracks == nil || o.Overlays.ProbSevere == nil {
		t.Errorf("renderer got %+v", o.Overlays)
	}
	if sts := resp.Metadata.Overlays; len(sts) != 2 || sts[0].Name != scan.OverlayProbSevere || sts[1].Name != scan.OverlayStormTracks {
		t.Errorf("statuses %+v", sts)
	}
}
