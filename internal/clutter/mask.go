package clutter

import (
	"context"
	"fmt"
	"math"

	"github.com/jacaudi/radar/internal/scan"
)

// Mask returns the gates to exclude from a sweep, rays×gates row-major, true
// meaning excluded. It reproduces Py-ART's GateFilter.gate_excluded for the
// Python stack (exclude_invalid, exclude_below on REF, exclude_below on RHO
// when present, despeckle_field):
//
//   - a gate whose REF is NaN or infinite is excluded;
//   - when enabled, a gate whose REF is strictly below minDBZ is excluded;
//   - when enabled and the volume carries RHO (d.RHO != nil), a gate whose RHO
//     is NaN or strictly below minRHO is excluded;
//   - when enabled, connected groups (8-neighbourhood) of the remaining gates
//     smaller than despeckle gates are excluded, joined across the azimuth
//     seam only on a 360-degree sweep.
//
// With enabled false only the invalid gates are masked.
func Mask(ctx context.Context, d *scan.DecodedScan, minDBZ, minRHO float64, despeckle int, enabled bool) ([]bool, error) {
	rays, gates := d.NRays(), d.NGates
	if gates < 0 || len(d.REF) != rays*gates || (d.RHO != nil && len(d.RHO) != len(d.REF)) {
		return nil, fmt.Errorf("clutter: REF has %d values, want %d rays x %d gates", len(d.REF), rays, gates)
	}
	excluded := make([]bool, len(d.REF))
	for r := range rays {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("clutter mask: %w", err)
		}
		for i := r * gates; i < (r+1)*gates; i++ {
			excluded[i] = gateExcluded(d, i, minDBZ, minRHO, enabled)
		}
	}
	if !enabled {
		return excluded, nil
	}
	if err := despeckleField(ctx, d, excluded, despeckle); err != nil {
		return nil, err
	}
	return excluded, nil
}

// gateExcluded applies the per-gate rules to gate i.
func gateExcluded(d *scan.DecodedScan, i int, minDBZ, minRHO float64, enabled bool) bool {
	v := float64(d.REF[i])
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return true
	}
	if !enabled || v < minDBZ {
		return enabled
	}
	if d.RHO == nil {
		return false
	}
	rho := float64(d.RHO[i])
	return math.IsNaN(rho) || rho < minRHO
}
