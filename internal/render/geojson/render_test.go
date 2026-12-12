package geojson

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/clutter"
	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

var _ pipeline.Renderer = (*Renderer)(nil)

const (
	clipKM   = 230
	minRHO   = 0.85
	vmin     = 5.0
	vmax     = 75.0
	speckle  = 10
	floorDBZ = 20.0
)

var defaultLevels = []float64{20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75}

// pyDoc is the Python service's GeoJSON for a reference id.
type pyDoc struct {
	Features []struct {
		Properties json.RawMessage `json:"properties"`
	} `json:"features"`
	Metadata json.RawMessage `json:"metadata"`
}

func f32sOf(b []byte) []float32 {
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(uint32(b[i*4]) | uint32(b[i*4+1])<<8 | uint32(b[i*4+2])<<16 | uint32(b[i*4+3])<<24)
	}
	return out
}

func f64sOf(b []byte) []float64 {
	out := make([]float64, len(b)/8)
	for i := range out {
		var u uint64
		for k := range 8 {
			u |= uint64(b[i*8+k]) << (8 * k)
		}
		out[i] = math.Float64frombits(u)
	}
	return out
}

func pythonDoc(tb testing.TB, id string) pyDoc {
	tb.Helper()
	var doc pyDoc
	if err := json.Unmarshal(readRef(tb, id+"/python.geojson.gz"), &doc); err != nil {
		tb.Fatal(err)
	}
	return doc
}

// referenceScan rebuilds the decoded sweep Python produced for a reference id
// (before the range clip), with the site from the Python GeoJSON's metadata.
func referenceScan(tb testing.TB, id string) *scan.DecodedScan {
	tb.Helper()
	var meta struct {
		NRays      int       `json:"nrays"`
		NGates     int       `json:"ngates"`
		FirstGateM float64   `json:"first_gate_m"`
		SpacingM   float64   `json:"gate_spacing_m"`
		Lat        float64   `json:"lat"`
		Lon        float64   `json:"lon"`
		ScanTime   time.Time `json:"scan_time"`
		VCP        int       `json:"vcp"`
		Product    string    `json:"product"`
		Source     string    `json:"source"`
		Complete   bool      `json:"complete"`
		Fixed      float64   `json:"fixed_angle"`
	}
	if err := json.Unmarshal(readRef(tb, id+"/decoded.json"), &meta); err != nil {
		tb.Fatal(err)
	}
	var py struct {
		Site    string `json:"site"`
		ICAO    string `json:"icao"`
		Product string `json:"product"`
	}
	if err := json.Unmarshal(pythonDoc(tb, id).Metadata, &py); err != nil {
		tb.Fatal(err)
	}
	d := &scan.DecodedScan{
		Site:       sites.Site{Code: py.Site, ICAO: py.ICAO, Lat: meta.Lat, Lon: meta.Lon},
		Source:     meta.Source,
		Product:    py.Product,
		ScanTime:   meta.ScanTime,
		VCP:        meta.VCP,
		Complete:   meta.Complete,
		RadarLat:   meta.Lat,
		RadarLon:   meta.Lon,
		Azimuth:    f64sOf(readRef(tb, id+"/az.f64")),
		Elevation:  f64sOf(readRef(tb, id+"/el.f64")),
		FirstGateM: meta.FirstGateM, GateSpacingM: meta.SpacingM, NGates: meta.NGates,
		ElevationDeg: meta.Fixed,
		REF:          f32sOf(readRef(tb, id+"/ref.f32.gz")),
	}
	d.RequestedProduct = d.Product
	if hasRef(id + "/rho.f32.gz") {
		d.RHO = f32sOf(readRef(tb, id+"/rho.f32.gz"))
	}
	if len(d.Azimuth) != meta.NRays || len(d.REF) != meta.NRays*meta.NGates {
		tb.Fatalf("%s: %d rays, %d REF values, want %d x %d", id, len(d.Azimuth), len(d.REF), meta.NRays, meta.NGates)
	}
	return d
}

func hasRef(path string) bool {
	_, err := os.Stat(filepath.Join("..", "..", "..", "testdata", "reference", path))
	return err == nil
}

