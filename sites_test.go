package radar

import (
	"fmt"
	"strings"
	"testing"
)

// The table is compile-time embedded content, so a load failure is
// unreachable for any consumer of a build that passed this test. That is
// what makes the panic in mustParseSites acceptable (design §8).
func TestLoadSites_Has163Entries(t *testing.T) {
	tbl := loadSites()
	if got := len(tbl.ordered); got != 163 {
		t.Fatalf("len(ordered) = %d, want 163", got)
	}
}

func TestLoadSites_IndexesBothIdentifierForms(t *testing.T) {
	tbl := loadSites()
	// Two entries per site: the 3-char code and the 4-char ICAO. They never
	// collide, so the index is exactly twice the table.
	if got, want := len(tbl.index), 2*len(tbl.ordered); got != want {
		t.Fatalf("len(index) = %d, want %d", got, want)
	}
	for _, key := range []string{"TLX", "KTLX", "ABC", "PABC"} {
		if _, ok := tbl.index[key]; !ok {
			t.Errorf("index is missing %q", key)
		}
	}
}

// IsValidSite and NearestSite have no error channel, so a table mustParseSites
// cannot use has to stop there. An empty one that got through would surface
// as an index-out-of-range in nearestIn, far from its cause. The message is
// asserted because it is what tells the two refusals apart: without its own
// branch, malformed JSON decodes to no rows and is reported as "empty".
func TestMustParseSites_PanicsOnATableItCannotUse(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"malformed_JSON", `[{"code":"TLX"`, "parse embedded sites.json"},
		{"an_empty_array", `[]`, "sites.json is empty"},
		{"null", `null`, "sites.json is empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				got := recover()
				if got == nil {
					t.Fatal("mustParseSites returned; want a panic")
				}
				if msg := fmt.Sprint(got); !strings.Contains(msg, tc.want) {
					t.Errorf("panic = %q, want it to contain %q", msg, tc.want)
				}
			}()
			mustParseSites([]byte(tc.raw))
		})
	}
}

func TestNearestSite_KnownCoordinates(t *testing.T) {
	// KTLX sits at 35.3333 / -97.2778. A point a few km away must resolve
	// to it, and the returned identifier is the 3-CHAR CODE, matching
	// Metadata.Site — not the ICAO.
	code, distance := NearestSite(35.34, -97.28)
	if code != "TLX" {
		t.Errorf("code = %q, want %q", code, "TLX")
	}
	if distance <= 0 || distance > 5 {
		t.Errorf("distance = %v km, want a small positive number", distance)
	}
}

func TestNearestIn_TieBreaksOnTableOrder(t *testing.T) {
	// sites.json has 163 DISTINCT longitudes, so an exact distance tie
	// cannot be constructed from the committed table. The rule still has to
	// hold — sites.py:87-96 uses a strict <, and the two implementations
	// must agree on a tie and not merely on the common case — so the sweep
	// is tested against a synthetic table instead.
	synthetic := []Site{
		{Code: "AAA", ICAO: "KAAA", Lat: 40, Lon: -100},
		{Code: "BBB", ICAO: "KBBB", Lat: 40, Lon: -100}, // exactly equal
		{Code: "CCC", ICAO: "KCCC", Lat: 0, Lon: 0},
	}
	code, distance := nearestIn(synthetic, 40, -100)
	if code != "AAA" {
		t.Errorf("code = %q, want AAA — a strict < keeps the EARLIER entry", code)
	}
	if distance != 0 {
		t.Errorf("distance = %v, want 0", distance)
	}
	// A later entry that is strictly closer must still win.
	if code, _ := nearestIn(synthetic, 0.001, 0.001); code != "CCC" {
		t.Errorf("code = %q, want CCC", code)
	}
}

func TestSitesJSON_HasNoDuplicateLongitudes(t *testing.T) {
	// The premise of the test above. If a future table edit breaks this,
	// the synthetic test stays correct but its first comment goes stale.
	seen := map[float64]string{}
	for _, s := range loadSites().ordered {
		if prev, ok := seen[s.Lon]; ok {
			t.Errorf("%s and %s share longitude %v", prev, s.Code, s.Lon)
		}
		seen[s.Lon] = s.Code
	}
}

