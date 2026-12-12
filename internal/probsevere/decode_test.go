package probsevere

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

const fixturesDir = "../../testdata/fixtures"

func readFixture(tb testing.TB, name string) []byte {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join(fixturesDir, name))
	if err != nil {
		tb.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func mustDecode(t *testing.T, name string) *File {
	t.Helper()
	f, err := Decode(readFixture(t, name))
	if err != nil {
		t.Fatalf("Decode(%s): %v", name, err)
	}
	return f
}

// TestDecodeV3: the ILX cut of the 2026-06-17 22:02:41 file keeps every
// object, its outline and its four probabilities, read from the models
// member, where the file gives them as strings.
func TestDecodeV3(t *testing.T) {
	f := mustDecode(t, "probsevere_v3_20260617_220241_ilx.json")
	if want := time.Date(2026, 6, 17, 22, 2, 41, 0, time.UTC); !f.ValidTime.Equal(want) || f.ValidTime.Location() != time.UTC {
		t.Errorf("valid time %v, want %v", f.ValidTime, want)
	}
	if f.Product != "ProbSevere 3.0" {
		t.Errorf("product %q", f.Product)
	}
	if len(f.Objects) != 26 {
		t.Fatalf("%d objects, want 26", len(f.Objects))
	}
	var top *scan.ProbSevereObject
	for i, o := range f.Objects {
		if o.ID == "502517" {
			top = &f.Objects[i]
		}
	}
	if top == nil {
		t.Fatal("object 502517 missing")
	}
	if top.Severe != 94 || top.Hail != 89 || top.Wind != 86 || top.Tor != 59 {
		t.Errorf("502517 probabilities %d/%d/%d/%d, want 94/89/86/59", top.Severe, top.Hail, top.Wind, top.Tor)
	}
	if len(top.Ring) != 52 || top.Ring[0] != [2]float64{-88.77, 40.14} || top.Ring[51] != top.Ring[0] {
		t.Errorf("502517 ring: %d points, first %v, last %v", len(top.Ring), top.Ring[0], top.Ring[len(top.Ring)-1])
	}
}

// TestDecodeV2: a ProbSevere v2 file (before August 2025) has no top-level
// ProbSevere property, but the same models member, so it decodes the same
// way; its product is reported as the file names it.
func TestDecodeV2(t *testing.T) {
	f := mustDecode(t, "probsevere_v2_20250516_000040.json")
	if f.Product != "ProbSevere" || len(f.Objects) != 3 {
		t.Fatalf("product %q, %d objects", f.Product, len(f.Objects))
	}
	o := f.Objects[0]
	if o.ID != "124300" || o.Severe != 83 || o.Hail != 76 || o.Wind != 83 || o.Tor != 1 || len(o.Ring) != 12 {
		t.Errorf("first object %+v", o)
	}
}

// TestDecodeLive: the live file of 2026-12-12 07:14:36, every object 0-1%.
func TestDecodeLive(t *testing.T) {
	f := mustDecode(t, "probsevere_v3_20261212_071436.json")
	if len(f.Objects) != 11 || !f.ValidTime.Equal(time.Date(2026, 12, 12, 7, 14, 36, 0, time.UTC)) {
		t.Errorf("%d objects at %v", len(f.Objects), f.ValidTime)
	}
}

// TestDecodeProbAsNumber: CIMSS's format description writes PROB as a number
// (PROB: 11); the live files write a string. Both decode.
func TestDecodeProbAsNumber(t *testing.T) {
	f, err := Decode([]byte(doc(feature(`"PROB":11`, `"PROB":"2"`, `"PROB":7.0`, `"PROB":"0"`, `"ID":"9"`))))
	if err != nil {
		t.Fatal(err)
	}
	if o := f.Objects[0]; o.Severe != 11 || o.Tor != 2 || o.Hail != 7 || o.Wind != 0 || o.ID != "9" {
		t.Errorf("object %+v", o)
	}
}

// TestDecodeWindsCounterclockwise: CIMSS writes every outline clockwise (all
// 2,993 objects of 16 files, 2020-2026); RFC 7946 §3.1.6 has exterior rings
// counterclockwise, as the isobands are, so the decoder reverses them, keeping
// the first point. A ring already counterclockwise is kept as it is.
func TestDecodeWindsCounterclockwise(t *testing.T) {
	raw := readFixture(t, "probsevere_v3_20260617_220241_ilx.json")
	f, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range f.Objects {
		if signedArea(o.Ring) <= 0 {
			t.Errorf("object %s winds clockwise", o.ID)
		}
	}
	if top := f.Objects[slices.IndexFunc(f.Objects, func(o scan.ProbSevereObject) bool { return o.ID == "502517" })]; top.Ring[0] != [2]float64{-88.77, 40.14} {
		t.Errorf("first point %v moved", top.Ring[0])
	}
	ccw, err := Decode([]byte(doc(feature(`"PROB":"1"`, `"PROB":"1"`, `"PROB":"1"`, `"PROB":"1"`, `"ID":"1"`))))
	if err != nil {
		t.Fatal(err)
	}
	if want := [][2]float64{{-90, 40}, {-89.9, 40}, {-89.9, 40.1}, {-90, 40}}; !slices.Equal(ccw.Objects[0].Ring, want) {
		t.Errorf("a counterclockwise ring became %v", ccw.Objects[0].Ring)
	}
}

// TestDecodeEmpty: a file without storm objects is a valid file of none.
func TestDecodeEmpty(t *testing.T) {
	f, err := Decode([]byte(doc()))
	if err != nil || len(f.Objects) != 0 {
		t.Fatalf("Decode = %+v, %v", f, err)
	}
}

// TestDecodeMalformed: anything that is not a ProbSevere file, or holds a
// value the renderers could misdraw or misquote, is decode_failed.
func TestDecodeMalformed(t *testing.T) {
	good := []string{`"PROB":"10"`, `"PROB":"0"`, `"PROB":"0"`, `"PROB":"0"`, `"ID":"1"`}
	with := func(i int, v string) string {
		parts := slices.Clone(good)
		parts[i] = v
		return doc(feature(parts...))
	}
	for name, in := range map[string]string{
		"not json":         `{"type":`,
		"array":            `[]`,
		"no valid time":    strings.Replace(doc(), `"validTime":"20261212_071436 UTC",`, ``, 1),
		"bad valid time":   strings.Replace(doc(), `20261212_071436 UTC`, `2026-12-12T07:14:36Z`, 1),
		"no product":       strings.Replace(doc(), `"product":"ProbSevere 3.0",`, ``, 1),
		"product control":  strings.Replace(doc(), `ProbSevere 3.0`, `ProbSevere\n3.0`, 1),
		"prob above 100":   with(0, `"PROB":"101"`),
		"prob negative":    with(1, `"PROB":-1`),
		"prob fraction":    with(2, `"PROB":"7.5"`),
		"prob text":        with(3, `"PROB":"high"`),
		"prob null":        with(0, `"PROB":null`),
		"id quote":         with(4, `"ID":"1\""`),
		"id empty":         with(4, `"ID":""`),
		"id null":          with(4, `"ID":null`),
		"id boolean":       with(4, `"ID":true`),
		"id exponent":      with(4, `"ID":1e5`),
		"no features":      strings.Replace(doc(), `,"features":[]`, ``, 1),
		"null features":    strings.Replace(doc(), `"features":[]`, `"features":null`, 1),
		"short position":   strings.Replace(doc(feature(good...)), `[-89.9,40.1]`, `[-89.9]`, 1),
		"long position":    strings.Replace(doc(feature(good...)), `[-89.9,40.1]`, `[-89.9,40.1,3]`, 1),
		"no id":            with(4, `"MLAT":"40"`),
		"no models":        strings.Replace(doc(feature(good...)), `"models":{`, `"modelz":{`, 1),
		"not a polygon":    strings.Replace(doc(feature(good...)), `"Polygon"`, `"LineString"`, 1),
		"short ring":       strings.Replace(doc(feature(good...)), `[[[-90,40],[-89.9,40],[-89.9,40.1],[-90,40]]]`, `[[[-90,40],[-89.9,40],[-90,40]]]`, 1),
		"open ring":        strings.Replace(doc(feature(good...)), `[-89.9,40.1],[-90,40]]]`, `[-89.9,40.1],[-90,40.2]]]`, 1),
		"lat out of range": strings.Replace(doc(feature(good...)), `[-89.9,40.1]`, `[-89.9,91]`, 1),
		"lon out of range": strings.Replace(doc(feature(good...)), `[-89.9,40.1]`, `[-189.9,40.1]`, 1),
		"no rings":         strings.Replace(doc(feature(good...)), `[[[-90,40],[-89.9,40],[-89.9,40.1],[-90,40]]]`, `[]`, 1),
	} {
		_, err := Decode([]byte(in))
		if se, ok := errors.AsType[*scan.Error](err); !ok || se.Code != scan.DecodeFailed {
			t.Errorf("%s: err = %v, want decode_failed", name, err)
		}
	}
}

// TestDecodeTooLarge: a body far past the 2 MB CIMSS gives as the largest
// file is refused before it is parsed.
func TestDecodeTooLarge(t *testing.T) {
	big := make([]byte, maxFileBytes+1)
	if _, err := Decode(big); err == nil {
		t.Fatal("decoded an oversized file")
	}
}

// doc is a ProbSevere file of features.
func doc(features ...string) string {
	return `{"source":"NOAA/NCEP Central Operations","product":"ProbSevere 3.0","validTime":"20261212_071436 UTC","type":"FeatureCollection","features":[` +
		strings.Join(features, ",") + `]}`
}

// feature is one storm object; parts are its probsevere, probtor, probhail
// and probwind PROB members, then its ID member.
func feature(parts ...string) string {
	return `{"type":"Feature","geometry":{"type":"Polygon","coordinates":[[[-90,40],[-89.9,40],[-89.9,40.1],[-90,40]]]},` +
		`"models":{"probsevere":{` + parts[0] + `},"probtor":{` + parts[1] + `},"probhail":{` + parts[2] + `},"probwind":{` + parts[3] + `}},` +
		`"properties":{` + parts[4] + `}}`
}

var wantID = regexp.MustCompile(`^[0-9A-Za-z_-]{1,32}$`)

func FuzzDecodeProbSevere(f *testing.F) {
	f.Add(readFixture(f, "probsevere_v2_20250516_000040.json"))
	f.Add(readFixture(f, "probsevere_v3_20261212_071436.json"))
	f.Add(readFixture(f, "probsevere_v3_20260617_220241_ilx.json")[:5000])
	f.Add([]byte(doc(feature(`"PROB":11`, `"PROB":"2"`, `"PROB":7.0`, `"PROB":"0"`, `"ID":"9"`))))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := Decode(b)
		if err != nil {
			if se, ok := errors.AsType[*scan.Error](err); !ok || se.Code != scan.DecodeFailed {
				t.Fatalf("error %v is not decode_failed", err)
			}
			return
		}
		if got == nil {
			t.Fatal("nil file without an error")
		}
		for _, o := range got.Objects {
			if !wantID.MatchString(o.ID) {
				t.Fatalf("decoded ID %q", o.ID)
			}
			for _, p := range []int{o.Severe, o.Hail, o.Wind, o.Tor} {
				if p < 0 || p > 100 {
					t.Fatalf("decoded probability %d", p)
				}
			}
			if len(o.Ring) < 4 || o.Ring[0] != o.Ring[len(o.Ring)-1] || signedArea(o.Ring) < 0 {
				t.Fatalf("decoded ring %v", o.Ring)
			}
		}
	})
}
