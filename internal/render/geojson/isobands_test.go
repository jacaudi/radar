package geojson

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

var nan32 = float32(math.NaN())

// fill returns an nr x ng grid of v.
func fill(nr, ng int, v float32) []float32 {
	out := make([]float32, nr*ng)
	for i := range out {
		out[i] = v
	}
	return out
}

func ringArea(r Ring) float64 {
	a := 0.0
	for i := 1; i < len(r); i++ {
		a += (r[i-1][0]*r[i][1] - r[i][0]*r[i-1][1]) / 2
	}
	return a
}

func polyArea(p Polygon) float64 {
	a := math.Abs(ringArea(p.Outer))
	for _, h := range p.Holes {
		a -= math.Abs(ringArea(h))
	}
	return a
}

func bandArea(b Band) float64 {
	a := 0.0
	for _, p := range b.Polygons {
		a += polyArea(p)
	}
	return a
}

func findBand(tb testing.TB, bands []Band, lo, hi float64) Band {
	tb.Helper()
	for _, b := range bands {
		if b.Lower == lo && b.Upper == hi {
			return b
		}
	}
	return Band{Lower: lo, Upper: hi}
}

func mustIsobands(tb testing.TB, v []float32, nr, ng int, ex []bool, levels []float64, wrap bool) []Band {
	tb.Helper()
	bands, err := Isobands(tb.Context(), v, nr, ng, ex, levels, wrap)
	if err != nil {
		tb.Fatal(err)
	}
	return bands
}

func TestBandMembershipBoundaries(t *testing.T) {
	levels := []float64{20, 25, 30}
	const nr, ng = 4, 5
	wantArea := float64((nr - 1) * (ng - 1))
	for _, tc := range []struct {
		name   string
		v      float32
		lo, hi float64
	}{
		{"exactly_20_is_in_the_lowest_band", 20, 20, 25},
		{"exactly_25_is_in_20_25", 25, 20, 25},
		{"25_5_is_in_25_30", 25.5, 25, 30},
		{"exactly_30_is_in_25_30", 30, 25, 30},
		{"above_the_top_level_is_in_no_band", 30.5, 0, 0},
		{"below_the_lowest_level_is_in_no_band", 19.5, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bands := mustIsobands(t, fill(nr, ng, tc.v), nr, ng, nil, levels, false)
			if tc.lo == 0 && tc.hi == 0 {
				if len(bands) != 0 {
					t.Fatalf("got %d bands, want none", len(bands))
				}
				return
			}
			if len(bands) != 1 {
				t.Fatalf("got %d bands, want only %v-%v", len(bands), tc.lo, tc.hi)
			}
			b := bands[0]
			if b.Lower != tc.lo || b.Upper != tc.hi {
				t.Fatalf("band %v-%v, want %v-%v", b.Lower, b.Upper, tc.lo, tc.hi)
			}
			if len(b.Polygons) != 1 || len(b.Polygons[0].Holes) != 0 {
				t.Fatalf("got %+v, want one polygon without holes", b.Polygons)
			}
			if got := bandArea(b); math.Abs(got-wantArea) > 1e-9 {
				t.Fatalf("area %v, want %v", got, wantArea)
			}
		})
	}
}

func TestInterpolationIsLinear(t *testing.T) {
	// A ramp along the gates: 20 at gate 0 to 30 at gate 4 (2.5 per gate).
	// The 25 level crosses at gate 2, so band 20-25 covers x in [0,2].
	const nr, ng = 3, 5
	v := make([]float32, nr*ng)
	for r := range nr {
		for g := range ng {
			v[r*ng+g] = 20 + 2.5*float32(g)
		}
	}
	bands := mustIsobands(t, v, nr, ng, nil, []float64{20, 25, 30}, false)
	if len(bands) != 2 {
		t.Fatalf("got %d bands, want 2", len(bands))
	}
	if got := bandArea(findBand(t, bands, 20, 25)); math.Abs(got-2*(nr-1)) > 1e-9 {
		t.Errorf("20-25 area %v, want %v", got, 2*(nr-1))
	}
	if got := bandArea(findBand(t, bands, 25, 30)); math.Abs(got-2*(nr-1)) > 1e-9 {
		t.Errorf("25-30 area %v, want %v", got, 2*(nr-1))
	}
}