// clippedScan is the scan as the pipeline hands it to a renderer: clipped to
// 230 km and masked with the given dBZ floor.
func clippedScan(tb testing.TB, id string, floor float64) (*scan.DecodedScan, []bool, scan.RenderOptions) {
	tb.Helper()
	d := referenceScan(tb, id)
	render.ClipToRange(d, clipKM)
	excluded, err := clutter.Mask(tb.Context(), d, floor, minRHO, speckle, true)
	if err != nil {
		tb.Fatal(err)
	}
	opts := scan.DefaultRenderOptions()
	opts.Floors = &scan.MaskFloors{MinDBZ: floor, MinRHO: minRHO}
	return d, excluded, opts
}

func newRenderer() *Renderer { return New(defaultLevels, 1, vmin, vmax) }

func renderDoc(tb testing.TB, r *Renderer, d *scan.DecodedScan, ex []bool, opts scan.RenderOptions) (doc collection, payload []byte, bbox []float64) {
	tb.Helper()
	payload, bbox, err := r.Render(tb.Context(), d, ex, opts)
	if err != nil {
		tb.Fatal(err)
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		tb.Fatalf("payload is not JSON: %v", err)
	}
	return doc, payload, bbox
}

// defaultRenders memoises defaultRender, one entry per reference scan.
var defaultRenders struct {
	mu sync.Mutex
	m  map[string]*defaultRendered
}

type defaultRendered struct {
	d       *scan.DecodedScan
	doc     collection
	payload []byte
	bbox    []float64
}

// defaultRender is clippedScan(id, floorDBZ) rendered by newRenderer() with
// its options, as renderDoc returns it, and the scan: one render per id,
// shared by the tests that only read it. Under -race the l2-storm scan
// takes about 3 s to load and mask, 3 s to render and 2 s to parse, and
// nine tests read the same one. The code under test and each test's
// assertions are unchanged; a test that changes the scan or the document,
// or checks the render itself (determinism, inputs left alone), renders its
// own. docs/testing.md has the rule.
func defaultRender(tb testing.TB, id string) (*scan.DecodedScan, collection, []byte, []float64) {
	tb.Helper()
	defaultRenders.mu.Lock()
	defer defaultRenders.mu.Unlock()
	r, ok := defaultRenders.m[id]
	if !ok {
		d, ex, opts := clippedScan(tb, id, floorDBZ)
		doc, payload, bbox := renderDoc(tb, newRenderer(), d, ex, opts)
		r = &defaultRendered{d: d, doc: doc, payload: payload, bbox: bbox}
		if defaultRenders.m == nil {
			defaultRenders.m = map[string]*defaultRendered{}
		}
		defaultRenders.m[id] = r
	}
	return r.d, r.doc, r.payload, r.bbox
}

// collection is a decoded FeatureCollection.
type collection struct {
	Type     string `json:"type"`
	Features []struct {
		Type     string `json:"type"`
		Geometry struct {
			Type        string          `json:"type"`
			Coordinates [][][][]float64 `json:"coordinates"`
		} `json:"geometry"`
		Properties struct {
			Stroke        string  `json:"stroke"`
			StrokeWidth   int     `json:"stroke-width"`
			StrokeOpacity int     `json:"stroke-opacity"`
			Fill          string  `json:"fill"`
			FillOpacity   float64 `json:"fill-opacity"`
			Title         string  `json:"title"`
			DBZMin        int     `json:"dbz_min"`
			DBZMax        int     `json:"dbz_max"`
		} `json:"properties"`
	} `json:"features"`
	Metadata map[string]any `json:"metadata"`
}

func TestRendererIdentity(t *testing.T) {
	r := newRenderer()
	if r.Name() != "geojson" || r.MediaType() != "application/geo+json" {
		t.Errorf("name %q, media type %q", r.Name(), r.MediaType())
	}
	if r.AcceptsViewOptions() || !r.AcceptsMinDBZ() {
		t.Errorf("AcceptsViewOptions %v, AcceptsMinDBZ %v; want false, true", r.AcceptsViewOptions(), r.AcceptsMinDBZ())
	}
}

func TestRendersFromLevel3(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	doc, payload, bbox := renderDoc(t, newRenderer(), d, ex, opts)
	if doc.Type != "FeatureCollection" || len(doc.Features) == 0 {
		t.Fatalf("type %q, %d features", doc.Type, len(doc.Features))
	}
	if len(bbox) != 4 {
		t.Fatalf("bbox %v", bbox)
	}
	if bytes.Contains(payload, []byte("\n")) {
		t.Error("payload is not single-line JSON")
	}
}

