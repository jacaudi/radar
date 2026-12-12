// Package probsevere reads NOAA/CIMSS ProbSevere, the MRMS nowcast of the
// probability that a storm produces severe hail, severe wind or a tornado in
// the next hour, and serves it as the prob_severe overlay (issue #50).
//
// The files are the MRMS feed's GeoJSON, one national file every two minutes,
// read from the NOAA Open Data Dissemination bucket noaa-mrms-pds under
// ProbSevere/YYYYMMDD/MRMS_PROBSEVERE_YYYYMMDD_HHMMSS.json
// (https://registry.opendata.aws/noaa-mrms-pds/). The format is CIMSS's
// "NOAA ProbSevere v3 file format description"
// (https://cimss.ssec.wisc.edu/probsevere/wp-content/uploads/sites/29/2025/11/ProbSevere_v3_FileDescription.docx.pdf).
package probsevere

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

const (
	// maxFileBytes bounds what Decode parses. CIMSS gives 20 kB to 2 MB as
	// the files' size; the largest seen (2026-06-25 22:00) was 1.2 MB.
	maxFileBytes = 32 << 20
	// validTimeLayout is the validTime member's form: "20261212_071436 UTC".
	validTimeLayout = "20060102_150405 MST"
	maxProductLen   = 64
)

// File is one decoded ProbSevere file.
type File struct {
	ValidTime time.Time // UTC
	Product   string    // "ProbSevere 3.0"; v2 files say "ProbSevere"
	Objects   []scan.ProbSevereObject
}

// validID is what an object ID may be: CIMSS writes digits. Anything else is
// refused, so an ID can never write an invalid GeoJSON string or a junk label.
var validID = regexp.MustCompile(`^[0-9A-Za-z_-]{1,32}$`)

type wireFile struct {
	Product   *string       `json:"product"`
	ValidTime *string       `json:"validTime"`
	Features  []wireFeature `json:"features"`
}

type wireFeature struct {
	Geometry *struct {
		Type        string        `json:"type"`
		Coordinates [][][]float64 `json:"coordinates"`
	} `json:"geometry"`
	Models *struct {
		Severe *wireModel `json:"probsevere"`
		Hail   *wireModel `json:"probhail"`
		Wind   *wireModel `json:"probwind"`
		Tor    *wireModel `json:"probtor"`
	} `json:"models"`
	Properties *struct {
		ID json.RawMessage `json:"ID"`
	} `json:"properties"`
}

type wireModel struct {
	Prob json.RawMessage `json:"PROB"`
}

func malformed(format string, args ...any) error {
	return &scan.Error{Code: scan.DecodeFailed, Detail: "malformed ProbSevere file: " + fmt.Sprintf(format, args...)}
}

// Decode parses one ProbSevere file. Each object's probabilities are read
// from its models member (models.probsevere.PROB and its three siblings),
// which v2 and v3 files both carry, as a string ("11", the live files) or a
// number (11, the format description). Every value is checked: a
// probability is a whole number from 0 to 100, an outline a closed ring of
// at least four [lon, lat] points in range (wound counterclockwise on the way
// out), an ID letters, digits, _ or -, and the features member is present.
// Anything else is decode_failed.
func Decode(data []byte) (*File, error) {
	if len(data) > maxFileBytes {
		return nil, malformed("%d bytes, more than %d", len(data), maxFileBytes)
	}
	var w wireFile
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, &scan.Error{Code: scan.DecodeFailed, Detail: "malformed ProbSevere file", Err: err}
	}
	if w.ValidTime == nil {
		return nil, malformed("no validTime")
	}
	vt, err := time.Parse(validTimeLayout, *w.ValidTime)
	if err != nil || vt.Location().String() != "UTC" {
		return nil, malformed("validTime %q", *w.ValidTime)
	}
	if w.Product == nil || !printable(*w.Product) {
		return nil, malformed("no product name")
	}
	if w.Features == nil {
		return nil, malformed("no features")
	}
	f := &File{ValidTime: vt.UTC(), Product: *w.Product, Objects: make([]scan.ProbSevereObject, 0, len(w.Features))}
	for i, ft := range w.Features {
		o, err := object(ft)
		if err != nil {
			return nil, malformed("feature %d: %v", i, err)
		}
		f.Objects = append(f.Objects, o)
	}
	return f, nil
}