func TestMaskedCornerLeavesATriangleInEachCellAroundIt(t *testing.T) {
	const nr, ng = 4, 4
	v := fill(nr, ng, 22)
	v[1*ng+1] = nan32
	bands := mustIsobands(t, v, nr, ng, nil, []float64{20, 25}, false)
	// 9 cells: the 5 away from (1,1) are whole, the 4 around it are triangles
	// of half a cell each.
	if got := bandArea(findBand(t, bands, 20, 25)); math.Abs(got-7) > 1e-9 {
		t.Fatalf("got area %v, want 7", got)
	}
	ex := make([]bool, nr*ng)
	ex[1*ng+1] = true
	bands = mustIsobands(t, fill(nr, ng, 22), nr, ng, ex, []float64{20, 25}, false)
	if got := bandArea(findBand(t, bands, 20, 25)); math.Abs(got-7) > 1e-9 {
		t.Fatalf("excluded: got area %v, want 7", got)
	}
}

func TestSaddleResolvedByCentre(t *testing.T) {
	// One cell, diagonal corners 30 and 10 around the 20 level.
	const nr, ng = 2, 2
	// corners (r,g): (0,0)=30 (0,1)=10 (1,0)=10 (1,1)=30; centre 20.
	// Band 15-25 membership at centre: 20 is in band either way, so the two
	// diagonal low corners and high corners are joined through the middle.
	v := []float32{30, 10, 10, 30}
	bands := mustIsobands(t, v, nr, ng, nil, []float64{15, 25}, false)
	if len(bands) != 1 || len(bands[0].Polygons) != 1 {
		t.Fatalf("got %+v, want one joined polygon", bands)
	}
	// Band 5-15: only the two low corners, centre 20 above 15 -> two
	// separate polygons.
	bands = mustIsobands(t, v, nr, ng, nil, []float64{5, 15}, false)
	if len(bands) != 1 || len(bands[0].Polygons) != 2 {
		t.Fatalf("got %+v, want two separate polygons", bands)
	}
}

func TestHoleAndIsland(t *testing.T) {
	// 11x11 grid of 22 (band 20-25) with a 3x3 patch of 12 (below the band)
	// in the middle, and inside that a single point of 22 again.
	const n = 11
	v := fill(n, n, 22)
	for r := 3; r <= 7; r++ {
		for g := 3; g <= 7; g++ {
			v[r*n+g] = 12
		}
	}
	v[5*n+5] = 22
	bands := mustIsobands(t, v, n, n, nil, []float64{20, 25}, false)
	if len(bands) != 1 {
		t.Fatalf("got %d bands", len(bands))
	}
	polys := bands[0].Polygons
	if len(polys) != 2 {
		t.Fatalf("got %d polygons, want the frame and the island", len(polys))
	}
	var frame, island *Polygon
	for i := range polys {
		if len(polys[i].Holes) == 1 {
			frame = &polys[i]
		} else if len(polys[i].Holes) == 0 {
			island = &polys[i]
		}
	}
	if frame == nil || island == nil {
		t.Fatalf("got %+v, want one polygon with a hole and one without", polys)
	}
	if got := math.Abs(ringArea(frame.Outer)); math.Abs(got-100) > 1e-9 {
		t.Errorf("outer area %v, want 100", got)
	}
	if ringArea(frame.Outer) <= 0 || ringArea(frame.Holes[0]) >= 0 {
		t.Error("shell must be counter-clockwise and the hole clockwise")
	}
	// The hole is the region below 20 around the island: the 4x4 cells of the
	// patch plus 0.8 of a cell of ramp on every side (the 20 contour is 80%
	// of the way from 12 to 22), less the island's own ramp.
	if h := math.Abs(ringArea(frame.Holes[0])); h < 16 || h > 31.4 {
		t.Errorf("hole area %v out of range", h)
	}
	if ringArea(island.Outer) <= 0 {
		t.Error("island must be counter-clockwise")
	}
}