func TestRendersFromLevel2(t *testing.T) {
	// An explicit low floor, as the Python test: the KATX scan is quiet and
	// this is about the cell producing geometry.
	d, ex, opts := clippedScan(t, "katx", 5)
	doc, _, bbox := renderDoc(t, newRenderer(), d, ex, opts)
	if len(doc.Features) == 0 || len(bbox) != 4 {
		t.Fatalf("%d features, bbox %v: the fixture must carry echo above the test floor", len(doc.Features), bbox)
	}
}

func TestFeaturesCarryDBZBandBoundsAndTheFloorIsTheFirstLevel(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	doc, _, _ := renderDoc(t, newRenderer(), d, ex, opts)
	lo, hi := math.MaxInt, math.MinInt
	for _, f := range doc.Features {
		p := f.Properties
		if p.DBZMax <= p.DBZMin {
			t.Errorf("%q: dbz_max %d <= dbz_min %d", p.Title, p.DBZMax, p.DBZMin)
		}
		lo, hi = min(lo, p.DBZMin), max(hi, p.DBZMax)
	}
	if lo < 20 || hi > 75 {
		t.Errorf("bands span %d..%d, want within 20..75 (the levels, not 80)", lo, hi)
	}
}

func TestBBoxIsLonLatOrdered(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	_, _, b := renderDoc(t, newRenderer(), d, ex, opts)
	if !(-180 <= b[0] && b[0] < b[2] && b[2] <= 180 && -90 <= b[1] && b[1] < b[3] && b[3] <= 90) {
		t.Errorf("bbox %v is not [min lon, min lat, max lon, max lat]", b)
	}
}

func TestBBoxMatchesPython(t *testing.T) {
	for _, id := range []string{"ktlx-smoke", "l2-storm", "l2-progress", "tlx-n0b", "n0q-2022"} {
		t.Run(id, func(t *testing.T) {
			_, _, _, got := defaultRender(t, id)
			var py struct {
				BBox []float64 `json:"bbox"`
			}
			if err := json.Unmarshal(pythonDoc(t, id).Metadata, &py); err != nil {
				t.Fatal(err)
			}
			if len(got) != 4 || len(py.BBox) != 4 {
				t.Fatalf("got %v, python %v", got, py.BBox)
			}
			// Python places gates with a spherical azimuthal-equidistant inverse
			// (R = 6370997 m) and the Go port with the WGS84 geodesic: they differ by
			// up to 0.3% of the range, about 0.7 km at 230 km, 0.006 degrees.
			for i := range got {
				if math.Abs(got[i]-py.BBox[i]) > 0.01 {
					t.Errorf("bbox[%d] = %v, python %v", i, got[i], py.BBox[i])
				}
			}
		})
	}
}

func TestDecimateShrinksThePayloadAndKeepsTheBBox(t *testing.T) {
	// A low floor for the reason the Python test gives: the quiet KATX scan
	// has nothing above 20 dBZ, so the default floor would compare two empty
	// collections.
	d, ex, opts := clippedScan(t, "katx", 5)
	_, full, fullBox := renderDoc(t, New(defaultLevels, 1, vmin, vmax), d, ex, opts)
	_, thin, thinBox := renderDoc(t, New(defaultLevels, 4, vmin, vmax), d, ex, opts)
	if len(full) <= 173 {
		t.Fatalf("the fixture must carry echo above the test floor (%d bytes)", len(full))
	}
	if len(thin) >= len(full) {
		t.Errorf("decimated payload %d bytes, undecimated %d", len(thin), len(full))
	}
	// bbox describes the data, undecimated, whatever the contouring stride.
	if !slices.Equal(fullBox, thinBox) {
		t.Errorf("bbox changed with decimation: %v vs %v", fullBox, thinBox)
	}
}

func TestNothingBelowTheFloorSurvives(t *testing.T) {
	for _, id := range []string{"ktlx-smoke", "l2-storm", "tlx-n0b", "n0q-2022"} {
		_, doc, _, _ := defaultRender(t, id)
		for _, f := range doc.Features {
			if f.Properties.DBZMax <= floorDBZ {
				t.Errorf("%s: band %q is under the floor", id, f.Properties.Title)
			}
		}
	}
}

