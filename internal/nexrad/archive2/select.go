package archive2

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// elevationToleranceDeg is how far above the lowest fixed angle a sweep may
// sit and still count as a lowest-tilt cut (level2.py _ELEVATION_TOLERANCE_DEG).
const elevationToleranceDeg = 0.15

// Selected is the sweep chosen for rendering, with the volume facts around it.
type Selected struct {
	VCP        int
	SweepIndex int // index into the volume's sweeps, which are in VCP order
	FixedAngle float64
	Radials    []Radial
	Lat, Lon   float64
	// Start is the sweep's own first radial time, not the volume start: a
	// SAILS repeat can be minutes into the volume.
	Start time.Time
}

// DecodeLowest decodes raw up to the end of the lowest-tilt cuts and returns
// the sweep selectSweep picks. It reads no further than that, so an
// in-progress volume or a full one costs only the records it needs. The
// errors are Decode's; a volume header without a VCP is decode_failed.
func DecodeLowest(ctx context.Context, raw []byte) (*Selected, error) {
	return decodeLowest(ctx, raw, newBudget(defaultLimits()), decodeOptions{})
}

func decodeLowest(ctx context.Context, raw []byte, b *budget, opts decodeOptions) (*Selected, error) {
	v, err := loadVolume(ctx, raw, b, opts, true)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, decodeFailed(err)
	}
	if v.VCP == 0 { // 0 is not a valid VCP: refuse rather than report one
		return nil, &scan.Error{Code: scan.DecodeFailed, Detail: "volume header carries no VCP"}
	}
	i, err := selectSweep(v)
	if err != nil {
		return nil, err
	}
	s := v.Sweeps[i]
	return &Selected{
		VCP:        v.VCP,
		SweepIndex: i,
		FixedAngle: sweepAngle(v, s),
		Radials:    s.Radials,
		Lat:        v.Lat,
		Lon:        v.Lon,
		Start:      s.Radials[0].Time,
	}, nil
}

// normalizeAngle mirrors Py-ART: an angle past 180 is negative, and the
// result is held as float32.
func normalizeAngle(a float64) float64 {
	if a > 180 {
		a -= 360
	}
	return float64(float32(a))
}

// sweepAngle is the sweep's fixed angle: its cut's elevation from Message 5,
// else its first radial's elevation if the VCP does not list the cut.
func sweepAngle(v *Volume, s Sweep) float64 {
	if i := s.ElevationNumber - 1; i >= 0 && i < len(v.FixedAngles) {
		return normalizeAngle(v.FixedAngles[i])
	}
	return normalizeAngle(s.Radials[0].Elevation)
}

// lastLowestCut is the elevation number of the last cut within tolerance of
// the lowest in the VCP's angle list, or 0 for an empty list.
func lastLowestCut(angles []float64) int {
	if len(angles) == 0 {
		return 0
	}
	lowest := math.Inf(1)
	for _, a := range angles {
		lowest = math.Min(lowest, normalizeAngle(a))
	}
	last := 0
	for i, a := range angles {
		if normalizeAngle(a)-lowest <= elevationToleranceDeg {
			last = i + 1
		}
	}
	return last
}

// selectSweep returns the index of the sweep to render (level2.py
// select_sweep): the last surveillance cut within tolerance of the lowest
// fixed angle. Last because fresher; surveillance, meaning a volume that
// carries velocity has none in this sweep, because a Doppler cut's
// reflectivity is range-folded. Failing that, the last candidate with
// reflectivity, then the last candidate. Sweeps are in VCP order, not sorted
// by elevation.
//
// Whether the volume carries velocity at all only matters through the
// candidates, so a volume cut short after them selects as the whole one does:
// with no velocity among them none is surveillance, and the last with
// reflectivity wins, which is also what the surveillance rule would pick.
func selectSweep(v *Volume) (int, error) {
	if len(v.Sweeps) == 0 {
		return 0, &scan.Error{Code: scan.DecodeFailed, Detail: "volume has no sweeps"}
	}
	angles := make([]float64, len(v.Sweeps))
	for i, s := range v.Sweeps {
		angles[i] = sweepAngle(v, s)
	}
	lowest := slices.Min(angles)
	hasVEL := slices.ContainsFunc(v.Sweeps, func(s Sweep) bool {
		return slices.ContainsFunc(s.Radials, func(r Radial) bool { return r.VEL != nil })
	})

	last, lastWithREF, lastSurveillance := -1, -1, -1
	for i, s := range v.Sweeps {
		if angles[i]-lowest > elevationToleranceDeg {
			continue
		}
		last = i
		if !hasValid(s, func(r Radial) *Moment { return r.REF }) {
			continue
		}
		lastWithREF = i
		if hasVEL && !hasValid(s, func(r Radial) *Moment { return r.VEL }) {
			lastSurveillance = i
		}
	}
	switch {
	case lastSurveillance >= 0:
		return lastSurveillance, nil
	case lastWithREF >= 0:
		return lastWithREF, nil
	}
	return last, nil // the minimum is within tolerance of itself, so last >= 0
}

// hasValid reports whether any gate of the picked moment in s is not NaN.
func hasValid(s Sweep, pick func(Radial) *Moment) bool {
	for _, r := range s.Radials {
		if m := pick(r); m != nil && slices.ContainsFunc(m.Values, func(x float32) bool { return x == x }) {
			return true
		}
	}
	return false
}