func TestIsobandsPartialSweepSeamOpen(t *testing.T) {
	// A 90-ray sector: data on every ray, none beyond, wrap=false.
	const nr, ng = 90, 20
	v := fill(nr, ng, 22)
	bands := mustIsobands(t, v, nr, ng, nil, []float64{20, 25}, false)
	if len(bands) != 1 {
		t.Fatalf("got %d bands", len(bands))
	}
	for _, p := range bands[0].Polygons {
		for _, ring := range append([]Ring{p.Outer}, p.Holes...) {
			for i := 1; i < len(ring); i++ {
				if d := math.Abs(ring[i][1] - ring[i-1][1]); d > 1 {
					t.Errorf("edge %d spans %v rays: the seam is joined", i, d)
					return
				}
			}
		}
	}
	if got := bandArea(bands[0]); math.Abs(got-float64((nr-1)*(ng-1))) > 1e-9 {
		t.Errorf("area %v, want %v", got, (nr-1)*(ng-1))
	}
}

func TestSeamClosedWhenWrapped(t *testing.T) {
	// A blob straddling ray 0 (rays 28..29 and 0..2 of 30).
	const nr, ng = 30, 12
	v := fill(nr, ng, 10)
	for _, r := range []int{28, 29, 0, 1, 2} {
		for g := 3; g <= 8; g++ {
			v[r*ng+g] = 22
		}
	}
	for _, wrap := range []bool{false, true} {
		bands := mustIsobands(t, v, nr, ng, nil, []float64{20, 25}, wrap)
		if len(bands) != 1 {
			t.Errorf("wrap=%v: got %d bands, want 1", wrap, len(bands))
			continue
		}
		n := len(bands[0].Polygons)
		if wrap && n != 1 {
			t.Errorf("wrap: got %d polygons, want the blob in one piece", n)
		}
		if !wrap && n != 2 {
			t.Errorf("no wrap: got %d polygons, want the blob split at the seam", n)
		}
	}
}

func TestFullCircleBandHasShellAndHole(t *testing.T) {
	// Data on every ray from gate 2 to gate 8: an annulus around the radar,
	// whose two rings wind once around the seam.
	const nr, ng = 24, 12
	v := fill(nr, ng, 10)
	for r := range nr {
		for g := 2; g <= 8; g++ {
			v[r*ng+g] = 22
		}
	}
	bands := mustIsobands(t, v, nr, ng, nil, []float64{20, 25}, true)
	if len(bands) != 1 || len(bands[0].Polygons) != 1 {
		t.Fatalf("got %+v, want one polygon", bands)
	}
	p := bands[0].Polygons[0]
	if len(p.Holes) != 1 {
		t.Fatalf("got %d holes, want one", len(p.Holes))
	}
	for _, ring := range []Ring{p.Outer, p.Holes[0]} {
		first, last := ring[0], ring[len(ring)-1]
		if first[0] != last[0] || math.Abs(math.Abs(last[1]-first[1])-nr) > 1e-9 {
			t.Errorf("winding ring must close one turn later: first %v last %v", first, last)
		}
	}
	if p.Outer[0][0] < 7 || p.Holes[0][0][0] > 3 {
		t.Errorf("outer ring should lie at the far side: outer x %v hole x %v", p.Outer[0][0], p.Holes[0][0])
	}
}

