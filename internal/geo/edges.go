package geo

import (
	"math"
	"math/cmplx"
	"slices"
)

// spans360Delta is the gap, in degrees, tolerated at a sweep's edges before it
// stops counting as a full circle (Py-ART's DELTA).
const spans360Delta = 5.0

// Spans360 reports whether az, the azimuths of one sweep, describe a full
// 360-degree PPI. It ports Py-ART 2.2.5 correct/despeckle.py _check_for_360
// with delta = 5.0: strict comparisons throughout, the first-to-last gap check,
// the max-min check, and the two sine checks that reject a narrow sector
// straddling north. An empty sweep is not a full circle.
func Spans360(az []float64) bool {
	if len(az) == 0 {
		return false
	}
	const delta = spans360Delta
	gap := math.Abs(az[0] - az[len(az)-1])
	if !(gap < delta || gap > 360-delta) {
		return false
	}
	lo, hi := az[0], az[0]
	for _, a := range az {
		lo, hi = math.Min(lo, a), math.Max(hi, a)
	}
	if !(hi-lo > 360-delta) {
		return false
	}
	below := math.Sin(deg2rad(360 - delta))
	above := math.Sin(deg2rad(delta))
	var anyBelow, anyAbove bool
	for _, a := range az {
		s := math.Sin(deg2rad(a))
		anyBelow = anyBelow || s < below
		anyAbove = anyAbove || s > above
	}
	return anyBelow && anyAbove
}

func deg2rad(d float64) float64 { return d * math.Pi / 180 }

func rad2deg(r float64) float64 { return r * 180 / math.Pi }

// extrapolatedEdges returns Py-ART's n+1 edges from n centres: midpoints
// inside, and the first and last extrapolated half a step outward. A single
// centre is returned as is, as Py-ART skips interpolating then.
func extrapolatedEdges(v []float64) []float64 {
	n := len(v)
	if n < 2 {
		return slices.Clone(v)
	}
	e := make([]float64, n+1)
	for i := 1; i < n; i++ {
		e[i] = (v[i-1] + v[i]) / 2
	}
	e[0] = v[0] - (v[1]-v[0])/2
	e[n] = v[n-1] - (v[n-2]-v[n-1])/2
	return e
}

// RangeEdges ports Py-ART _interpolate_range_edges: gate-edge ranges from
// centres, never negative.
func RangeEdges(v []float64) []float64 {
	e := extrapolatedEdges(v)
	for i := range e {
		e[i] = max(e[i], 0)
	}
	return e
}

// ElevationEdges ports Py-ART _interpolate_elevation_edges: edge elevations
// clamped to [0, 180].
func ElevationEdges(v []float64) []float64 {
	e := extrapolatedEdges(v)
	for i := range e {
		e[i] = min(max(e[i], 0), 180)
	}
	return e
}

// AzimuthEdges ports Py-ART _interpolate_azimuth_edges: edge azimuths in
// [0, 360), interpolated on the unit circle so the 360/0 wrap is exact.
func AzimuthEdges(v []float64) []float64 {
	n := len(v)
	if n < 2 {
		return slices.Clone(v)
	}
	unit := func(a float64) complex128 {
		s, c := math.Sincos(deg2rad(a))
		return complex(c, s)
	}
	angle := func(z complex128) float64 { return rad2deg(math.Atan2(imag(z), real(z))) }
	// half is half the angle between two unit vectors, in degrees.
	half := func(a, b complex128) float64 {
		return rad2deg(math.Acos(min(real(a*cmplx.Conj(b)), 1)) / 2)
	}
	e := make([]float64, n+1)
	for i := 1; i < n; i++ {
		e[i] = angle(unit(v[i]) + unit(v[i-1]))
	}
	e[0] = pyMod(angle(unit(v[0]))-half(unit(v[0]), unit(v[1])), 360)
	e[n] = pyMod(angle(unit(v[n-1]))+half(unit(v[n-1]), unit(v[n-2])), 360)
	for i := range e {
		if e[i] < 0 {
			e[i] += 360
		}
	}
	return e
}

// pyMod is Python's %: the result takes the divisor's sign.
func pyMod(a, b float64) float64 {
	m := math.Mod(a, b)
	if m < 0 {
		m += b
	}
	return m
}