func TestBetweenFloorAndBandsADeclaredFloorAboveTheFirstLevelDropsTheLowBands(t *testing.T) {
	// test_the_floor_actually_changes_the_output: a higher floor drops the
	// lower bands, and the floor-kept rule must not bring them back.
	d, ex, opts := clippedScan(t, "tlx-n0b", 20)
	low, _, _ := renderDoc(t, newRenderer(), d, ex, opts)
	d, ex, opts = clippedScan(t, "tlx-n0b", 25)
	high, _, _ := renderDoc(t, newRenderer(), d, ex, opts)
	if len(low.Features) == 0 || low.Features[0].Properties.DBZMin != 20 {
		t.Fatalf("the low floor must carry the 20 band: %+v", low.Features)
	}
	for _, f := range high.Features {
		if f.Properties.DBZMin < 25 {
			t.Errorf("floor 25 still has band %q", f.Properties.Title)
		}
	}
	if len(high.Features) >= len(low.Features) {
		t.Errorf("%d features at floor 25, %d at floor 20", len(high.Features), len(low.Features))
	}
}

func TestEmptyCollection(t *testing.T) {
	for _, name := range []string{"all_nan", "no_gates", "no_rays"} {
		t.Run(name, func(t *testing.T) {
			d, _, opts := clippedScan(t, "tlx-n0b", floorDBZ)
			switch name {
			case "all_nan":
				for i := range d.REF {
					d.REF[i] = float32(math.NaN())
				}
			case "no_gates":
				d.NGates, d.REF, d.RHO = 0, nil, nil
			case "no_rays":
				d.Azimuth, d.Elevation, d.REF, d.RHO = nil, nil, nil, nil
			}
			doc, payload, bbox := renderDoc(t, newRenderer(), d, nil, opts)
			if doc.Type != "FeatureCollection" || doc.Features == nil || len(doc.Features) != 0 {
				t.Errorf("got %s, want an empty features array", payload)
			}
			if bbox != nil {
				t.Errorf("bbox %v, want nil", bbox)
			}
			if v, ok := doc.Metadata["bbox"]; !ok || v != nil {
				t.Errorf("metadata bbox %v (present %v), want null", v, ok)
			}
			if doc.Metadata["site"] != "TLX" || doc.Metadata["source"] != "l3" || !strings.HasSuffix(fmt.Sprint(doc.Metadata["scan_time"]), "Z") {
				t.Errorf("metadata %v", doc.Metadata)
			}
		})
	}
}

func TestEmptyCollectionWhenEverythingIsExcluded(t *testing.T) {
	// katx at the default floor: clear air, every gate excluded.
	d, ex, opts := clippedScan(t, "katx", floorDBZ)
	doc, _, bbox := renderDoc(t, newRenderer(), d, ex, opts)
	if len(doc.Features) != 0 || bbox != nil || doc.Metadata["bbox"] != nil {
		t.Errorf("%d features, bbox %v, metadata bbox %v", len(doc.Features), bbox, doc.Metadata["bbox"])
	}
}

func TestEmptyCollectionWhenDecimationEmptiesTheContouringSet(t *testing.T) {
	// One lone gate off the stride: bbox is set undecimated, but nothing
	// survives [::n, ::n]. As Python, that is the empty contract, bbox None.
	d := synth(8, 8, func(r, g int) float32 { return float32(math.NaN()) })
	d.REF[3*8+3] = 40
	_, _, got := renderDoc(t, New(defaultLevels, 1, vmin, vmax), d, nil, scan.DefaultRenderOptions())
	if got == nil {
		t.Fatal("undecimated: want a bbox")
	}
	doc, _, bbox := renderDoc(t, New(defaultLevels, 4, vmin, vmax), d, nil, scan.DefaultRenderOptions())
	if len(doc.Features) != 0 || bbox != nil || doc.Metadata["bbox"] != nil {
		t.Errorf("%d features, bbox %v, metadata bbox %v", len(doc.Features), bbox, doc.Metadata["bbox"])
	}
}

