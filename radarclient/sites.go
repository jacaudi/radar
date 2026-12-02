package radarclient

import "github.com/jacaudi/radar/internal/sites"

// NearestSite returns the 3-char code of the site closest to (lat, lon) and
// the great-circle distance in km. Either identifier form is accepted as
// input everywhere, so the result can be fed straight back to PNG or
// GeoJSON.
//
// It is a re-export of the module's internal site table, so a consumer
// imports exactly one package.
func NearestSite(lat, lon float64) (code string, distanceKM float64) {
	return sites.NearestSite(lat, lon)
}

// IsValidSite reports whether code names a known site under either
// identifier form, case-insensitively. It is a re-export of the internal
// site table's IsValidSite.
func IsValidSite(code string) bool { return sites.IsValidSite(code) }

// NormalizeSite returns the canonical form of a site identifier: upper-cased
// and trimmed, in whichever of the two identifier forms was given. It is a
// re-export of the internal site table's NormalizeSite, the single place the
// normalization rule (sites.py:71-79) lives on the Go side.
func NormalizeSite(code string) string { return sites.NormalizeSite(code) }
