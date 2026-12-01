package geo

import "math"

// beamR is Py-ART's effective earth radius, 4/3 of 6371 km (Doviak and Zrnic).
const beamR = 6371.0 * 1000.0 * 4.0 / 3.0

// AntennaToXY ports Py-ART antenna_to_cartesian's horizontal part: the
// east/north offsets in metres of a gate at slant range rangeM, azimuth azDeg
// and elevation elDeg under the 4/3-earth beam model.
func AntennaToXY(rangeM, azDeg, elDeg float64) (x, y float64) {
	te := deg2rad(elDeg)
	z := math.Sqrt(rangeM*rangeM+beamR*beamR+2*rangeM*beamR*math.Sin(te)) - beamR
	s := beamR * math.Asin(rangeM*math.Cos(te)/(beamR+z))
	sa, ca := math.Sincos(deg2rad(azDeg))
	return s * sa, s * ca
}

// SlantRange inverts AntennaToXY's ground distance: the slant range in metres
// whose ground arc is groundM at elevation elDeg (law of sines in the
// 4/3-earth triangle).
func SlantRange(groundM, elDeg float64) float64 {
	phi := groundM / beamR
	return beamR * math.Sin(phi) / math.Cos(deg2rad(elDeg)+phi)
}