func TestMalformedScanIsAnError(t *testing.T) {
	d := synth(4, 4, func(r, g int) float32 { return 30 })
	for name, tc := range map[string]struct {
		d  *scan.DecodedScan
		ex []bool
	}{
		"short_ref":       {&scan.DecodedScan{Azimuth: d.Azimuth, NGates: 4, REF: d.REF[:5]}, nil},
		"short_mask":      {d, make([]bool, 3)},
		"short_rho":       {&scan.DecodedScan{Azimuth: d.Azimuth, NGates: 4, REF: d.REF, RHO: d.REF[:5]}, nil},
		"negative_gates":  {&scan.DecodedScan{Azimuth: d.Azimuth, NGates: -1}, nil},
		"elevation_count": {&scan.DecodedScan{Azimuth: d.Azimuth, Elevation: []float64{1}, NGates: 4, REF: d.REF}, nil},
	} {
		if _, _, err := newRenderer().Render(t.Context(), tc.d, tc.ex, scan.DefaultRenderOptions()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCancelledContextStops(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := newRenderer().Render(ctx, d, ex, opts); err == nil {
		t.Error("no error from a cancelled context")
	}
}

func TestNegativeDBZBandsRoundTrip(t *testing.T) {
	// Clear-air products start below zero: the title keeps its sign and the
	// bounds are plain integers.
	d := synth(10, 10, func(r, g int) float32 { return float32(g) - 8 })
	r := New([]float64{-10, -5, 0, 5}, 1, vmin, vmax)
	doc, payload, _ := renderDoc(t, r, d, nil, scan.DefaultRenderOptions())
	var titles []string
	for _, f := range doc.Features {
		titles = append(titles, f.Properties.Title)
		if f.Properties.DBZMin >= f.Properties.DBZMax {
			t.Errorf("%q: %d..%d", f.Properties.Title, f.Properties.DBZMin, f.Properties.DBZMax)
		}
	}
	want := []string{"-10.00--5.00 ", "-5.00-0.00 ", "0.00-5.00 "}
	if !slices.Equal(titles, want) {
		t.Errorf("titles %q, want %q\n%s", titles, want, payload)
	}
	if doc.Features[0].Properties.DBZMin != -10 || doc.Features[0].Properties.DBZMax != -5 {
		t.Errorf("first band %+v", doc.Features[0].Properties)
	}
}

// TestPropertiesMatchPython compares each feature's properties member, byte
// for byte (keys, order and number formats), with the Python feature of the
// same band.
func TestPropertiesMatchPython(t *testing.T) {
	for _, id := range []string{"ktlx-smoke", "l2-storm", "l2-progress", "tlx-n0b", "n0q-2022"} {
		t.Run(id, func(t *testing.T) {
			_, _, payload, _ := defaultRender(t, id)
			var got pyDoc
			if err := json.Unmarshal(payload, &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]json.RawMessage{}
			for _, f := range pythonDoc(t, id).Features {
				var p struct {
					Title string `json:"title"`
				}
				if err := json.Unmarshal(f.Properties, &p); err != nil {
					t.Fatal(err)
				}
				want[p.Title] = f.Properties
			}
			if len(got.Features) == 0 {
				t.Fatal("no features")
			}
			prev := -1.0
			for _, f := range got.Features {
				var p struct {
					Title  string  `json:"title"`
					DBZMin float64 `json:"dbz_min"`
				}
				if err := json.Unmarshal(f.Properties, &p); err != nil {
					t.Fatal(err)
				}
				if p.DBZMin <= prev {
					t.Errorf("band %v after %v: features are not in ascending order", p.DBZMin, prev)
				}
				prev = p.DBZMin
				w, ok := want[p.Title]
				if !ok {
					t.Logf("band %q is in the Go output only", p.Title)
					continue
				}
				if !bytes.Equal(f.Properties, w) {
					t.Errorf("band %q:\n got %s\nwant %s", p.Title, f.Properties, w)
				}
			}
		})
	}
}

func TestPythonFeatureOrderIsAscendingToo(t *testing.T) {
	// The reference payload this port matches orders features by band, low to high.
	for _, id := range []string{"l2-storm", "tlx-n0b"} {
		var prev int
		for _, f := range pythonDoc(t, id).Features {
			var p struct {
				DBZMin int `json:"dbz_min"`
			}
			if err := json.Unmarshal(f.Properties, &p); err != nil {
				t.Fatal(err)
			}
			if p.DBZMin <= prev {
				t.Errorf("%s: python band %d after %d", id, p.DBZMin, prev)
			}
			prev = p.DBZMin
		}
	}
}

func TestBandColorsComeFromThePNGColormap(t *testing.T) {
	var hexes []string
	if err := json.Unmarshal(readRef(t, "nwsref_hex.json"), &hexes); err != nil {
		t.Fatal(err)
	}
	_, doc, _, _ := defaultRender(t, "l2-storm")
	if len(doc.Features) < 4 {
		t.Fatalf("%d features", len(doc.Features))
	}
	for _, f := range doc.Features {
		p := f.Properties
		x := (float64(p.DBZMin+p.DBZMax)/2 - vmin) / (vmax - vmin) * float64(len(hexes))
		want := hexes[min(max(int(x), 0), len(hexes)-1)]
		if p.Fill != want || p.Stroke != want || p.Fill != render.BandFill(float64(p.DBZMin), float64(p.DBZMax), vmin, vmax) {
			t.Errorf("%d-%d: fill %q, stroke %q, matplotlib %q", p.DBZMin, p.DBZMax, p.Fill, p.Stroke, want)
		}
		if p.StrokeWidth != 1 || p.StrokeOpacity != 1 || p.FillOpacity != 0.9 {
			t.Errorf("%d-%d: %+v", p.DBZMin, p.DBZMax, p)
		}
	}
	if doc.Features[0].Properties.Fill == "#470e61" {
		t.Error("the weakest band is the matplotlib default colour")
	}
}

// geoSigned is the signed area of a lon/lat ring, positive counter-clockwise.
func geoSigned(r [][]float64) float64 {
	a := 0.0
	for i := 1; i < len(r); i++ {
		a += (r[i-1][0]*r[i][1] - r[i][0]*r[i-1][1]) / 2
	}
	return a
}

func TestWindingRFC7946(t *testing.T) {
	for _, id := range []string{"l2-storm", "l2-progress", "tlx-n0b"} {
		t.Run(id, func(t *testing.T) {
			_, doc, _, _ := defaultRender(t, id)
			var rings, holes int
			for _, f := range doc.Features {
				if f.Geometry.Type != "MultiPolygon" {
					t.Errorf("geometry %q", f.Geometry.Type)
					continue
				}
				for _, poly := range f.Geometry.Coordinates {
					for i, ring := range poly {
						rings++
						if len(ring) < 4 || !slices.Equal(ring[0], ring[len(ring)-1]) {
							t.Errorf("%s: ring of %d points, not closed", f.Properties.Title, len(ring))
							continue
						}
						a := geoSigned(ring)
						switch {
						case i == 0 && a <= 0:
							t.Errorf("%s: exterior ring is clockwise (area %g)", f.Properties.Title, a)
						case i > 0 && a >= 0:
							t.Errorf("%s: interior ring is counter-clockwise (area %g)", f.Properties.Title, a)
						}
						holes += min(i, 1)
					}
				}
			}
			t.Logf("%d rings, %d of them holes", rings, holes)
			if rings == 0 {
				t.Error("no rings")
			}
		})
	}
}

func TestCoordinatesAreRoundedToFiveDecimals(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	doc, _, _ := renderDoc(t, newRenderer(), d, ex, opts)
	for _, f := range doc.Features {
		for _, poly := range f.Geometry.Coordinates {
			for _, ring := range poly {
				for _, p := range ring {
					for _, v := range p {
						if math.Abs(v*1e5-math.Round(v*1e5)) > 1e-6 {
							t.Errorf("coordinate %v has more than five decimals", v)
							return
						}
					}
				}
			}
		}
	}
}

func TestEdgesStayWithinACell(t *testing.T) {
	// test_no_polygon_bridges_a_data_hole and
	// test_polygon_edges_respect_the_spacing_at_their_own_range: nothing
	// spans more than a cell of the grid, so no edge is tens of kilometres
	// long. Python's budget is 3 x max(range x 0.5 deg, 250 m) with 1.5 slack.
	const azimuthRad, gateKM, factor = 0.00873, 0.25, 3.0
	d, doc, _, _ := defaultRender(t, "l2-storm")
	coslat := math.Cos(d.RadarLat * math.Pi / 180)
	worst := 0.0
	var over [][2]float64
	for _, f := range doc.Features {
		for _, poly := range f.Geometry.Coordinates {
			for _, ring := range poly {
				for i := 1; i < len(ring); i++ {
					dx := (ring[i][0] - ring[i-1][0]) * 111.32 * coslat
					dy := (ring[i][1] - ring[i-1][1]) * 110.57
					edge := math.Hypot(dx, dy)
					worst = max(worst, edge)
					mx := ((ring[i][0]+ring[i-1][0])/2 - d.RadarLon) * 111.32 * coslat
					my := ((ring[i][1]+ring[i-1][1])/2 - d.RadarLat) * 110.57
					budget := factor * max(math.Hypot(mx, my)*azimuthRad, gateKM)
					if edge > budget*1.5 {
						over = append(over, [2]float64{math.Round(math.Hypot(mx, my)), math.Round(edge*10) / 10})
					}
				}
			}
		}
	}
	if worst >= 10 {
		t.Errorf("a polygon edge spans %.1f km", worst)
	}
	if len(over) > 0 {
		t.Errorf("%d edges over budget, (range km, edge km): %v", len(over), over[:min(len(over), 10)])
	}
}

// TestMetadataSubset ports test_embedded_metadata_is_a_strict_subset_of_the_envelope:
// every key the GeoJSON carries is in scan.Metadata's JSON with the same
// value, and it is a strict subset (no data age, no service version).
func TestMetadataSubset(t *testing.T) {
	for _, id := range []string{"tlx-n0b", "l2-storm", "katx"} {
		t.Run(id, func(t *testing.T) {
			d, _, payload, bbox := defaultRender(t, id)
			var embedded map[string]json.RawMessage
			var whole struct {
				Metadata json.RawMessage `json:"metadata"`
			}
			if err := json.Unmarshal(payload, &whole); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(whole.Metadata, &embedded); err != nil {
				t.Fatal(err)
			}
			md := scan.NewMetadata(d, "geojson", bbox, 0, "test")
			header, err := md.Header()
			if err != nil {
				t.Fatal(err)
			}
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal([]byte(header), &envelope); err != nil {
				t.Fatal(err)
			}
			if len(embedded) >= len(envelope) {
				t.Errorf("embedded has %d keys, envelope %d: want a strict subset", len(embedded), len(envelope))
			}
			for k, v := range embedded {
				e, ok := envelope[k]
				if !ok {
					t.Errorf("key %q is not in the envelope", k)
					continue
				}
				if !jsonEqual(t, v, e) {
					t.Errorf("%s: embedded %s, envelope %s", k, v, e)
				}
			}
			wantKeys := []string{"site", "icao", "source", "product", "scan_time", "bbox"}
			if got := orderedKeys(t, whole.Metadata); !slices.Equal(got, wantKeys) {
				t.Errorf("metadata keys %v, want %v (the order Python writes them)", got, wantKeys)
			}
		})
	}
}

func jsonEqual(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(x) == fmt.Sprint(y)
}

func orderedKeys(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		key, ok := k.(string)
		if !ok {
			t.Errorf("metadata key %v", k)
			return keys
		}
		keys = append(keys, key)
		skip := make(json.RawMessage, 0)
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestMetadataMatchesPython(t *testing.T) {
	for _, id := range []string{"ktlx-smoke", "l2-storm", "tlx-n0b", "n0q-2022", "katx"} {
		_, _, payload, _ := defaultRender(t, id)
		var got struct {
			Metadata map[string]any `json:"metadata"`
		}
		if err := json.Unmarshal(payload, &got); err != nil {
			t.Fatal(err)
		}
		var want map[string]any
		if err := json.Unmarshal(pythonDoc(t, id).Metadata, &want); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"site", "icao", "source", "product", "scan_time"} {
			if got.Metadata[k] != want[k] {
				t.Errorf("%s %s: %v, python %v", id, k, got.Metadata[k], want[k])
			}
		}
		if (got.Metadata["bbox"] == nil) != (want["bbox"] == nil) {
			t.Errorf("%s: bbox %v, python %v", id, got.Metadata["bbox"], want["bbox"])
		}
	}
}

func TestFloorKeptRuleReachesTheContouring(t *testing.T) {
	// A 3-ray, 4-gate patch of 30 dBZ with a floor-excluded gate of 10: with
	// the rule the 20 band reaches into the cell towards that gate, without
	// it (Floors nil) the cell is dropped.
	d := synth(4, 4, func(r, g int) float32 { return 30 })
	d.REF[1*4+2] = 10
	ex := make([]bool, len(d.REF))
	ex[1*4+2] = true
	r := New([]float64{20, 25, 30, 35}, 1, vmin, vmax)
	on := scan.DefaultRenderOptions()
	on.Floors = &scan.MaskFloors{MinDBZ: 20, MinRHO: minRHO}
	gOn := r.contourInput(d, ex, on)
	gOff := r.contourInput(d, ex, scan.DefaultRenderOptions())
	if gOn.ex[1*4+2] || !gOff.ex[1*4+2] {
		t.Fatalf("excluded with the rule %v, without %v", gOn.ex[1*4+2], gOff.ex[1*4+2])
	}
	area := func(g contourGrid) float64 {
		a := 0.0
		for _, b := range mustIsobands(t, g.vals, g.nr, g.ng, g.ex, []float64{20, 25, 30, 35}, g.wrap) {
			for _, p := range b.Polygons {
				a += polyArea(p)
			}
		}
		return a
	}
	if area(gOn) <= area(gOff) {
		t.Errorf("area with the rule %v, without %v", area(gOn), area(gOff))
	}
}

func TestDecimateKeepsEveryNthRayAndGate(t *testing.T) {
	d := synth(5, 7, func(r, g int) float32 { return float32(10*r + g) })
	ex := make([]bool, len(d.REF))
	ex[2*7+4] = true
	g := New(defaultLevels, 2, vmin, vmax).contourInput(d, ex, scan.DefaultRenderOptions())
	if g.nr != 3 || g.ng != 4 {
		t.Fatalf("%d x %d, want 3 x 4 (ceil(5/2) x ceil(7/2))", g.nr, g.ng)
	}
	wantVals := []float32{0, 2, 4, 6, 20, 22, 24, 26, 40, 42, 44, 46}
	if !slices.Equal(g.vals, wantVals) {
		t.Errorf("values %v, want %v", g.vals, wantVals)
	}
	wantEx := make([]bool, 12)
	wantEx[1*4+2] = true // ray 2, gate 4
	if !slices.Equal(g.ex, wantEx) {
		t.Errorf("excluded %v, want %v", g.ex, wantEx)
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	_, a, _ := renderDoc(t, newRenderer(), d, ex, opts)
	_, b, _ := renderDoc(t, newRenderer(), d, ex, opts)
	if !bytes.Equal(a, b) {
		t.Error("two renders of the same scan differ")
	}
}

func TestRenderDoesNotModifyItsInputs(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	ref := slices.Clone(d.REF)
	mask := slices.Clone(ex)
	renderDoc(t, newRenderer(), d, ex, opts)
	for i := range ref {
		if math.Float32bits(ref[i]) != math.Float32bits(d.REF[i]) {
			t.Error("REF changed")
			break
		}
	}
	if !slices.Equal(mask, ex) {
		t.Fatal("excluded changed")
	}
}

// synth is a small sweep: azimuth r degrees, elevation 0.5, gates 250 m
// apart from 2 km, in central Oklahoma.
func synth(nr, ng int, f func(r, g int) float32) *scan.DecodedScan {
	d := &scan.DecodedScan{
		Site: sites.Site{Code: "TLX", ICAO: "KTLX", Lat: 35.333, Lon: -97.278}, Source: "l3", Product: "N0B",
		ScanTime: time.Date(2026, 7, 20, 16, 30, 55, 0, time.UTC),
		RadarLat: 35.333, RadarLon: -97.278, ElevationDeg: 0.5,
		FirstGateM: 2000, GateSpacingM: 250, NGates: ng,
	}
	for r := range nr {
		d.Azimuth = append(d.Azimuth, float64(r))
		d.Elevation = append(d.Elevation, 0.5)
		for g := range ng {
			d.REF = append(d.REF, f(r, g))
		}
	}
	return d
}

func BenchmarkRenderGeoJSONStorm(b *testing.B) {
	d, ex, opts := clippedScan(b, "l2-storm", floorDBZ)
	r := newRenderer()
	b.ReportAllocs()
	var size int
	for b.Loop() {
		payload, _, err := r.Render(b.Context(), d, ex, opts)
		if err != nil {
			b.Fatal(err)
		}
		size = len(payload)
	}
	b.ReportMetric(float64(size), "payload-bytes")
}
