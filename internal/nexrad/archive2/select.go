package archive2

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// elevationToleranceDeg is how far from a tilt's fixed angle a sweep may sit
// and still count as a cut of that tilt (level2.py _ELEVATION_TOLERANCE_DEG,
// which applied it to the lowest tilt).
const elevationToleranceDeg = 0.15

// Selected is the sweep chosen for rendering, with the volume facts around it.
type Selected struct {
	VCP        int
	SweepIndex int // index into the volume's sweeps, which are in VCP order
	// Tilt is the 1-based index of the sweep's angle among the VCP's
	// distinct angles (tiltAngles).
	Tilt       int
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
	return DecodeTilt(ctx, raw, 1)
}

// DecodeTilt is DecodeLowest for the tilt-th distinct angle of the VCP, 1
// being the lowest: it reads up to the end of that tilt's cuts and picks
// among them by the same rules. A tilt below 1 is unsupported; a tilt the VCP
// does not have is no_recent_scan listing the tilts it has, and one the
// volume stops before is no_recent_scan wrapping scan.ErrTiltNotScanned.
func DecodeTilt(ctx context.Context, raw []byte, tilt int) (*Selected, error) {
	if tilt < 1 {
		return nil, &scan.Error{Code: scan.Unsupported, Detail: "tilt must be a whole number of 1 or more"}
	}
	return decodeTilt(ctx, raw, newBudget(defaultLimits()), decodeOptions{}, tilt)
}

func decodeTilt(ctx context.Context, raw []byte, b *budget, opts decodeOptions, tilt int) (*Selected, error) {
	return decodeTiltWith(ctx, raw, b, opts, tilt, selectTilt)
}

// decodeTiltWith decodes up to the end of the tilt's cuts and returns the
// sweep pick chooses among them.
func decodeTiltWith(ctx context.Context, raw []byte, b *budget, opts decodeOptions, tilt int, pick func(*Volume, int) (int, error)) (*Selected, error) {
	v, err := loadVolume(ctx, raw, b, opts, tilt)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, decodeFailed(err)
	}
	if v.VCP == 0 { // 0 is not a valid VCP: refuse rather than report one
		return nil, &scan.Error{Code: scan.DecodeFailed, Detail: "volume header carries no VCP"}
	}
	i, err := pick(v, tilt)
	if err != nil {
		return nil, err
	}
	s := v.Sweeps[i]
	return &Selected{
		VCP:        v.VCP,
		SweepIndex: i,
		Tilt:       tilt,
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

// tiltAngles are the distinct angles of a VCP's cut list, ascending: the
// tilts, numbered from 1. Cuts within tolerance of a tilt's lowest cut are
// that tilt, so a SAILS repeat or a split surveillance/Doppler pair is one.
func tiltAngles(angles []float64) []float64 {
	sorted := make([]float64, len(angles))
	for i, a := range angles {
		sorted[i] = normalizeAngle(a)
	}
	slices.Sort(sorted)
	var out []float64
	for _, a := range sorted {
		if len(out) == 0 || a-out[len(out)-1] > elevationToleranceDeg {
			out = append(out, a)
		}
	}
	return out
}

// onTilt reports whether angle a is a cut of the tilt at angle target. It
// assumes tilts more than twice the tolerance apart, so no cut is on two;
// the closest in any VCP are 0.4° apart.
func onTilt(a, target float64) bool { return math.Abs(a-target) <= elevationToleranceDeg }

// lastCutOfTilt is the elevation number of the last cut of the tilt-th
// distinct angle in the VCP's angle list, or 0 when the list has no such
// tilt (an empty list has none).
func lastCutOfTilt(angles []float64, tilt int) int {
	tilts := tiltAngles(angles)
	if tilt < 1 || tilt > len(tilts) {
		return 0
	}
	last := 0
	for i, a := range angles {
		if onTilt(normalizeAngle(a), tilts[tilt-1]) {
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
	lowest := slices.Min(sweepAngles(v))
	return pickCut(v, lowest), nil // the minimum is within tolerance of itself
}

// selectTilt is selectSweep for the tilt-th distinct angle of the VCP (of
// the sweeps read, when Message 5 lists no cuts). Tilt 1 is selectSweep
// itself, so the lowest tilt keeps its rule exactly.
func selectTilt(v *Volume, tilt int) (int, error) {
	if tilt <= 1 || len(v.Sweeps) == 0 {
		return selectSweep(v)
	}
	angles := sweepAngles(v)
	listed := v.FixedAngles
	if len(listed) == 0 {
		listed = angles
	}
	tilts := tiltAngles(listed)
	if tilt > len(tilts) {
		return 0, &scan.Error{Code: scan.NoRecentScan, Detail: fmt.Sprintf("VCP %d has no tilt %d; its tilts are %s", v.VCP, tilt, tiltList(tilts, nil))}
	}
	target := tilts[tilt-1]
	if !slices.ContainsFunc(angles, func(a float64) bool { return onTilt(a, target) }) {
		scanned := func(t float64) bool { return slices.ContainsFunc(angles, func(a float64) bool { return onTilt(a, t) }) }
		return 0, &scan.Error{
			Code:   scan.NoRecentScan,
			Detail: fmt.Sprintf("the volume has not scanned tilt %d (%.1f°); it has %s", tilt, target, tiltList(tilts, scanned)),
			Err:    scan.ErrTiltNotScanned,
		}
	}
	return pickCut(v, target), nil
}

// sweepAngles is the fixed angle of each sweep, in sweep order.
func sweepAngles(v *Volume) []float64 {
	angles := make([]float64, len(v.Sweeps))
	for i, s := range v.Sweeps {
		angles[i] = sweepAngle(v, s)
	}
	return angles
}

// pickCut is the selection rule of selectSweep among the cuts of the tilt at
// angle target, of which v holds at least one.
func pickCut(v *Volume, target float64) int {
	hasVEL := slices.ContainsFunc(v.Sweeps, func(s Sweep) bool {
		return slices.ContainsFunc(s.Radials, func(r Radial) bool { return r.VEL != nil })
	})
	last, lastWithREF, lastSurveillance := -1, -1, -1
	for i, s := range v.Sweeps {
		if !onTilt(sweepAngle(v, s), target) {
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
		return lastSurveillance
	case lastWithREF >= 0:
		return lastWithREF
	}
	return last
}

// tiltList is "1=0.5° 2=0.9° …": each tilt with its angle, those keep
// accepts only (every one when keep is nil).
func tiltList(tilts []float64, keep func(float64) bool) string {
	var parts []string
	for i, t := range tilts {
		if keep == nil || keep(t) {
			parts = append(parts, fmt.Sprintf("%d=%.1f°", i+1, t))
		}
	}
	return strings.Join(parts, " ")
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
