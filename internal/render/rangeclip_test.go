package render

import (
	"math"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

// sweep returns a 4-ray, 600-gate sweep (first gate 2125 m, 250 m spacing, so
// gate i lies at 2.125 + 0.25*i km) whose every gate holds a finite value in
// REF and RHO.
func sweep() *scan.DecodedScan {
	const rays, gates = 4, 600
	d := &scan.DecodedScan{
		Azimuth:      []float64{0, 90, 180, 270},
		FirstGateM:   2125,
		GateSpacingM: 250,
		NGates:       gates,
		REF:          make([]float32, rays*gates),
		RHO:          make([]float32, rays*gates),
	}
	for i := range d.REF {
		d.REF[i] = 30
		d.RHO[i] = 0.99
	}
	return d
}

func finiteRanges(d *scan.DecodedScan, v []float32) (n int, maxKM float64) {
	for i, x := range v {
		if math.IsNaN(float64(x)) {
			continue
		}
		n++
		km := (d.FirstGateM + float64(i%d.NGates)*d.GateSpacingM) / 1000
		maxKM = max(maxKM, km)
	}
	return n, maxKM
}

func TestClipToRange(t *testing.T) {
	t.Run("gates_beyond_the_limit_are_dropped", func(t *testing.T) {
		d := sweep()
		if _, far := finiteRanges(d, d.REF); far <= 100 {
			t.Fatalf("fixture reaches only %.1f km", far)
		}
		ClipToRange(d, 100)
		n, far := finiteRanges(d, d.REF)
		if n == 0 || far > 100 {
			t.Errorf("after clip: %d finite gates, farthest %.3f km, want > 0 and <= 100", n, far)
		}
		if nr, farR := finiteRanges(d, d.RHO); nr != n || farR > 100 {
			t.Errorf("RHO: %d finite gates, farthest %.3f km; REF has %d", nr, farR, n)
		}
	})

	t.Run("gates_inside_the_limit_survive", func(t *testing.T) {
		d := sweep()
		var want int
		for i := range d.REF {
			if (d.FirstGateM+float64(i%d.NGates)*d.GateSpacingM)/1000 <= 100 {
				want++
			}
		}
		ClipToRange(d, 100)
		if n, _ := finiteRanges(d, d.REF); n != want {
			t.Errorf("finite gates = %d, want %d", n, want)
		}
	})

	t.Run("a_limit_past_the_sweep_changes_nothing", func(t *testing.T) {
		d := sweep()
		before := len(d.REF)
		ClipToRange(d, 460)
		if n, _ := finiteRanges(d, d.REF); n != before {
			t.Errorf("finite gates = %d, want %d", n, before)
		}
		if len(d.REF) != before || len(d.RHO) != before {
			t.Errorf("shape changed: REF %d RHO %d, want %d", len(d.REF), len(d.RHO), before)
		}
	})

	t.Run("a_gate_exactly_at_the_limit_stays", func(t *testing.T) {
		d := sweep()
		d.FirstGateM, d.GateSpacingM = 0, 1000
		ClipToRange(d, 230)
		if _, far := finiteRanges(d, d.REF); far != 230 {
			t.Errorf("farthest kept gate = %v km, want 230", far)
		}
	})

	// Python decoded Level III with 249.75 m (N0B) and 999 m (N0Q) spacings;
	// Go uses 250 m and 1000 m. At the 230 km service limit both keep the
	// same gates.
	t.Run("level3_spacings_clip_the_same_gates_at_230km", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			gates        int
			pythonM, goM float64
		}{{"n0b", 1840, 249.75, 250}, {"n0q", 460, 999, 1000}} {
			kept := func(spacing float64) (n int) {
				d := &scan.DecodedScan{
					Azimuth: []float64{0}, NGates: tc.gates, GateSpacingM: spacing,
					REF: make([]float32, tc.gates),
				}
				ClipToRange(d, 230)
				for _, v := range d.REF {
					if !math.IsNaN(float64(v)) {
						n++
					}
				}
				return n
			}
			// the zero-valued REF is finite, so the count is the kept gates
			if p, g := kept(tc.pythonM), kept(tc.goM); p != g {
				t.Errorf("%s: %v m keeps %d gates, %v m keeps %d", tc.name, tc.pythonM, p, tc.goM, g)
			}
		}
	})

	t.Run("nil_rho_is_left_nil", func(t *testing.T) {
		d := sweep()
		d.RHO = nil
		ClipToRange(d, 100)
		if d.RHO != nil {
			t.Error("RHO became non-nil")
		}
	})
}