// ringValid reports a problem with ring r, or "". wrapN > 0 means y is
// periodic with that period and a ring may close one turn later.
func ringValid(r Ring, wrapN float64) string {
	if len(r) < 4 {
		return "fewer than 4 points"
	}
	first, last := r[0], r[len(r)-1]
	if first[0] != last[0] {
		return "not closed"
	}
	dy := last[1] - first[1]
	if dy != 0 && (wrapN == 0 || math.Abs(math.Abs(dy)-wrapN) > 1e-9) {
		return "not closed"
	}
	// Bucket every segment by the unit cells it touches (y modulo the
	// period) and test the pairs sharing a bucket.
	type seg struct{ a, b [2]float64 }
	segs := make([]seg, len(r)-1)
	buckets := map[[2]int][]int{}
	for i := range segs {
		segs[i] = seg{r[i], r[i+1]}
		x0, x1 := math.Floor(math.Min(r[i][0], r[i+1][0])), math.Floor(math.Max(r[i][0], r[i+1][0]))
		y0, y1 := math.Min(r[i][1], r[i+1][1]), math.Max(r[i][1], r[i+1][1])
		for x := x0; x <= x1; x++ {
			for y := math.Floor(y0); y <= math.Floor(y1); y++ {
				yy := y
				if wrapN > 0 {
					yy = math.Mod(math.Mod(y, wrapN)+wrapN, wrapN)
				}
				k := [2]int{int(x), int(yy)}
				if l := buckets[k]; len(l) == 0 || l[len(l)-1] != i {
					buckets[k] = append(l, i)
				}
			}
		}
	}
	orient := func(a, b, c [2]float64) float64 {
		return (b[0]-a[0])*(c[1]-a[1]) - (b[1]-a[1])*(c[0]-a[0])
	}
	cross := func(s, t seg) bool {
		d1, d2 := orient(t.a, t.b, s.a), orient(t.a, t.b, s.b)
		d3, d4 := orient(s.a, s.b, t.a), orient(s.a, s.b, t.b)
		return d1*d2 < 0 && d3*d4 < 0
	}
	for _, l := range buckets {
		for i := range l {
			for j := i + 1; j < len(l); j++ {
				if l[j]-l[i] == 1 {
					continue
				}
				s, t := segs[l[i]], segs[l[j]]
				if cross(s, t) {
					return "self-intersection"
				}
				if wrapN > 0 {
					for _, k := range []float64{-wrapN, wrapN} {
						sh := seg{[2]float64{t.a[0], t.a[1] + k}, [2]float64{t.b[0], t.b[1] + k}}
						if cross(s, sh) {
							return "self-intersection across the seam"
						}
					}
				}
			}
		}
	}
	return ""
}

func readRef(tb testing.TB, path string) []byte {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "reference", path))
	if err != nil {
		tb.Fatal(err)
	}
	if filepath.Ext(path) == ".gz" {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			tb.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(zr); err != nil {
			tb.Fatal(err)
		}
		b = buf.Bytes()
	}
	return b
}

// refScan is a reference scan clipped to 230 km, as the service renders it:
// REF with excluded and out-of-range gates as given, the GeoJSON clutter mask
// and the sweep's wrap flag.
type refScan struct {
	nr, ng   int
	ref      []float32
	excluded []bool
	wrap     bool
}

var refIDs = []string{"katx", "ktlx-smoke", "l2-storm", "l2-progress", "tlx-n0b", "n0q-2022"}

