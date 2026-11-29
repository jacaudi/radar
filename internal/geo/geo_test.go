package geo

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

const refDir = "../../testdata/reference"

func readF64(t *testing.T, path string) []float64 {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(refDir, path))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(path) == ".gz" {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(zr); err != nil {
			t.Fatal(err)
		}
		b = buf.Bytes()
	}
	v := make([]float64, len(b)/8)
	for i := range v {
		v[i] = math.Float64frombits(binary.LittleEndian.Uint64(b[i*8:]))
	}
	return v
}

func TestLCCMatchesPROJ(t *testing.T) {
	g := readF64(t, "lcc_grid.f64.gz")
	if len(g) != 163*441*6 {
		t.Fatalf("grid has %d values, want %d", len(g), 163*441*6)
	}
	var worst float64
	for i := 0; i+6 <= len(g); i += 6 {
		x, y := NewLCC(g[i], g[i+1]).Forward(g[i+2], g[i+3])
		worst = max(worst, math.Hypot(x-g[i+4], y-g[i+5]))
	}
	t.Logf("max error %.4f m", worst)
	if worst > 1 {
		t.Errorf("max error %.4f m, want <= 1 m", worst)
	}
}

func TestLCCRoundTrip(t *testing.T) {
	g := readF64(t, "lcc_grid.f64.gz")
	for i := 0; i+6 <= len(g); i += 6 {
		p := NewLCC(g[i], g[i+1])
		x, y := p.Forward(g[i+2], g[i+3])
		lon, lat, ok := p.Inverse(x, y)
		if !ok {
			t.Errorf("row %d: Inverse not ok", i/6)
			continue
		}
		dlon := math.Remainder(lon-g[i+2], 360)
		if math.Abs(dlon) > 1e-9 || math.Abs(lat-g[i+3]) > 1e-9 {
			t.Errorf("row %d: got (%v, %v), want (%v, %v)", i/6, lon, lat, g[i+2], g[i+3])
		}
	}
}

func TestLCCInverseUndefined(t *testing.T) {
	p := NewLCC(40, -100)
	if _, _, ok := p.Inverse(math.NaN(), 0); ok {
		t.Error("NaN input: ok = true")
	}
	if _, _, ok := p.Inverse(math.Inf(1), 0); ok {
		t.Error("Inf input: ok = true")
	}
}

func TestGeodesicRoundTrip(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 200 {
		lat := r.Float64()*140 - 70
		lon := r.Float64()*360 - 180
		az := r.Float64()*2*math.Pi - math.Pi
		s := 1000 + r.Float64()*999000
		lat2, lon2 := Direct(lat, lon, az, s)
		az2, s2 := Inverse(lat, lon, lat2, lon2)
		if d := math.Abs(math.Remainder(az2-az, 2*math.Pi)); d > 1e-9 {
			t.Errorf("pair %d: az off by %g rad", i, d)
		}
		if d := math.Abs(s2 - s); d > 1e-3 {
			t.Errorf("pair %d: s off by %g m", i, d)
		}
	}
}

func TestInverseCoincident(t *testing.T) {
	if az, s := Inverse(48, -122, 48, -122); az != 0 || s != 0 {
		t.Errorf("Inverse coincident = (%v, %v), want (0, 0)", az, s)
	}
}

func TestGatePlacementMatchesReference(t *testing.T) {
	var meta struct {
		Lat0      float64 `json:"lat0"`
		Lon0      float64 `json:"lon0"`
		EdgeShape [2]int  `json:"edge_shape"`
	}
	raw, err := os.ReadFile(filepath.Join(refDir, "katx", "placement.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	az, el, rg := readF64(t, "katx/az.f64"), readF64(t, "katx/el.f64"), readF64(t, "katx/range.f64")
	ref := readF64(t, "katx/placement.f64.gz")
	azE, elE, rgE := AzimuthEdges(az), ElevationEdges(el), RangeEdges(rg)
	if len(azE) != meta.EdgeShape[0] || len(rgE) != meta.EdgeShape[1] {
		t.Fatalf("edge shape %dx%d, want %v", len(azE), len(rgE), meta.EdgeShape)
	}
	p := NewLCC(meta.Lat0, meta.Lon0)
	var worst float64
	k := 0
	for i := range azE {
		for j := range rgE {
			x, y := AntennaToXY(rgE[j], azE[i], elE[i])
			lat, lon := Direct(meta.Lat0, meta.Lon0, math.Atan2(x, y), math.Hypot(x, y))
			X, Y := p.Forward(lon, lat)
			worst = max(worst, math.Hypot(X-ref[2*k], Y-ref[2*k+1]))
			k++
		}
	}
	t.Logf("%d vertices, max error %.4f m", k, worst)
	if worst > 1 {
		t.Errorf("max error %.4f m, want <= 1 m", worst)
	}
}

func TestSlantRangeInvertsBeam(t *testing.T) {
	for r := 2000.0; r <= 460000; r += 2000 {
		x, y := AntennaToXY(r, 0, 0.5)
		got := SlantRange(math.Hypot(x, y), 0.5)
		if math.Abs(got-r) > 1e-3 {
			t.Errorf("range %v: SlantRange = %v", r, got)
		}
	}
}

func TestWGSEccentricityConstant(t *testing.T) {
	const e = wgsE // must be a constant, not a package variable
	if d := math.Abs(e - math.Sqrt(wgsE2)); d > 1e-16 {
		t.Errorf("wgsE = %.17g, sqrt(wgsE2) = %.17g, differ by %g", e, math.Sqrt(wgsE2), d)
	}
}
