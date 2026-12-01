package geojson

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/scan"
)

// optionCContourpyTolerance is the relative gap allowed between a band's
// index-space area here and contourpy's with corner_mask=True on the same
// input.
const optionCContourpyTolerance = 0.001

// TestIsobandsMatchContourpyOptionC is the semantic gate of owner option 2:
// Isobands, fed exactly what the renderer feeds it (the floor-kept rule and
// the decimation of geojson.py), covers the same area per band, in gate x ray
// index space, as contourpy contourf(corner_mask=True) on the same array
// (testdata/reference/<id>/contourpy_bands_c.json, written by the reference
// tooling's contourpy_bands.py, removed after v0.1.0).
func TestIsobandsMatchContourpyOptionC(t *testing.T) {
	for _, id := range []string{"l2-storm", "l2-progress", "tlx-n0b"} {
		t.Run(id, func(t *testing.T) {
			var want struct {
				NRays  int  `json:"nrays"`
				NGates int  `json:"ngates"`
				Wrap   bool `json:"wrap"`
				Bands  []struct {
					Lower    float64 `json:"lower"`
					Upper    float64 `json:"upper"`
					Polygons int     `json:"polygons"`
					Area     float64 `json:"area"`
				} `json:"bands"`
			}
			if err := json.Unmarshal(readRef(t, id+"/contourpy_bands_c.json"), &want); err != nil {
				t.Fatal(err)
			}
			d, ex, opts := clippedScan(t, id, floorDBZ)
			g := newRenderer().contourInput(d, ex, opts)
			if g.nr != want.NRays || g.ng != want.NGates || g.wrap != want.Wrap {
				t.Fatalf("got %dx%d wrap=%v, want %dx%d wrap=%v", g.nr, g.ng, g.wrap, want.NRays, want.NGates, want.Wrap)
			}
			got := mustIsobands(t, g.vals, g.nr, g.ng, g.ex, defaultLevels, g.wrap)
			worst := 0.0
			for _, w := range want.Bands {
				b := findBand(t, got, w.Lower, w.Upper)
				area := 0.0
				for _, p := range b.Polygons {
					area += signedArea(p.Outer)
					for _, h := range p.Holes {
						area += signedArea(h)
					}
				}
				gap := 0.0
				if w.Area != 0 {
					gap = math.Abs(area-w.Area) / math.Abs(w.Area)
				} else if area != 0 {
					gap = 1
				}
				worst = max(worst, gap)
				t.Logf("%v-%v: contourpy %d polygons, area %.3f; got %d polygons, area %.3f (gap %.5f%%)",
					w.Lower, w.Upper, w.Polygons, w.Area, len(b.Polygons), area, gap*100)
				if gap > optionCContourpyTolerance {
					t.Errorf("%v-%v: got area %v, want %v within %v", w.Lower, w.Upper, area, w.Area, optionCContourpyTolerance)
				}
			}
			t.Logf("worst relative gap %.6f%%", worst*100)
		})
	}
}

// groundArea is the area in km² of a band's rings on the ground plane the
// Python reference measures in (Py-ART's azimuthal-equidistant plane about the
// radar): each lon/lat vertex becomes its geodesic distance and azimuth from
// the radar (geo.Inverse, the inverse of the geo.Direct that placed it), then
// plane x, y. The area is |sum of the signed ring areas|.
func groundArea(d *scan.DecodedScan, rings [][][]float64) float64 {
	signed := 0.0
	for _, ring := range rings {
		var px, py float64
		for i, p := range ring {
			az, s := geo.Inverse(d.RadarLat, d.RadarLon, p[1], p[0])
			x, y := s*math.Sin(az)/1000, s*math.Cos(az)/1000
			if i > 0 {
				signed += (px*y - x*py) / 2
			}
			px, py = x, y
		}
	}
	return math.Abs(signed)
}

// pythonAreaGap is one row of the tolerance table of
// TestBandAreasVersusPython: the allowed gap, in percentage points of the
// Python band area, between the Go band area and bands.json for a band of at
// least 25 dBZ and 100 km².
type pythonAreaGap struct {
	id       string
	lower    int
	measured float64 // the gap measured when the table was written, percent (Go below Python is negative)
	tol      float64 // measured, rounded up to 0.1, plus 0.5 percentage points
}