func loadRef(tb testing.TB, id string) (refScan, bool) {
	tb.Helper()
	if _, err := os.Stat(filepath.Join("..", "..", "..", "testdata", "reference", id, "mask_geojson.u8.gz")); err != nil {
		return refScan{}, false
	}
	var meta struct {
		NRays  int `json:"nrays"`
		NGates int `json:"ngates"`
	}
	if err := json.Unmarshal(readRef(tb, id+"/decoded.json"), &meta); err != nil {
		tb.Fatal(err)
	}
	raw := readRef(tb, id+"/ref.f32.gz")
	ref := make([]float32, len(raw)/4)
	for i := range ref {
		ref[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	azb := readRef(tb, id+"/az.f64")
	az := make([]float64, len(azb)/8)
	for i := range az {
		az[i] = math.Float64frombits(binary.LittleEndian.Uint64(azb[i*8:]))
	}
	d := &scan.DecodedScan{Azimuth: az}
	// Python's mask was computed after the 230 km clip, whose gates are NaN
	// in REF; the mask covers the clipped gate count, so size to the mask.
	mask := readRef(tb, id+"/mask_geojson.u8.gz")
	ng := len(mask) / meta.NRays
	if len(mask)%meta.NRays != 0 || ng > meta.NGates {
		tb.Fatalf("%s: mask %d bytes for %d rays x %d gates", id, len(mask), meta.NRays, meta.NGates)
	}
	rs := refScan{nr: meta.NRays, ng: ng, wrap: d.Spans360()}
	rs.ref = make([]float32, rs.nr*ng)
	rs.excluded = make([]bool, rs.nr*ng)
	for r := range rs.nr {
		for g := range ng {
			rs.ref[r*ng+g] = ref[r*meta.NGates+g]
			rs.excluded[r*ng+g] = mask[r*ng+g] != 0
		}
	}
	return rs, true
}

func TestRingsValid(t *testing.T) {
	levels := []float64{20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75}
	seen := 0
	for _, id := range refIDs {
		t.Run(id, func(t *testing.T) {
			rs, ok := loadRef(t, id)
			if !ok {
				t.Skip("no GeoJSON mask for this reference")
			}
			seen++
			bands := mustIsobands(t, rs.ref, rs.nr, rs.ng, rs.excluded, levels, rs.wrap)
			wrapN := 0.0
			if rs.wrap {
				wrapN = float64(rs.nr)
			}
			rings := 0
			for _, b := range bands {
				for _, p := range b.Polygons {
					for _, r := range append([]Ring{p.Outer}, p.Holes...) {
						rings++
						if msg := ringValid(r, wrapN); msg != "" {
							t.Errorf("band %v-%v: %s (ring of %d points)", b.Lower, b.Upper, msg, len(r))
							return
						}
					}
				}
			}
			t.Logf("%d bands, %d rings, wrap=%v", len(bands), rings, rs.wrap)
		})
	}
	if seen == 0 {
		t.Fatal("no reference scan was loaded")
	}
}

func TestDeterministicAndCancellable(t *testing.T) {
	rs, ok := loadRef(t, "l2-storm")
	if !ok {
		t.Skip("no reference")
	}
	levels := []float64{20, 25, 30, 35}
	a := mustIsobands(t, rs.ref, rs.nr, rs.ng, rs.excluded, levels, rs.wrap)
	b := mustIsobands(t, rs.ref, rs.nr, rs.ng, rs.excluded, levels, rs.wrap)
	if !sameBands(a, b) {
		t.Fatal("two runs differ")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Isobands(ctx, rs.ref, rs.nr, rs.ng, rs.excluded, levels, rs.wrap); err == nil {
		t.Fatal("cancelled context returned no error")
	}
}

func TestBadInputs(t *testing.T) {
	ok := fill(3, 3, 22)
	for name, f := range map[string]func() error{
		"short_values": func() error { _, e := Isobands(t.Context(), ok[:5], 3, 3, nil, []float64{20, 25}, false); return e },
		"short_excluded": func() error {
			_, e := Isobands(t.Context(), ok, 3, 3, make([]bool, 2), []float64{20, 25}, false)
			return e
		},
		"unsorted_levels":   func() error { _, e := Isobands(t.Context(), ok, 3, 3, nil, []float64{25, 20}, false); return e },
		"nan_level":         func() error { _, e := Isobands(t.Context(), ok, 3, 3, nil, []float64{20, math.NaN()}, false); return e },
		"negative_geometry": func() error { _, e := Isobands(t.Context(), ok, -1, 3, nil, []float64{20, 25}, false); return e },
	} {
		if f() == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if b, err := Isobands(t.Context(), nil, 0, 0, nil, []float64{20, 25}, true); err != nil || len(b) != 0 {
		t.Errorf("empty grid: %v %v", b, err)
	}
}

func BenchmarkIsobandsStorm(b *testing.B) {
	rs, ok := loadRef(b, "l2-storm")
	if !ok {
		b.Skip("no reference")
	}
	levels := []float64{20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Isobands(b.Context(), rs.ref, rs.nr, rs.ng, rs.excluded, levels, rs.wrap); err != nil {
			b.Fatal(err)
		}
	}
}

func TestTraceLoopsSplitsAtAPinch(t *testing.T) {
	// One walk 5-0-1-2-0-3-4-5 passes vertex 0 twice: two loops, each
	// visiting every vertex once.
	es := []edge{{5, 0}, {0, 1}, {1, 2}, {2, 0}, {0, 3}, {3, 4}, {4, 5}}
	loops, err := traceLoops(es)
	if err != nil {
		t.Fatal(err)
	}
	if len(loops) != 2 {
		t.Fatalf("got %v, want two loops", loops)
	}
	for _, l := range loops {
		seen := map[int]bool{}
		for _, v := range l {
			if seen[v] {
				t.Errorf("loop %v visits %d twice", l, v)
			}
			seen[v] = true
		}
	}
}

func sameBands(a, b []Band) bool {
	return slices.EqualFunc(a, b, func(x, y Band) bool {
		return x.Lower == y.Lower && x.Upper == y.Upper && slices.EqualFunc(x.Polygons, y.Polygons, func(p, q Polygon) bool {
			return slices.Equal(p.Outer, q.Outer) && slices.EqualFunc(p.Holes, q.Holes, slices.Equal[Ring])
		})
	})
}

func TestCornerMaskKeepsTheTriangleOfThreeValidCorners(t *testing.T) {
	// One quad, constant 22, with each corner masked in turn: the triangle of
	// the other three corners remains, half the quad.
	for corner := range 4 {
		v := fill(2, 2, 22)
		v[corner] = nan32
		bands := mustIsobands(t, v, 2, 2, nil, []float64{20, 25}, false)
		if len(bands) != 1 || len(bands[0].Polygons) != 1 {
			t.Errorf("corner %d: got %+v, want one triangle", corner, bands)
			continue
		}
		if got := bandArea(bands[0]); math.Abs(got-0.5) > 1e-9 {
			t.Errorf("corner %d: got area %v, want 0.5", corner, got)
		}
		if got := len(bands[0].Polygons[0].Outer); got != 4 {
			t.Errorf("corner %d: got %d points, want a closed triangle of 4", corner, got)
		}
	}
	// Excluded corners are masked the same way.
	ex := make([]bool, 4)
	ex[2] = true
	bands := mustIsobands(t, fill(2, 2, 22), 2, 2, ex, []float64{20, 25}, false)
	if len(bands) != 1 || math.Abs(bandArea(bands[0])-0.5) > 1e-9 {
		t.Errorf("excluded corner: got %+v, want a triangle of area 0.5", bands)
	}
}

func TestCornerMaskNeedsExactlyOneInvalidCorner(t *testing.T) {
	for _, bad := range [][]int{{0, 1}, {0, 3}, {0, 2}, {0, 1, 2}} {
		v := fill(2, 2, 22)
		for _, i := range bad {
			v[i] = nan32
		}
		if bands := mustIsobands(t, v, 2, 2, nil, []float64{20, 25}, false); len(bands) != 0 {
			t.Errorf("masked %v: got %+v, want nothing", bad, bands)
		}
	}
}

func TestCornerTriangleInterpolatesAlongTheDiagonal(t *testing.T) {
	// Corner (0,0) masked; (0,1)=10, (1,1)=30, (1,0)=10. The triangle's
	// diagonal runs from (0,1) to (1,0), both 10, so the 20 contour is the
	// segment between the crossings on the two real sides, each halfway:
	// the band 20-25 is the tip at (1,1): the corner triangle with legs 0.5
	// and 0.25 of the way to 25: the 25 crossing is 0.75 of the way.
	v := []float32{nan32, 10, 10, 30}
	bands := mustIsobands(t, v, 2, 2, nil, []float64{20, 25}, false)
	if len(bands) != 1 {
		t.Fatalf("got %+v, want one band", bands)
	}
	// Tip region v>20 is a right triangle with legs 0.5 (area .125); the part
	// above 25 is legs 0.25 (area .03125): band = .125 - .03125 = .09375.
	if got := bandArea(bands[0]); math.Abs(got-0.09375) > 1e-9 {
		t.Errorf("got area %v, want 0.09375", got)
	}
}

func TestValuesBelowTheFirstLevelTakePart(t *testing.T) {
	// A ramp 10, 20, 30 along the gates: the 20 contour sits on gate 1, so
	// the band 20-25 is x in [1, 1.5]; the sub-20 gate is a real value, not
	// no data, and the band does not start at gate 1 by accident.
	const nr, ng = 3, 3
	v := make([]float32, nr*ng)
	for r := range nr {
		for g := range ng {
			v[r*ng+g] = 10 + 10*float32(g)
		}
	}
	bands := mustIsobands(t, v, nr, ng, nil, []float64{20, 25, 30}, false)
	if got := bandArea(findBand(t, bands, 20, 25)); math.Abs(got-0.5*(nr-1)) > 1e-9 {
		t.Errorf("20-25: got area %v, want %v", got, 0.5*(nr-1))
	}
	// With the sub-20 column masked instead, nothing of that edge remains.
	for r := range nr {
		v[r*ng] = nan32
	}
	bands = mustIsobands(t, v, nr, ng, nil, []float64{20, 25, 30}, false)
	if got := bandArea(findBand(t, bands, 20, 25)); math.Abs(got-0.5*(nr-1)) > 1e-9 {
		t.Errorf("masked column: got area %v, want %v", got, 0.5*(nr-1))
	}
}

// signedArea is ∮ x dy over r: the area of a closed ring (counter-clockwise
// positive) and, for a ring winding the radar, the area between it and x = 0.
func signedArea(r Ring) float64 {
	a := 0.0
	for i := 1; i < len(r); i++ {
		a += (r[i-1][0] + r[i][0]) / 2 * (r[i][1] - r[i-1][1])
	}
	return a
}

// contourpyAreaTolerance is the allowed relative gap between a band's area
// here and contourpy's with corner_mask=True on the same grid.
const contourpyAreaTolerance = 0.001

func TestBandAreasMatchContourpyCornerMask(t *testing.T) {
	levels := []float64{20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75}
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
			if err := json.Unmarshal(readRef(t, id+"/contourpy_bands.json"), &want); err != nil {
				t.Fatal(err)
			}
			rs, ok := loadRef(t, id)
			if !ok {
				t.Fatal("no reference scan")
			}
			if rs.nr != want.NRays || rs.ng != want.NGates || rs.wrap != want.Wrap {
				t.Fatalf("got %dx%d wrap=%v, want %dx%d wrap=%v", rs.nr, rs.ng, rs.wrap, want.NRays, want.NGates, want.Wrap)
			}
			got := mustIsobands(t, rs.ref, rs.nr, rs.ng, rs.excluded, levels, rs.wrap)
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
				if gap > contourpyAreaTolerance {
					t.Errorf("%v-%v: got area %v, want %v within %v", w.Lower, w.Upper, area, w.Area, contourpyAreaTolerance)
				}
			}
			t.Logf("worst relative gap %.6f%%", worst*100)
		})
	}
}
