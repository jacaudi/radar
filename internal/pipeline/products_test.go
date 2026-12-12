package pipeline

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/source/level3"
)

// withVelocity adds the catalogue's velocity product to the l2 fake source.
func withVelocity(pt *parts) {
	src := pt.p.sources["l2"]
	src.Products = append(slices.Clone(src.Products), "velocity")
	pt.p.sources["l2"] = src
	pt.l2.set(func(f *fakeFetcher) { f.products = append(slices.Clone(f.products), "velocity") })
}

func TestUnknownProductListsTheValidOnes(t *testing.T) {
	pt := newParts(t)
	_, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Product = "N0G" }))
	se := wantCode(t, err, scan.Unsupported)
	if !strings.Contains(se.Detail, `"N0G"`) || !strings.Contains(se.Detail, testProduct) {
		t.Errorf("detail %q does not name the product and the valid ones", se.Detail)
	}
	if pt.l2.latest.Load() != 0 {
		t.Error("an unknown product reached discovery")
	}
}

func TestMinDBZOnANonReflectivityProductIsUnsupported(t *testing.T) {
	pt := newParts(t)
	withVelocity(pt)
	floor := 30.0
	_, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Format, r.Product, r.MinDBZ = "geojson", "velocity", &floor }))
	se := wantCode(t, err, scan.Unsupported)
	if se.Detail != `[min_dbz] is not supported for product "velocity"` {
		t.Errorf("detail %q", se.Detail)
	}
	if pt.l2.latest.Load() != 0 {
		t.Error("the request reached discovery")
	}
}

// Velocity, correlation coefficient and differential reflectivity are not
// floored in dBZ, nor masked by RHO or despeckled: only gates with no data
// (and those past the range limit) are excluded, and the renderers are told
// no floors.
func TestNonReflectivityProductsAreMaskedOnlyWhereThereIsNoData(t *testing.T) {
	for _, format := range []string{"png", "geojson"} {
		t.Run(format, func(t *testing.T) {
			pt := newParts(t)
			withVelocity(pt)
			// Every gate reads -5: below both dBZ floors, so reflectivity would
			// mask all of it.
			pt.l2.set(func(f *fakeFetcher) { f.value = -5 })
			mustServe(t, pt.p, req(func(r *Request) { r.Format, r.Product = format, "velocity" }))
			rend := pt.png
			if format == "geojson" {
				rend = pt.gj
			}
			o, ex, _ := rend.seen()
			if o.Floors != nil {
				t.Errorf("floors %+v, want none", o.Floors)
			}
			if want := []bool{false, false, true}; !slices.Equal(ex, want) {
				t.Errorf("mask %v, want %v (only the 250 km gate, past the range limit)", ex, want)
			}
		})
	}
}

func TestProductsNeverShareAPayload(t *testing.T) {
	pt := newParts(t)
	withVelocity(pt)
	mustServe(t, pt.p, req())
	mustServe(t, pt.p, req(func(r *Request) { r.Product = "velocity" }))
	if n := pt.png.calls.Load(); n != 2 {
		t.Errorf("%d renders for two products of one volume, want 2", n)
	}
	if got := pt.l2.lastDownloaded(); got.Product != "velocity" || got.RequestedProduct != "velocity" {
		t.Errorf("downloaded ref names %q / %q", got.Product, got.RequestedProduct)
	}
}

// A Level II volume that has not reached velocity's cut yet decodes to
// no_recent_scan. Under require the ladder treats that, like a decode failure
// of an incomplete volume, as a volume still being written, and steps back.
func TestRequireStepsBackOverAVolumeWithoutTheFieldYet(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) {
		f.complete = false
		f.raysFor = func(r scan.Ref) int {
			if r.Identity == "v1" {
				return fullRays()
			}
			return 1
		}
		f.decodeErrFor = func(r scan.Ref) error {
			if r.Identity == "vol-1" {
				return &scan.Error{Code: scan.NoRecentScan, Detail: "the volume has not scanned VEL at tilt 1 (0.5°) yet", Err: scan.ErrTiltNotScanned}
			}
			return nil
		}
	})
	setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	mustServe(t, pt.p, reqWith(scan.RequireSweep))
	if id := pt.l2.lastDownloaded().Identity; id != "v1" {
		t.Errorf("served %q, want v1", id)
	}
}

