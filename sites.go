package radar

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
)

//go:embed sites.json
var sitesJSON []byte

// Site is one WSR-88D radar under both of its identifiers. The JSON tags
// mirror sites.json's columns.
type Site struct {
	Code string  `json:"code"` // 3-char, e.g. "TLX"
	ICAO string  `json:"icao"` // 4-char, e.g. "KTLX"
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}

// siteTable is the parsed table: ordered for the nearest-site sweep (table
// order is what breaks a distance tie, exactly as sites.py:87-96 does), and
// indexed under both identifier forms for validation.
type siteTable struct {
	ordered []Site
	index   map[string]Site
}

// loadSites parses the embedded table once, on first use. sync.OnceValue
// re-panics on every subsequent call if the parse panicked, which is the
// correct behaviour here.
//
//nolint:gochecknoglobals // memoizes an immutable lookup table; a pure var expression (go-standards §5.4)
var loadSites = sync.OnceValue(func() siteTable { return mustParseSites(sitesJSON) })

// mustParseSites parses the embedded table and indexes it under both
// identifier forms.
//
// It panics on a malformed or empty table, deliberately. IsValidSite and
// NearestSite have no error channel, so a load failure can only be a panic or
// silence, and silence is what the Python counterpart explicitly refuses
// (sites.py:57-58 raises ValueError("sites.json is empty")). The input is
// compile-time embedded content, which is the case go-standards §4.5 reserves
// Must functions for; the panic is unreachable for any consumer of a build
// whose tests ran.
func mustParseSites(raw []byte) siteTable {
	var rows []Site
	if err := json.Unmarshal(raw, &rows); err != nil {
		panic(fmt.Sprintf("radar: parse embedded sites.json: %v", err))
	}
	if len(rows) == 0 {
		panic("radar: embedded sites.json is empty")
	}
	index := make(map[string]Site, 2*len(rows))
	for _, r := range rows {
		index[r.Code] = r
		index[r.ICAO] = r
	}
	return siteTable{ordered: rows, index: index}
}

// earthRadiusKM matches sites.py:19. Only relative ordering matters for
// NearestSite, so the exact value does not change which site wins.
const earthRadiusKM = 6371.0

// haversineKM mirrors sites.py:99-104. It is not bit-identical: CPython's
// math.radians multiplies by a once-rounded pi/180, while this computes
// (x * pi) / 180. Measured on a 1-degree global grid against all 163 sites:
// the distance to the nearest site differs by at most about 1e-11 km, any
// point-to-site distance by at most a few times 1e-9 km (the worst are
// near-antipodal pairs), and no nearest-site result differs.
func haversineKM(lat1, lon1, lat2, lon2 float64) float64 {
	phi1, phi2 := lat1*math.Pi/180, lat2*math.Pi/180
	dPhi := (lat2 - lat1) * math.Pi / 180
	dLambda := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dPhi/2)*math.Sin(dPhi/2) +
		math.Cos(phi1)*math.Cos(phi2)*math.Sin(dLambda/2)*math.Sin(dLambda/2)
	return 2 * earthRadiusKM * math.Asin(math.Sqrt(a))
}

// NormalizeSite is the canonical form of a site identifier: either the
// 3-char code or the 4-char ICAO, upper-cased, surrounding whitespace
// trimmed. It mirrors sites.py:71-79.
//
// It agrees with Python for every identifier in the table and for the
// whitespace both sides trim: tab, newline, vertical tab, form feed, carriage
// return and space. It is stricter than Python on two kinds of input, so a
// string Python resolves can fail IsValidSite here: the separators
// U+001C-U+001F, which Python's strip() removes and strings.TrimSpace does
// not, and letters whose upper case expands, such as the ligature "ﬀ", which
// Python's upper() turns into "FF" and strings.ToUpper leaves alone.
//
// It is EXPORTED so the rule lives in exactly one Go place. The client has
// to normalize too — the canonical form is what goes into the URL path —
// and a second inline strings.ToUpper(strings.TrimSpace(...)) there would be
// the same external contract written twice.
func NormalizeSite(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

// NearestSite returns the 3-char code of the site closest to (lat, lon) and
// the great-circle distance in km.
//
// The return is the 3-CHAR CODE, not the 4-char ICAO: it matches
// Metadata.Site, and either form is accepted as input everywhere
// (sites.py:71-79), so a caller may feed the result straight back to PNG or
// GeoJSON. Ties break on table order via a strict <, exactly as
// sites.py:87-96 does, so the Go and Python implementations agree on a tie
// and not merely on the common case.
func NearestSite(lat, lon float64) (code string, distanceKM float64) {
	return nearestIn(loadSites().ordered, lat, lon)
}

// nearestIn is the sweep itself, split out from NearestSite so the tie rule
// can be tested against a synthetic table: no two entries in sites.json share
// a longitude, so an exact tie is unconstructable from the committed data.
func nearestIn(sites []Site, lat, lon float64) (code string, distanceKM float64) {
	best := sites[0]
	bestDistance := haversineKM(lat, lon, best.Lat, best.Lon)
	for _, s := range sites[1:] {
		d := haversineKM(lat, lon, s.Lat, s.Lon)
		if d < bestDistance {
			best, bestDistance = s, d
		}
	}
	return best.Code, bestDistance
}

// IsValidSite reports whether code names a known site under either
// identifier form. It mirrors sites.py:71-79: case-insensitive, surrounding
// whitespace trimmed, empty and whitespace-only invalid.
//
// This is the allowlist guard. It must run before any value reaches a URL
// path, mirroring the service's own ordering (service.py:116 resolves the
// site before any S3 call).
func IsValidSite(code string) bool {
	normalized := NormalizeSite(code)
	if normalized == "" {
		return false
	}
	_, ok := loadSites().index[normalized]
	return ok
}

// Lookup resolves a site identifier, in either form and any case with
// surrounding whitespace trimmed, to its table row.
func Lookup(code string) (Site, bool) {
	normalized := NormalizeSite(code)
	if normalized == "" {
		return Site{}, false
	}
	s, ok := loadSites().index[normalized]
	return s, ok
}
