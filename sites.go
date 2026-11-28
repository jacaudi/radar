package radar

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed sites.json
var sitesJSON []byte

// site is one WSR-88D radar under both of its identifiers. The JSON tags
// mirror sites.json's columns.
type site struct {
	Code string  `json:"code"` // 3-char, e.g. "TLX"
	ICAO string  `json:"icao"` // 4-char, e.g. "KTLX"
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}

// siteTable is the parsed table: ordered for the nearest-site sweep (table
// order is what breaks a distance tie, exactly as sites.py:87-96 does), and
// indexed under both identifier forms for validation.
type siteTable struct {
	ordered []site
	index   map[string]site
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
	var rows []site
	if err := json.Unmarshal(raw, &rows); err != nil {
		panic(fmt.Sprintf("radar: parse embedded sites.json: %v", err))
	}
	if len(rows) == 0 {
		panic("radar: embedded sites.json is empty")
	}
	index := make(map[string]site, 2*len(rows))
	for _, r := range rows {
		index[r.Code] = r
		index[r.ICAO] = r
	}
	return siteTable{ordered: rows, index: index}
}
