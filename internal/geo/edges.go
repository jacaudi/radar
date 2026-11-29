package geo

import "math"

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
