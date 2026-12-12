package scan

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/sites"
)

var when = time.Date(2026, 9, 18, 14, 32, 7, 0, time.UTC)

func tlx(t *testing.T) Site {
	t.Helper()
	s, ok := sites.Lookup("TLX")
	if !ok {
		t.Fatal("TLX missing from the site table")
	}
	return s
}

func decoded(t *testing.T, at time.Time) *DecodedScan {
	t.Helper()
	return &DecodedScan{
		Site: tlx(t), Source: "l2", Product: "base_reflectivity",
		RequestedProduct: "base_reflectivity", ScanTime: at, ElevationDeg: 0.48,
		VCP: 35, Complete: true, UploadedAt: when,
	}
}

func orderedKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %v %v", tok, err)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		key, _ := tok.(string)
		keys = append(keys, key)
		skip := make(json.RawMessage, 0)
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestMetadataHeaderJSONEqualsContract(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/fixtures/metadata_envelope.json")
	if err != nil {
		t.Fatal(err)
	}
	m := Metadata{
		Site: "TLX", ICAO: "KTLX", Source: "l3", Product: "N0Q", RequestedProduct: "N0B",
		Format: "geojson", ScanTime: Timestamp(time.Date(2026, 9, 22, 17, 4, 31, 0, time.UTC)),
		ElevationDeg: 0.5, Tilt: 1, VCP: 212, BBox: []float64{-99.1, 34.0, -95.4, 36.6},
		DataAgeSeconds: 143.25, Complete: true, ServiceVersion: "1.4.0",
	}
	header, err := m.Header()
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(header, "\n ") {
		t.Errorf("header is not compact: %q", header)
	}
	var want, got map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(header), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("header = %v, want %v", got, want)
	}
	if g, w := orderedKeys(t, []byte(header)), orderedKeys(t, raw); !reflect.DeepEqual(g, w) {
		t.Errorf("key order = %v, want %v", g, w)
	}
}

func TestMetadataBBoxNullWhenAbsent(t *testing.T) {
	m := Metadata{ScanTime: Timestamp(when)}
	var got map[string]any
	header, err := m.Header()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(header), &got); err != nil {
		t.Fatal(err)
	}
	if v, ok := got["bbox"]; !ok || v != nil {
		t.Errorf("bbox = %v (present %v), want null", v, ok)
	}
}

func TestMetadataFromScanCarriesBothSiteForms(t *testing.T) {
	d := decoded(t, when)
	m := NewMetadata(d, "png", []float64{-99.1, 34.3, -96.2, 36.5}, 74.25, "1.4.0")
	if m.Site != "TLX" || m.ICAO != "KTLX" {
		t.Errorf("site = %q icao = %q", m.Site, m.ICAO)
	}
	if m.VCP != 35 || m.Format != "png" || !m.Complete || m.ServiceVersion != "1.4.0" {
		t.Errorf("unexpected metadata %+v", m)
	}
	var got map[string]any
	header, err := m.Header()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(header), &got); err != nil {
		t.Fatal(err)
	}
	if got["scan_time"] != "2026-09-18T14:32:07Z" || got["data_age_seconds"] != 74.25 || got["vcp"] != float64(35) {
		t.Errorf("header = %v", got)
	}
}

func TestMetadataReportsServedAndRequestedProduct(t *testing.T) {
	d := decoded(t, when)
	d.Source, d.Product, d.RequestedProduct = "l3", "N0Q", "N0B"
	m := NewMetadata(d, "geojson", nil, 1, "x")
	if m.Product != "N0Q" || m.RequestedProduct != "N0B" {
		t.Errorf("product = %q requested = %q", m.Product, m.RequestedProduct)
	}
}

func TestScanTimeFormat(t *testing.T) {
	ts := Timestamp(time.Date(2026, 9, 22, 17, 4, 41, 123_000_000, time.UTC))
	b, err := json.Marshal(ts)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `"2026-09-22T17:04:41Z"` {
		t.Errorf("got %s", b)
	}
}

func TestScanTimeNonUTCIsConvertedNotRelabelled(t *testing.T) {
	minus5 := time.FixedZone("UTC-5", -5*3600)
	b, err := json.Marshal(Timestamp(time.Date(2026, 9, 18, 9, 32, 7, 0, minus5)))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `"2026-09-18T14:32:07Z"` {
		t.Errorf("got %s", b)
	}
}