// pythonAreaGaps is the table. Every row is owner ruling 2026-11-30 option 2
// (non-bridging): Python's tricontourf bridges gates the clutter mask
// excluded (Delaunay triangles under an edge budget); Go contours the grid
// and draws nothing across a gap wider than one gate.
func pythonAreaGaps() []pythonAreaGap {
	return []pythonAreaGap{
		{"l2-storm", 25, -3.38, 3.9},    // owner ruling 2026-11-30 option 2 (non-bridging)
		{"l2-storm", 30, -1.22, 1.8},    // owner ruling 2026-11-30 option 2 (non-bridging)
		{"l2-storm", 35, -1.67, 2.2},    // owner ruling 2026-11-30 option 2 (non-bridging)
		{"l2-storm", 40, -3.05, 3.6},    // owner ruling 2026-11-30 option 2 (non-bridging)
		{"l2-storm", 45, -1.99, 2.5},    // owner ruling 2026-11-30 option 2 (non-bridging)
		{"l2-progress", 25, -3.97, 4.5}, // owner ruling 2026-11-30 option 2 (non-bridging)
		{"l2-progress", 30, -2.17, 2.7}, // owner ruling 2026-11-30 option 2 (non-bridging)
		{"l2-progress", 35, -2.91, 3.5}, // owner ruling 2026-11-30 option 2 (non-bridging)
		{"l2-progress", 40, -5.82, 6.4}, // owner ruling 2026-11-30 option 2 (non-bridging)
	}
}

// TestBandAreasVersusPython compares each band's ground area with the
// orientation-correct Python reference (bands.json). Bands of 25 dBZ and up
// with a Python area of at least 100 km² must be inside their row of the
// tolerance table; the lowest band (20-25, where Python bridges sub-20 echo
// the grid does not) and smaller bands are logged only.
func TestBandAreasVersusPython(t *testing.T) {
	rows := map[string]pythonAreaGap{}
	for _, r := range pythonAreaGaps() {
		rows[r.id+"/"+itoa(r.lower)] = r
	}
	used := map[string]bool{}
	for _, id := range []string{"katx", "ktlx-smoke", "l2-storm", "l2-progress", "tlx-n0b", "n0q-2022"} {
		t.Run(id, func(t *testing.T) {
			var want []struct {
				Min  int     `json:"dbz_min"`
				Max  int     `json:"dbz_max"`
				Area float64 `json:"area_km2"`
			}
			if err := json.Unmarshal(readRef(t, id+"/bands.json"), &want); err != nil {
				t.Fatal(err)
			}
			d, ex, opts := clippedScan(t, id, floorDBZ)
			doc, _, _ := renderDoc(t, newRenderer(), d, ex, opts)
			got := map[int]float64{}
			for _, f := range doc.Features {
				var rings [][][]float64
				for _, poly := range f.Geometry.Coordinates {
					rings = append(rings, poly...)
				}
				got[f.Properties.DBZMin] = groundArea(d, rings)
			}
			for _, w := range want {
				g := got[w.Min]
				gap := 100 * (g - w.Area) / w.Area
				t.Logf("%d-%d: python %.1f km², go %.1f km² (gap %+.2f%%)", w.Min, w.Max, w.Area, g, gap)
				if w.Min < 25 || w.Area < 100 {
					continue
				}
				key := id + "/" + itoa(w.Min)
				row, ok := rows[key]
				if !ok {
					t.Errorf("%s: no tolerance row for a band of %d dBZ and %.0f km²", id, w.Min, w.Area)
					continue
				}
				used[key] = true
				if math.Abs(gap) > row.tol {
					t.Errorf("%d-%d: gap %+.2f%% exceeds the tolerance %.1f points (measured %+.1f%%)", w.Min, w.Max, gap, row.tol, row.measured)
				}
			}
			for lo := range got {
				known := false
				for _, w := range want {
					known = known || w.Min == lo
				}
				if !known {
					t.Logf("band %d: %.1f km² in the Go output only", lo, got[lo])
				}
			}
		})
	}
	for k := range rows {
		if !used[k] {
			t.Errorf("tolerance row %s matched no band", k)
		}
	}
}

func itoa(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}
