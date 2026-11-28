package radarclient

import "github.com/jacaudi/radar"

// NearestSite returns the 3-char code of the site closest to (lat, lon) and
// the great-circle distance in km. Either identifier form is accepted as
// input everywhere, so the result can be fed straight back to PNG or
// GeoJSON.
//
// It is a re-export of radar.NearestSite: the site table lives in the root
// package because //go:embed cannot reach a parent directory, and a consumer
// should still import exactly one package.
func NearestSite(lat, lon float64) (code string, distanceKM float64) {
	return radar.NearestSite(lat, lon)
}

// IsValidSite reports whether code names a known site under either
// identifier form, case-insensitively. It is a re-export of
// radar.IsValidSite.
func IsValidSite(code string) bool { return radar.IsValidSite(code) }

// NormalizeSite returns the canonical form of a site identifier: upper-cased
// and trimmed, in whichever of the two identifier forms was given. It is a
// re-export of radar.NormalizeSite, and it is the single place the
// normalization rule (sites.py:71-79) lives on the Go side.
func NormalizeSite(code string) string { return radar.NormalizeSite(code) }