func TestMetadataBBoxIsNotAliasedByConstructor(t *testing.T) {
	bbox := []float64{-99.1, 34.3, -96.2, 36.5}
	m := NewMetadata(decoded(t, when), "png", bbox, 0, "x")
	bbox[0] = 0
	if m.BBox[0] != -99.1 {
		t.Errorf("BBox aliases the caller's slice: %v", m.BBox)
	}
}

func TestRenderOptionsDefaults(t *testing.T) {
	o := DefaultRenderOptions()
	if o.Width != 1000 || o.Height != 1100 || o.RangeKM != 150.0 {
		t.Errorf("defaults = %+v", o)
	}
	if o.CenterLat != nil || o.CenterLon != nil || o.View != "" {
		t.Errorf("defaults = %+v", o)
	}
}

func TestErrorCodeStatus(t *testing.T) {
	cases := []struct {
		code ErrorCode
		str  string
		want int
	}{
		{UnknownSite, "unknown_site", 400},
		{Unsupported, "unsupported", 400},
		{NoRecentScan, "no_recent_scan", 404},
		{DecodeFailed, "decode_failed", 502},
		{QueueFull, "queue_full", 503},
		{Internal, "internal", 500},
	}
	for _, tc := range cases {
		t.Run(tc.str, func(t *testing.T) {
			if string(tc.code) != tc.str {
				t.Errorf("code = %q, want %q", tc.code, tc.str)
			}
			if got := tc.code.Status(); got != tc.want {
				t.Errorf("Status = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestErrorCarriesCodeAndDetail(t *testing.T) {
	e := &Error{Code: NoRecentScan, Detail: "no Level II volume for KATX"}
	if e.Code != NoRecentScan || e.Error() != "no Level II volume for KATX" {
		t.Errorf("got %v", e)
	}
	var target *Error
	if !errors.As(error(e), &target) || target != e {
		t.Error("errors.As does not find *Error")
	}
}

func TestErrorUnwrapsCauseButPrintsDetail(t *testing.T) {
	cause := errors.New("NoSuchKey: bucket unidata-nexrad-level2")
	e := &Error{Code: DecodeFailed, Detail: "bad bytes", Err: cause}
	if !errors.Is(e, cause) {
		t.Error("errors.Is(e, cause) = false")
	}
	if e.Error() != "bad bytes" || strings.Contains(e.Error(), cause.Error()) {
		t.Errorf("Error() = %q", e.Error())
	}
}

func TestDecodedScanHelpers(t *testing.T) {
	d := decoded(t, when)
	d.Azimuth = make([]float64, 720)
	for i := range d.Azimuth {
		d.Azimuth[i] = float64(i) * 0.5
	}
	if d.NRays() != 720 || !d.Spans360() {
		t.Errorf("NRays = %d Spans360 = %v", d.NRays(), d.Spans360())
	}
	d.Azimuth = d.Azimuth[300:420]
	if d.Spans360() {
		t.Error("a 60 degree sector reported as 360")
	}
}

func TestScanRefFields(t *testing.T) {
	ref := Ref{Source: "l3", Site: tlx(t), Locator: []string{"k"}, Fallback: "rotation"}
	if ref.Site.ICAO != "KTLX" || ref.Fallback != "rotation" {
		t.Errorf("%+v", ref)
	}
}

func TestHeaderReportsNonFiniteFloat(t *testing.T) {
	for name, m := range map[string]Metadata{
		"nan_elevation": {ElevationDeg: math.NaN()},
		"inf_data_age":  {DataAgeSeconds: math.Inf(1)},
		"nan_in_bbox":   {BBox: []float64{math.NaN(), 0, 1, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			header, err := m.Header()
			if err == nil {
				t.Fatalf("Header() = %q, nil; want an error", header)
			}
			if header != "" {
				t.Errorf("header = %q alongside an error, want empty", header)
			}
		})
	}
}

func TestStaleAfterIsTwentyMinutes(t *testing.T) {
	if StaleAfter != 20*time.Minute {
		t.Fatalf("StaleAfter = %v, want 20m", StaleAfter)
	}
}

func TestRefArchiveDefaultsFalse(t *testing.T) {
	if (Ref{}).Archive {
		t.Fatal("zero Ref has Archive set")
	}
}

// The served tilt travels in the envelope next to its angle (issue #47).
func TestMetadataCarriesTheServedTilt(t *testing.T) {
	d := decoded(t, when)
	d.Tilt, d.ElevationDeg = 3, 1.27
	header, err := NewMetadata(d, "png", nil, 1, "x").Header()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(header, `"elevation_deg":1.27,"tilt":3,"vcp":35`) {
		t.Errorf("header %s lacks the tilt after elevation_deg", header)
	}
}