// fieldless sets the l2 fake up as a Level II source at the start of a volume:
// the newest volume, vol-1, is incomplete and has no velocity cut yet; v1
// before it is complete.
func fieldless(t *testing.T) *parts {
	t.Helper()
	pt := newParts(t)
	withVelocity(pt)
	pt.l2.set(func(f *fakeFetcher) {
		f.complete = false
		f.decodeErrFor = func(r scan.Ref) error {
			if r.Identity == "vol-1" {
				return &scan.Error{Code: scan.NoRecentScan, Detail: "the volume has not scanned VEL at tilt 1 (0.5°) yet", Err: scan.ErrTiltNotScanned}
			}
			return nil
		}
	})
	setHistory(pt, vol("v1", 3, true, t0.Add(-5*time.Minute)), vol("vol-1", 1, false, t0))
	return pt
}

// Without require, a product whose cut the newest volume has not reached is
// served from the volume before it: the newest scan of that product. The
// failed snapshot is remembered, so the requests that follow in those seconds
// neither download it again nor render the earlier volume twice.
func TestNewestVolumeWithoutTheFieldServesTheOneBefore(t *testing.T) {
	pt := fieldless(t)
	velocity := func(r *Request) { r.Product = "velocity" }
	resp := mustServe(t, pt.p, req(velocity))
	if id := pt.l2.lastDownloaded().Identity; id != "v1" || resp.CacheHit {
		t.Fatalf("served %q (cache hit %v), want a render of v1", id, resp.CacheHit)
	}
	downloads := pt.l2.download.Load()
	resp = mustServe(t, pt.p, req(velocity))
	if !resp.CacheHit || pt.l2.download.Load() != downloads {
		t.Errorf("second request: cache hit %v, %d more downloads; want a hit and none", resp.CacheHit, pt.l2.download.Load()-downloads)
	}
}

// A complete volume without the field is a real answer, not a step back.
func TestCompleteVolumeWithoutTheFieldIsNoRecentScan(t *testing.T) {
	pt := fieldless(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = true })
	_, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Product = "velocity" }))
	wantCode(t, err, scan.NoRecentScan)
}

// withLevel3Catalogue gives the l3 fake source the real Level III product list
// and tilt catalogue.
func withLevel3Catalogue(pt *parts) {
	l3src := level3.New(nil)
	src := pt.p.sources["l3"]
	src.Products, src.Tilts = l3src.Products(), l3src.Tilts
	pt.p.sources["l3"] = src
	var keys []string
	for _, p := range l3src.Products() {
		keys = append(keys, l3src.Tilts(p)...)
	}
	pt.l3.set(func(f *fakeFetcher) { f.products = keys })
}

// product=correlation_coefficient&tilt=3 on Level III lists and serves N1C,
// the product's tilt-3 key, at tilt 3 (issues #47, #48).
func TestLevel3ProductTiltServesItsKey(t *testing.T) {
	pt := newParts(t)
	withLevel3Catalogue(pt)
	got := mustServe(t, pt.p, l3Req(withTilt(3), func(r *Request) { r.Product = "correlation_coefficient" }))
	if r := pt.l3.lastDownloaded(); r.Product != "N1C" || r.Tilt != 3 {
		t.Errorf("served %s at tilt %d, want N1C at tilt 3", r.Product, r.Tilt)
	}
	if got.Metadata.Tilt != 3 {
		t.Errorf("metadata tilt %d, want 3", got.Metadata.Tilt)
	}
	// Velocity has three Level III tilts.
	_, err := pt.p.Serve(t.Context(), l3Req(withTilt(4), func(r *Request) { r.Product = "velocity" }))
	if se := wantCode(t, err, scan.Unsupported); !strings.Contains(se.Detail, "tilt must be 1 to 3 for l3 product velocity (N0G NAG N1G)") {
		t.Errorf("detail %q", se.Detail)
	}
	// min_dbz is refused for the product, whatever the tilt.
	floor := 20.0
	_, err = pt.p.Serve(t.Context(), l3Req(withTilt(3), func(r *Request) { r.Format, r.Product, r.MinDBZ = "geojson", "correlation_coefficient", &floor }))
	wantCode(t, err, scan.Unsupported)
}

// Level II velocity at a higher tilt whose Doppler cut the newest volume has
// not reached is served from the volume before it, as tilt 1 is.
func TestLevel2VelocityTiltNotScannedServesTheVolumeBefore(t *testing.T) {
	pt := fieldless(t)
	pt.l2.set(failTiltOn("vol-1", notScanned()))
	got := mustServe(t, pt.p, req(withTilt(3), func(r *Request) { r.Product = "velocity" }))
	if r := pt.l2.lastDownloaded(); r.Identity != "v1" || r.Tilt != 3 || got.Metadata.Tilt != 3 {
		t.Errorf("served %s at tilt %d (metadata %d), want v1 at 3", r.Identity, r.Tilt, got.Metadata.Tilt)
	}
}
