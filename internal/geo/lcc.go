package geo

import "math"

// Standard parallels of the service's Lambert Conformal Conic, in degrees.
const (
	lccParallel1 = 33.0
	lccParallel2 = 45.0
	lccInvIter   = 30
	lccInvTol    = 1e-13
)

// wgsE is the first eccentricity of WGS84, sqrt(f(2-f)) with f = 1/298.257223563
// (a constant because math.Sqrt is not constant; TestWGSEccentricityConstant
// pins it to math.Sqrt(wgsE2)).
const wgsE = 0.0818191908426215

// LCC is the ellipsoidal two-standard-parallel Lambert Conformal Conic on
// WGS84 (Snyder, USGS PP 1395, eqs. 14-15, 15-1, 15-2, 15-7 to 15-11, 7-9),
// the plane PROJ/cartopy place the PNG renderer's gates in.
type LCC struct{ lon0, n, aF, rho0 float64 }

func tsfn(phi float64) float64 {
	s := math.Sin(phi)
	return math.Tan(math.Pi/4-phi/2) / math.Pow((1-wgsE*s)/(1+wgsE*s), wgsE/2)
}

func msfn(phi float64) float64 {
	s := math.Sin(phi)
	return math.Cos(phi) / math.Sqrt(1-wgsE2*s*s)
}

// NewLCC returns the projection centred on lat0, lon0 (degrees) with standard
// parallels 33 and 45; the origin maps to (0, 0).
func NewLCC(lat0, lon0 float64) LCC {
	p1, p2 := deg2rad(lccParallel1), deg2rad(lccParallel2)
	n := (math.Log(msfn(p1)) - math.Log(msfn(p2))) / (math.Log(tsfn(p1)) - math.Log(tsfn(p2)))
	aF := wgsA * msfn(p1) / (n * math.Pow(tsfn(p1), n))
	return LCC{lon0: deg2rad(lon0), n: n, aF: aF, rho0: aF * math.Pow(tsfn(deg2rad(lat0)), n)}
}

// Forward projects lon, lat (degrees) to metres east and north of the origin.
func (l LCC) Forward(lon, lat float64) (x, y float64) {
	rho := l.aF * math.Pow(tsfn(deg2rad(lat)), l.n)
	theta := l.n * math.Remainder(deg2rad(lon)-l.lon0, 2*math.Pi)
	return rho * math.Sin(theta), l.rho0 - rho*math.Cos(theta)
}

// Inverse unprojects x, y (metres) to lon, lat (degrees). ok is false when the
// point is undefined (non-finite input or result) or its latitude exceeds 90.
func (l LCC) Inverse(x, y float64) (lon, lat float64, ok bool) {
	if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
		return 0, 0, false
	}
	sign := math.Copysign(1, l.n)
	rho := sign * math.Hypot(x, l.rho0-y)
	t := math.Pow(rho/l.aF, 1/l.n)
	theta := math.Atan2(sign*x, sign*(l.rho0-y))
	phi := math.Pi/2 - 2*math.Atan(t)
	for range lccInvIter {
		s := math.Sin(phi)
		next := math.Pi/2 - 2*math.Atan(t*math.Pow((1-wgsE*s)/(1+wgsE*s), wgsE/2))
		done := math.Abs(next-phi) < lccInvTol
		phi = next
		if done {
			break
		}
	}
	lon, lat = rad2deg(theta/l.n+l.lon0), rad2deg(phi)
	if math.IsNaN(lon) || math.IsInf(lon, 0) || math.IsNaN(lat) || math.Abs(lat) > 90 {
		return 0, 0, false
	}
	return lon, lat, true
}
