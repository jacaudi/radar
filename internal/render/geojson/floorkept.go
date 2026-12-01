package geojson

import (
	"math"

	"github.com/jacaudi/radar/internal/scan"
)

// floorKept returns the mask to contour with: excluded, except that a gate
// the dBZ floor alone excluded is cleared, so its real REF takes part as data.
//
// This is the "C" rule of the owner's isoband decision (option 2, 2026-11-30).
// The floor is a data floor, not a claim that the echo stops at the last gate
// above it: a gate reading 12 dBZ next to one reading 30 puts the 20 dBZ edge
// between them, and contouring the 30 dBZ gate against NaN would put the
// edge on the gate's own cell boundary instead. Values below the first level
// fall in no band, so the gate adds area only through that interpolation.
//
// A gate keeps its exclusion when it is excluded for any other reason:
//
//   - REF is NaN or infinite (invalid, or beyond the range clip);
//   - REF is not below the floor (so the exclusion is despeckle's);
//   - RHO is present and NaN or below the RHO floor (non-meteorological).
//
// clutter.Mask excludes in that order and despeckle only removes gates that
// survived the floor, so the four reasons are disjoint and the rule needs
// only the two floors and the arrays.
//
// The rule is off, and excluded is returned as given, when floors is nil
// (unknown floors), or when the floor lies above the first contour level: a
// gate the caller asked to drop at 25 dBZ must not bring back a 20-25 band.
//
// excluded is never modified. A nil excluded means no gate is excluded.
func floorKept(d *scan.DecodedScan, excluded []bool, floors *scan.MaskFloors, firstLevel float64) []bool {
	if excluded == nil {
		excluded = make([]bool, len(d.REF))
	}
	if floors == nil || floors.MinDBZ > firstLevel {
		return excluded
	}
	out := make([]bool, len(excluded))
	copy(out, excluded)
	for i, ex := range excluded {
		if !ex {
			continue
		}
		v := float64(d.REF[i])
		if math.IsNaN(v) || math.IsInf(v, 0) || v >= floors.MinDBZ {
			continue
		}
		if d.RHO != nil {
			if rho := float64(d.RHO[i]); math.IsNaN(rho) || rho < floors.MinRHO {
				continue
			}
		}
		out[i] = false
	}
	return out
}
