package level2

import (
	"errors"
	"testing"

	"github.com/jacaudi/radar/internal/nexrad/archive2"
	"github.com/jacaudi/radar/internal/scan"
)

// sparseSweep is n radials, the first carrying a REF moment of gates gates
// (no value storage: only the sizes matter to the check).
func sparseSweep(n, gates int) []archive2.Radial {
	rays := make([]archive2.Radial, n)
	rays[0].REF = &archive2.Moment{Gates: gates}
	return rays
}

func TestSweepGatesBoundsPaddedRectangle(t *testing.T) {
	t.Run("real_super_res_sweep_passes", func(t *testing.T) {
		rays := make([]archive2.Radial, 720)
		for i := range rays {
			rays[i].REF = &archive2.Moment{Gates: 1832}
		}
		got, err := sweepGates(rays, refOf)
		if err != nil || got != 1832 {
			t.Errorf("sweepGates = %d, %v; want 1832, nil", got, err)
		}
	})
	t.Run("rectangle_over_the_cap_is_decode_failed", func(t *testing.T) {
		_, err := sweepGates(sparseSweep(maxSweepCells/65535+2, 65535), refOf)
		var se *scan.Error
		if !errors.As(err, &se) || se.Code != scan.DecodeFailed {
			t.Errorf("err = %v, want a decode_failed scan.Error", err)
		}
	})
}

func refOf(r archive2.Radial) *archive2.Moment { return r.REF }
