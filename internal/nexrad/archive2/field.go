package archive2

import (
	"context"
	"fmt"

	"github.com/jacaudi/radar/internal/scan"
)

// Field names a moment other than reflectivity that a product is drawn from.
type Field int

// The fields DecodeTiltField reads.
const (
	FieldVEL Field = iota + 1 // radial velocity, m/s
	FieldZDR                  // differential reflectivity, dB
	FieldRHO                  // correlation coefficient, unitless
)

// String names the field as the ICD's data block does.
func (f Field) String() string {
	switch f {
	case FieldVEL:
		return "VEL"
	case FieldZDR:
		return "ZDR"
	case FieldRHO:
		return "RHO"
	}
	return fmt.Sprintf("Field(%d)", int(f))
}

// Of returns the field's moment of r, nil when r does not carry it.
func (f Field) Of(r Radial) *Moment {
	switch f {
	case FieldVEL:
		return r.VEL
	case FieldZDR:
		return r.ZDR
	case FieldRHO:
		return r.RHO
	}
	return nil
}

// DecodeTiltField is DecodeTilt for a product drawn from field f: it decodes
// up to the end of the tilt's cuts (1 the lowest) and returns the one
// selectFieldSweep picks. Reflectivity keeps DecodeTilt and its
// surveillance-cut rule. Its errors are DecodeTilt's.
func DecodeTiltField(ctx context.Context, raw []byte, tilt int, f Field) (*Selected, error) {
	if tilt < 1 {
		return nil, &scan.Error{Code: scan.Unsupported, Detail: "tilt must be a whole number of 1 or more"}
	}
	return decodeTiltWith(ctx, raw, newBudget(defaultLimits()), decodeOptions{}, tilt, func(v *Volume, tilt int) (int, error) {
		return selectFieldSweep(v, tilt, f)
	})
}

// selectFieldSweep returns the index of the sweep of the tilt-th distinct
// angle that f is drawn from. Velocity is measured only in the Doppler cut of
// a split cut, so for VEL it is the last cut of the tilt with a valid VEL
// gate. The dual-pol fields are taken from the surveillance cut, as
// reflectivity is, for its long unambiguous range: the last cut with a valid
// gate of f and none of VEL; failing that, the last cut with a valid gate of f.
// With SAILS that is the last repeat. A tilt the VCP lacks, or the volume has
// not reached, fails as selectTilt does. A volume that has reached the tilt
// but carries no valid gate of f there has not scanned the field's cut yet
// (velocity, at the start of every volume): no_recent_scan wrapping
// scan.ErrTiltNotScanned, so the pipeline serves the volume before it, as it
// does for a tilt not reached (issue #47).
func selectFieldSweep(v *Volume, tilt int, f Field) (int, error) {
	i, err := selectTilt(v, tilt)
	if err != nil {
		return 0, err
	}
	angles := sweepAngles(v)
	target := angles[i]
	found, surveillance := -1, -1
	for j, s := range v.Sweeps {
		if !onTilt(angles[j], target) || !hasValid(s, f.Of) {
			continue
		}
		found = j
		if !hasValid(s, FieldVEL.Of) {
			surveillance = j
		}
	}
	if f != FieldVEL && surveillance >= 0 {
		found = surveillance
	}
	if found < 0 {
		return 0, &scan.Error{
			Code:   scan.NoRecentScan,
			Detail: fmt.Sprintf("the volume has not scanned %s at tilt %d (%.1f°) yet", f, max(tilt, 1), target),
			Err:    scan.ErrTiltNotScanned,
		}
	}
	return found, nil
}