func object(ft wireFeature) (scan.ProbSevereObject, error) {
	var o scan.ProbSevereObject
	ring, err := outline(ft)
	if err != nil {
		return o, err
	}
	m := ft.Models
	if m == nil || m.Severe == nil || m.Hail == nil || m.Wind == nil || m.Tor == nil {
		return o, fmt.Errorf("models missing")
	}
	for _, p := range []struct {
		dst *int
		raw json.RawMessage
	}{{&o.Severe, m.Severe.Prob}, {&o.Hail, m.Hail.Prob}, {&o.Wind, m.Wind.Prob}, {&o.Tor, m.Tor.Prob}} {
		if *p.dst, err = percent(p.raw); err != nil {
			return o, err
		}
	}
	if ft.Properties == nil {
		return o, fmt.Errorf("no properties")
	}
	if o.ID, err = id(ft.Properties.ID); err != nil {
		return o, err
	}
	o.Ring = ring
	return o, nil
}

// outline is a feature's outer ring: a closed ring of at least four
// [lon, lat] points in range, wound counterclockwise as RFC 7946 §3.1.6 has
// exterior rings. CIMSS writes them clockwise, so most are reversed, which
// keeps the first point.
func outline(ft wireFeature) ([][2]float64, error) {
	g := ft.Geometry
	if g == nil || g.Type != "Polygon" || len(g.Coordinates) == 0 {
		return nil, fmt.Errorf("not a polygon")
	}
	raw := g.Coordinates[0]
	if len(raw) < 4 {
		return nil, fmt.Errorf("outline is not a closed ring of 4 or more points")
	}
	ring := make([][2]float64, len(raw))
	for i, p := range raw {
		if len(p) != 2 || math.Abs(p[0]) > 180 || math.Abs(p[1]) > 90 {
			return nil, fmt.Errorf("position %v is not a [lon, lat] in range", p)
		}
		ring[i] = [2]float64{p[0], p[1]}
	}
	if ring[0] != ring[len(ring)-1] {
		return nil, fmt.Errorf("outline is not a closed ring of 4 or more points")
	}
	if signedArea(ring) < 0 {
		slices.Reverse(ring)
	}
	return ring, nil
}

// signedArea is the shoelace sum of a closed ring in lon/lat: positive when
// it winds counterclockwise.
func signedArea(ring [][2]float64) float64 {
	var a float64
	for i := 1; i < len(ring); i++ {
		a += ring[i-1][0]*ring[i][1] - ring[i][0]*ring[i-1][1]
	}
	return a
}

// percent reads a PROB value: a whole number from 0 to 100, written as a
// JSON number or a string of one.
func percent(raw json.RawMessage) (int, error) {
	s := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0, err
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v != math.Trunc(v) || v < 0 || v > 100 {
		return 0, fmt.Errorf("probability %s", raw)
	}
	return int(v), nil
}

// id reads an object ID, written as a string or a JSON number of digits.
func id(raw json.RawMessage) (string, error) {
	s := string(bytes.TrimSpace(raw))
	if s == "null" {
		return "", fmt.Errorf("ID null")
	}
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
	} else if strings.Trim(s, "0123456789") != "" {
		return "", fmt.Errorf("ID %s", raw)
	}
	if !validID.MatchString(s) {
		return "", fmt.Errorf("ID %s", raw)
	}
	return s, nil
}

// printable reports whether s is 1 to maxProductLen printable ASCII
// characters, so it travels in the X-Radar-Metadata header as it is.
func printable(s string) bool {
	if s == "" || len(s) > maxProductLen {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