func TestIsValidSite_BothFormsCasingAndWhitespace(t *testing.T) {
	valid := []string{"TLX", "tlx", "KTLX", "ktlx", "  TLX  ", "\tKTLX\n"}
	for _, v := range valid {
		if !IsValidSite(v) {
			t.Errorf("IsValidSite(%q) = false, want true", v)
		}
	}
	invalid := []string{"", "   ", "ZZZ", "KZZZ", "TL", "TLXX", "T LX"}
	for _, v := range invalid {
		if IsValidSite(v) {
			t.Errorf("IsValidSite(%q) = true, want false", v)
		}
	}
}

func TestIsValidSite_NonKICAOsRoundTrip(t *testing.T) {
	// The 16 sites whose ICAO does not start with K. The 3-char form is
	// lossy for exactly these, so both forms must resolve. Enumerated
	// because the design's first draft counted 13 and the parent design
	// says 13 in one place and 14 in another; sites.json has 16.
	icaos := []string{
		"PABC", "PACG", "PAEC", "PAHG", "PAIH", "PAKC", "PAPD", "PGUA",
		"PHKI", "PHKM", "PHMO", "PHWA", "RKJK", "RKSG", "RODN", "TJUA",
	}
	tbl := loadSites()
	counted := 0
	for _, s := range tbl.ordered {
		if !strings.HasPrefix(s.ICAO, "K") {
			counted++
		}
	}
	if counted != len(icaos) {
		t.Fatalf("table has %d non-K ICAOs, this test enumerates %d", counted, len(icaos))
	}
	for _, icao := range icaos {
		if !IsValidSite(icao) {
			t.Errorf("IsValidSite(%q) = false, want true", icao)
		}
		s, ok := tbl.index[icao]
		if !ok {
			t.Errorf("index is missing %q", icao)
			continue
		}
		if !IsValidSite(s.Code) {
			t.Errorf("IsValidSite(%q) = false for the 3-char form of %q", s.Code, icao)
		}
	}
}

func TestLookupForms(t *testing.T) {
	for _, in := range []string{"tlx", "TLX", "KTLX", " ktlx "} {
		s, ok := Lookup(in)
		if !ok || s.Code != "TLX" || s.ICAO != "KTLX" || s.Lat != 35.333361 {
			t.Errorf("Lookup(%q) = %+v, %v", in, s, ok)
		}
	}
	for _, in := range []string{"ZZZ", "", "XX", "ZZZZ", "NOPE", "../etc/passwd", "TLX/../x"} {
		if _, ok := Lookup(in); ok {
			t.Errorf("Lookup(%q) ok, want not", in)
		}
		if IsValidSite(in) {
			t.Errorf("IsValidSite(%q) = true", in)
		}
	}
}

func TestLookupResolvesNonKSites(t *testing.T) {
	cases := [][3]string{
		{"ATX", "ATX", "KATX"}, {"JUA", "JUA", "TJUA"}, {"TJUA", "JUA", "TJUA"},
		{"GUA", "GUA", "PGUA"}, {"PHWA", "HWA", "PHWA"}, {"KJK", "KJK", "RKJK"},
		{"rkjk", "KJK", "RKJK"}, {"ODN", "ODN", "RODN"}, {"RODN", "ODN", "RODN"},
	}
	for _, c := range cases {
		s, ok := Lookup(c[0])
		if !ok || s.Code != c[1] || s.ICAO != c[2] {
			t.Errorf("Lookup(%q) = %+v, %v; want %s/%s", c[0], s, ok, c[1], c[2])
		}
	}
}

func TestEverySiteHasThreeAndFourCharIdentifiers(t *testing.T) {
	for _, s := range loadSites().ordered {
		if len(s.Code) != 3 || len(s.ICAO) != 4 {
			t.Errorf("%+v", s)
		}
	}
}

// Oklahoma City has three radars within 27 km and KTLX is not the closest.
func TestNearestSite_ClosestNotFamous(t *testing.T) {
	code, d := NearestSite(35.47, -97.52)
	if code != "CRI" || d < 26 || d > 27 {
		t.Errorf("got %s %v km, want CRI between 26 and 27", code, d)
	}
	if code, d := NearestSite(48.0, -122.3); code != "ATX" || d >= 50 {
		t.Errorf("got %s %v km, want ATX under 50", code, d)
	}
	s, _ := Lookup("TLX")
	if code, d := NearestSite(s.Lat, s.Lon); code != "TLX" || d > 1e-6 {
		t.Errorf("got %s %v km at the site itself", code, d)
	}
}
