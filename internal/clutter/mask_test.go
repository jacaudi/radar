package clutter

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
)

const refDir = "../../testdata/reference"

func readFile(tb testing.TB, path string) []byte {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join(refDir, path))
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

func f32s(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

func f64s(b []byte) []float64 {
	v := make([]float64, len(b)/8)
	for i := range v {
		v[i] = math.Float64frombits(binary.LittleEndian.Uint64(b[i*8:]))
	}
	return v
}

// loadRef rebuilds the decoded sweep Python produced for a reference id,
// before the range clip. rho.f32.gz is absent for Level III.
func loadRef(tb testing.TB, id string) *scan.DecodedScan {
	tb.Helper()
	var raw struct {
		NRays        int     `json:"nrays"`
		NGates       int     `json:"ngates"`
		FirstGateM   float64 `json:"first_gate_m"`
		GateSpacingM float64 `json:"gate_spacing_m"`
	}
	if err := json.Unmarshal(readFile(tb, id+"/decoded.json"), &raw); err != nil {
		tb.Fatal(err)
	}
	d := &scan.DecodedScan{
		Azimuth:      f64s(readFile(tb, id+"/az.f64")),
		FirstGateM:   raw.FirstGateM,
		GateSpacingM: raw.GateSpacingM,
		NGates:       raw.NGates,
		REF:          f32s(readFile(tb, id+"/ref.f32.gz")),
	}
	if _, err := os.Stat(filepath.Join(refDir, id, "rho.f32.gz")); err == nil {
		d.RHO = f32s(readFile(tb, id+"/rho.f32.gz"))
	}
	if len(d.Azimuth) != raw.NRays || len(d.REF) != raw.NRays*raw.NGates {
		tb.Fatalf("%s: %d rays, %d REF values, want %d x %d", id, len(d.Azimuth), len(d.REF), raw.NRays, raw.NGates)
	}
	return d
}

func compare(t *testing.T, d *scan.DecodedScan, got []bool, want []byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("mask has %d gates, reference %d", len(got), len(want))
	}
	var n int
	var first []string
	for i, g := range got {
		if g == (want[i] != 0) {
			continue
		}
		n++
		if len(first) < 10 {
			first = append(first, fmt.Sprintf("(%d,%d)", i/d.NGates, i%d.NGates))
		}
	}
	if n > 0 {
		t.Errorf("%d of %d gates differ (%.4f%%); first (ray,gate): %v", n, len(got), 100*float64(n)/float64(len(got)), first)
	}
}

func TestMaskMatchesPyART(t *testing.T) {
	for _, id := range []string{"katx", "ktlx-smoke", "l2-storm", "l2-progress", "tlx-n0b", "n0q-2022"} {
		t.Run(id, func(t *testing.T) {
			d := loadRef(t, id)
			render.ClipToRange(d, 230)
			for _, tc := range []struct {
				name   string
				minDBZ float64
			}{{"mask_png.u8.gz", 15.0}, {"mask_geojson.u8.gz", 20.0}} {
				got, err := Mask(t.Context(), d, tc.minDBZ, 0.85, 10, true)
				if err != nil {
					t.Fatal(err)
				}
				var kept int
				for _, x := range got {
					if !x {
						kept++
					}
				}
				t.Logf("%s: %d of %d gates kept, Spans360 = %v", tc.name, kept, len(got), d.Spans360())
				t.Run(tc.name, func(t *testing.T) { compare(t, d, got, readFile(t, id+"/"+tc.name)) })
			}
		})
	}
}

// small builds a rays x gates sweep of finite 30 dBZ values with azimuths
// spanning span degrees.
func small(rays, gates int, span float64) *scan.DecodedScan {
	d := &scan.DecodedScan{Azimuth: make([]float64, rays), NGates: gates, REF: make([]float32, rays*gates)}
	for i := range d.Azimuth {
		d.Azimuth[i] = span * float64(i) / float64(rays-1)
	}
	for i := range d.REF {
		d.REF[i] = 30
	}
	return d
}

func TestDisabledMasksOnlyInvalid(t *testing.T) {
	d := small(3, 4, 350)
	d.RHO = make([]float32, len(d.REF))
	for i := range d.RHO {
		d.RHO[i] = 0.1 // would exclude everything if the RHO rule ran
	}
	d.REF[1] = float32(math.NaN())
	d.REF[5] = 5 // below any floor, but valid
	got, err := Mask(t.Context(), d, 15, 0.85, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	for i, g := range got {
		if g != (i == 1) {
			t.Errorf("gate %d excluded = %v, want %v", i, g, i == 1)
		}
	}
}

func TestThresholdsAreStrictAndExcludeNaN(t *testing.T) {
	d := small(1, 6, 0)
	d.REF = []float32{14.9, 15, 15.1, 30, 30, 30}
	d.RHO = []float32{0.99, 0.99, 0.99, 0.849, 0.85, float32(math.NaN())}
	got, err := Mask(t.Context(), d, 15, 0.85, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{true, false, false, true, false, true}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("gate %d excluded = %v, want %v", i, got[i], want[i])
		}
	}
	d.RHO = nil // Level III: the RHO rule does not run
	got, _ = Mask(t.Context(), d, 15, 0.85, 0, true)
	for i, w := range []bool{true, false, false, false, false, false} {
		if got[i] != w {
			t.Errorf("no RHO: gate %d excluded = %v, want %v", i, got[i], w)
		}
	}
}

func TestSeamJoinedOnlyFor360(t *testing.T) {
	// Two 2-gate pieces, one at ray 0 and one at the last ray, same gates.
	// Apart they are 2 gates each (< 4); across the seam they are 4.
	build := func(span float64) *scan.DecodedScan {
		d := small(10, 5, span)
		nan := float32(math.NaN())
		for i := range d.REF {
			d.REF[i] = nan
		}
		for _, r := range []int{0, 9} {
			d.REF[r*5+1], d.REF[r*5+2] = 30, 30
		}
		return d
	}
	for _, tc := range []struct {
		name     string
		span     float64
		wantKept bool
	}{{"full_circle", 358, true}, {"sector", 350, false}} {
		t.Run(tc.name, func(t *testing.T) {
			d := build(tc.span)
			if d.Spans360() != tc.wantKept {
				t.Fatalf("Spans360 = %v, fixture is wrong", d.Spans360())
			}
			got, err := Mask(t.Context(), d, 15, 0.85, 4, true)
			if err != nil {
				t.Fatal(err)
			}
			if kept := !got[1]; kept != tc.wantKept {
				t.Errorf("ray 0 piece kept = %v, want %v", kept, tc.wantKept)
			}
		})
	}
}

func TestMaskHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Mask(ctx, small(4, 4, 350), 15, 0.85, 10, true); err == nil {
		t.Error("Mask on a cancelled context returned nil")
	}
}

func TestMaskRejectsMismatchedShape(t *testing.T) {
	d := small(4, 4, 350)
	d.REF = d.REF[:5]
	if _, err := Mask(t.Context(), d, 15, 0.85, 10, true); err == nil {
		t.Error("short REF accepted")
	}
}

func BenchmarkMaskStorm(b *testing.B) {
	d := loadRef(b, "l2-storm")
	render.ClipToRange(d, 230)
	for b.Loop() {
		if _, err := Mask(b.Context(), d, 15, 0.85, 10, true); err != nil {
			b.Fatal(err)
		}
	}
}
