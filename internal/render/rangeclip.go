package render

import (
	"math"

	"github.com/jacaudi/radar/internal/scan"
)

// ClipToRange turns every gate farther than limitKM from the radar into NaN,
// in REF and, when the sweep carries it, in RHO. The shape is unchanged: a
// clipped gate stays in the array so the arrays keep matching the geometry.
// Like the Python original it narrows the valid set only; a gate already NaN
// stays NaN. A gate exactly at the limit is kept (the comparison is strict).
//
// It is applied once, between decode and render, so both output formats and
// the bbox describe the same data.
func ClipToRange(d *scan.DecodedScan, limitKM float64) {
	if d.NGates <= 0 {
		return
	}
	limitM := limitKM * 1000
	nan := float32(math.NaN())
	// Gates are in range order, so the first clipped column ends the keep run.
	keep := d.NGates
	for g := range d.NGates {
		if d.FirstGateM+float64(g)*d.GateSpacingM > limitM {
			keep = g
			break
		}
	}
	if keep == d.NGates {
		return
	}
	for _, field := range [][]float32{d.REF, d.RHO} {
		for off := 0; off+d.NGates <= len(field); off += d.NGates {
			for i := off + keep; i < off+d.NGates; i++ {
				field[i] = nan
			}
		}
	}
}
