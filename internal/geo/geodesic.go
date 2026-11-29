package geo

import "math"

// WGS84 ellipsoid.
const (
	wgsA = 6378137.0
	wgsF = 1 / 298.257223563
	wgsB = wgsA * (1 - wgsF)
	// wgsE2 is the first eccentricity squared, f(2-f).
	wgsE2 = wgsF * (2 - wgsF)
	// vincentyTol is the convergence tolerance of both Vincenty iterations.
	vincentyTol  = 1e-12
	vincentyIter = 200
)

// vincentyAB returns Vincenty's series coefficients A and B for u2.
func vincentyAB(u2 float64) (a, b float64) {
	a = 1 + u2/16384*(4096+u2*(-768+u2*(320-175*u2)))
	b = u2 / 1024 * (256 + u2*(-128+u2*(74-47*u2)))
	return a, b
}

// deltaSigma is Vincenty's sigma correction term.
func deltaSigma(b, sinS, cosS, cos2Sm float64) float64 {
	return b * sinS * (cos2Sm + b/4*(cosS*(-1+2*cos2Sm*cos2Sm)-
		b/6*cos2Sm*(-3+4*sinS*sinS)*(-3+4*cos2Sm*cos2Sm)))
}

// Direct solves the WGS84 geodesic direct problem (Vincenty 1975): from
// lat1, lon1 (degrees) along azRad (radians clockwise from north) for s
// metres, it returns the end point in degrees. The longitude is not wrapped.
func Direct(lat1, lon1, azRad, s float64) (lat2, lon2 float64) {
	sa, ca := math.Sincos(azRad)
	tanU1 := (1 - wgsF) * math.Tan(deg2rad(lat1))
	cosU1 := 1 / math.Sqrt(1+tanU1*tanU1)
	sinU1 := tanU1 * cosU1
	sigma1 := math.Atan2(tanU1, ca)
	sinAlpha := cosU1 * sa
	cos2Alpha := 1 - sinAlpha*sinAlpha
	u2 := cos2Alpha * (wgsA*wgsA - wgsB*wgsB) / (wgsB * wgsB)
	capA, capB := vincentyAB(u2)
	sigma := s / (wgsB * capA)
	for range vincentyIter {
		sinS, cosS := math.Sincos(sigma)
		cos2Sm := math.Cos(2*sigma1 + sigma)
		next := s/(wgsB*capA) + deltaSigma(capB, sinS, cosS, cos2Sm)
		done := math.Abs(next-sigma) < vincentyTol
		sigma = next
		if done {
			break
		}
	}
	sinS, cosS := math.Sincos(sigma)
	cos2Sm := math.Cos(2*sigma1 + sigma)
	tmp := sinU1*sinS - cosU1*cosS*ca
	lat := math.Atan2(sinU1*cosS+cosU1*sinS*ca, (1-wgsF)*math.Hypot(sinAlpha, tmp))
	lambda := math.Atan2(sinS*sa, cosU1*cosS-sinU1*sinS*ca)
	c := wgsF / 16 * cos2Alpha * (4 + wgsF*(4-3*cos2Alpha))
	l := lambda - (1-c)*wgsF*sinAlpha*(sigma+c*sinS*(cos2Sm+c*cosS*(-1+2*cos2Sm*cos2Sm)))
	return rad2deg(lat), lon1 + rad2deg(l)
}

// Inverse solves the WGS84 geodesic inverse problem (Vincenty 1975): the
// forward azimuth in radians clockwise from north, and the distance in
// metres, from point 1 to point 2 (degrees). Coincident points give 0, 0.
// Vincenty does not converge for nearly antipodal points; the last iterate is
// used then, which is outside this package's purpose (ranges under 1000 km).
func Inverse(lat1, lon1, lat2, lon2 float64) (azRad, s float64) {
	l := deg2rad(lon2 - lon1)
	sinU1, cosU1 := math.Sincos(math.Atan((1 - wgsF) * math.Tan(deg2rad(lat1))))
	sinU2, cosU2 := math.Sincos(math.Atan((1 - wgsF) * math.Tan(deg2rad(lat2))))
	lambda := l
	var sinS, cosS, sigma, cos2Alpha, cos2Sm, sinL, cosL float64
	for range vincentyIter {
		sinL, cosL = math.Sincos(lambda)
		sinS = math.Hypot(cosU2*sinL, cosU1*sinU2-sinU1*cosU2*cosL)
		if sinS == 0 {
			return 0, 0
		}
		cosS = sinU1*sinU2 + cosU1*cosU2*cosL
		sigma = math.Atan2(sinS, cosS)
		sinAlpha := cosU1 * cosU2 * sinL / sinS
		cos2Alpha = 1 - sinAlpha*sinAlpha
		cos2Sm = 0
		if cos2Alpha != 0 {
			cos2Sm = cosS - 2*sinU1*sinU2/cos2Alpha
		}
		c := wgsF / 16 * cos2Alpha * (4 + wgsF*(4-3*cos2Alpha))
		prev := lambda
		lambda = l + (1-c)*wgsF*sinAlpha*(sigma+c*sinS*(cos2Sm+c*cosS*(-1+2*cos2Sm*cos2Sm)))
		if math.Abs(lambda-prev) < vincentyTol {
			break
		}
	}
	u2 := cos2Alpha * (wgsA*wgsA - wgsB*wgsB) / (wgsB * wgsB)
	capA, capB := vincentyAB(u2)
	s = wgsB * capA * (sigma - deltaSigma(capB, sinS, cosS, cos2Sm))
	azRad = math.Atan2(cosU2*sinL, cosU1*sinU2-sinU1*cosU2*cosL)
	return azRad, s
}
