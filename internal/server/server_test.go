package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/source/level2"
	"github.com/jacaudi/radar/internal/source/level3"
	"github.com/jacaudi/radar/radarclient"
)

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body is not JSON: %v\n%s", err, rec.Body.String())
	}
	return m
}

func decodeErr(t *testing.T, rec *httptest.ResponseRecorder) errBody {
	t.Helper()
	var b errBody
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("body is not the envelope: %v\n%s", err, rec.Body.String())
	}
	return b
}

// wantEnvelope asserts the status and the exact two-member envelope.
func wantEnvelope(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) errBody {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	m := decodeJSON(t, rec)
	if len(m) != 2 {
		t.Errorf("envelope has members %v, want exactly error and detail", slices.Sorted(maps.Keys(m)))
	}
	b := decodeErr(t, rec)
	if b.Error != code {
		t.Fatalf("error = %q, want %q (detail %q)", b.Error, code, b.Detail)
	}
	return b
}

// test_app.py::test_every_png_only_param_is_rejected_for_geojson.
func TestEveryPNGOnlyParamIsRejectedForGeoJSON(t *testing.T) {
	for _, tc := range []struct{ param, value string }{
		{"width", "650"}, {"height", "650"}, {"range_km", "200"},
		{"center_lat", "35.0"}, {"center_lon", "-97.0"}, {"view", "metro"},
	} {
		t.Run(tc.param, func(t *testing.T) {
			e := newEnv(t)
			rec := e.get(t, "/v1/scan/ATX?format=geojson&"+tc.param+"="+tc.value)
			b := wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
			if !strings.Contains(b.Detail, tc.param) {
				t.Errorf("detail %q does not name %s", b.Detail, tc.param)
			}
		})
	}
}

// test_app.py::test_validation_errors_never_echo_the_submitted_value.
func TestValidationErrorsNeverEchoTheSubmittedValue(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{
		"/v1/scan/ATX?center_lat=SENTINELVALUE",
		"/v1/scan/ATX?width=SENTINELVALUE",
		"/v1/scan/ATX?min_dbz=SENTINELVALUE",
		"/v1/scan/ATX?width=99999SENTINELVALUE",
	} {
		rec := e.get(t, target)
		wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
		if strings.Contains(rec.Body.String(), "SENTINELVALUE") {
			t.Errorf("%s echoed the value: %s", target, rec.Body.String())
		}
	}
}

// test_app.py::test_a_fault_outside_the_route_still_returns_the_envelope: a
// metadata header that cannot be encoded (a NaN elevation) fails after the
// pipeline returned.
func TestMetadataEncodeFailureIsInternal(t *testing.T) {
	e := newEnv(t)
	e.l2.set(func(f *fakeFetcher) { f.elevation = math.NaN() })
	rec := e.get(t, "/v1/scan/ATX")
	b := wantEnvelope(t, rec, http.StatusInternalServerError, "internal")
	if b.Detail != "internal error" {
		t.Errorf("detail = %q", b.Detail)
	}
	if errs := errsOf(e); len(errs) != 1 {
		t.Errorf("hook causes = %d, want 1", len(errs))
	}
	if !strings.Contains(e.scrape(t), `outcome="internal"`) {
		t.Error("the failed request was not counted as internal")
	}
}

// test_app.py::test_health_is_liveness_only, test_health_reports_uptime,
// test_ready_route.py::test_health_still_touches_nothing.
func TestHealthIsLivenessOnly(t *testing.T) {
	stub := &readyStub{status: http.StatusServiceUnavailable, body: `{"status":"not_ready","checks":[]}`}
	e := newEnv(t, func(c *envCfg) { c.ready = stub })
	rec := e.get(t, "/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := decodeJSON(t, rec)
	if body["status"] != "ok" || body["version"] != testVersion {
		t.Errorf("body = %v", body)
	}
	up, ok := body["uptime_seconds"].(float64)
	if !ok || up < 0 {
		t.Errorf("uptime_seconds = %v", body["uptime_seconds"])
	}
	if _, has := body["checks"]; has {
		t.Error("/health gained dependency checks")
	}
	if stub.calls.Load() != 0 {
		t.Error("/health asked the readiness handler")
	}
}

// test_app.py::test_raw_png_returns_image_bytes_with_a_metadata_header and
// test_metadata_header_is_single_line.
func TestRawPNGReturnsImageBytesWithAMetadataHeader(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type = %q", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), e.png.payload) {
		t.Errorf("body = %q", rec.Body.Bytes())
	}
	h := rec.Header().Get("X-Radar-Metadata")
	if strings.Contains(h, "\n") {
		t.Error("header spans lines")
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(h), &meta); err != nil {
		t.Fatal(err)
	}
	if meta["site"] != "ATX" || meta["icao"] != "KATX" || meta["vcp"] != float64(35) {
		t.Errorf("metadata = %v", meta)
	}
	if st, _ := meta["scan_time"].(string); !strings.HasSuffix(st, "Z") {
		t.Errorf("scan_time = %v", meta["scan_time"])
	}
}

// test_app.py::test_base64_encoding_returns_a_json_envelope.
func TestBase64EncodingReturnsAJSONEnvelope(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX?encoding=base64")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q", ct)
	}
	body := decodeJSON(t, rec)
	data, _ := body["data"].(string)
	got, err := base64.StdEncoding.DecodeString(data)
	if err != nil || !bytes.Equal(got, e.png.payload) {
		t.Errorf("data = %q, %v", got, err)
	}
	if md, _ := body["metadata"].(map[string]any); md["site"] != "ATX" {
		t.Errorf("metadata = %v", body["metadata"])
	}
	if rec.Header().Get("X-Radar-Metadata") == "" {
		t.Error("base64 response lost the metadata header")
	}
	if keys := orderedKeys(t, rec.Body.Bytes()); !slices.Equal(keys, []string{"data", "metadata"}) {
		t.Errorf("members = %v, want data then metadata", keys)
	}
}

// test_app.py::test_geojson_raw_uses_the_geo_json_media_type.
func TestGeoJSONRawUsesTheGeoJSONMediaType(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX?format=geojson")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/geo+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if decodeJSON(t, rec)["type"] != "FeatureCollection" {
		t.Errorf("body = %s", rec.Body.String())
	}
}

// test_app.py::test_defaults_are_l2_png_raw.
func TestDefaultsAreL2PNGRaw(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if e.l2.lastProduct() != testProduct {
		t.Errorf("product = %q, want the source default %q", e.l2.lastProduct(), testProduct)
	}
	if e.l3.latest.Load() != 0 || e.geo.calls.Load() != 0 {
		t.Error("a non-default source or format was used")
	}
	// The pipeline adds the mask floors; every request-supplied option is the default.
	got := e.png.seen()
	got.Floors = nil
	if got != scan.DefaultRenderOptions() {
		t.Errorf("options = %+v, want the defaults", got)
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(rec.Header().Get("X-Radar-Metadata")), &meta)
	if meta["source"] != "l2" || meta["format"] != "png" {
		t.Errorf("metadata = %v", meta)
	}
}

// test_app.py::test_query_parameters_reach_the_service.
func TestQueryParametersReachThePipeline(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/TLX?source=l3&product=N0B&format=geojson")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(rec.Header().Get("X-Radar-Metadata")), &meta)
	if meta["site"] != "TLX" || meta["source"] != "l3" || meta["requested_product"] != "N0B" || meta["format"] != "geojson" {
		t.Errorf("metadata = %v", meta)
	}
	if e.l3.lastProduct() != "N0B" {
		t.Errorf("product = %q", e.l3.lastProduct())
	}
}

// test_app.py::test_png_options_are_forwarded and test_view_is_forwarded.
func TestPNGOptionsAreForwarded(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX?width=600&height=650&range_km=200&center_lat=47.5&center_lon=-122.3")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	o := e.png.seen()
	if o.Width != 600 || o.Height != 650 || o.RangeKM != 200 {
		t.Errorf("options = %+v", o)
	}
	if o.CenterLat == nil || *o.CenterLat != 47.5 || o.CenterLon == nil || *o.CenterLon != -122.3 {
		t.Errorf("centre = %v, %v", o.CenterLat, o.CenterLon)
	}

	e = newEnv(t)
	if rec := e.get(t, "/v1/scan/ATX?view=metro"); rec.Code != http.StatusOK {
		t.Fatalf("view status = %d: %s", rec.Code, rec.Body.String())
	}
	// The pipeline resolves the named view to a centre and range.
	o = e.png.seen()
	if o.CenterLat == nil || *o.CenterLat != 47.61 || o.RangeKM != 70 {
		t.Errorf("view metro resolved to %+v", o)
	}
}

// test_app.py::test_every_error_code_maps_to_its_status.
func TestEveryErrorCodeMapsToItsStatus(t *testing.T) {
	for _, tc := range []struct {
		code   scan.ErrorCode
		status int
	}{
		{scan.UnknownSite, 400}, {scan.Unsupported, 400}, {scan.NoRecentScan, 404},
		{scan.DecodeFailed, 502}, {scan.QueueFull, 503}, {scan.Internal, 500},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			e := newEnv(t)
			e.png.set(func(r *fakeRenderer) { r.err = &scan.Error{Code: tc.code, Detail: "detail text"} })
			rec := e.get(t, "/v1/scan/ATX")
			b := wantEnvelope(t, rec, tc.status, string(tc.code))
			if b.Detail != "detail text" {
				t.Errorf("detail = %q", b.Detail)
			}
			if tc.code == scan.QueueFull && rec.Header().Get("Retry-After") != "2" {
				t.Errorf("Retry-After = %q", rec.Header().Get("Retry-After"))
			}
			if tc.code != scan.QueueFull && rec.Header().Get("Retry-After") != "" {
				t.Errorf("Retry-After on %s", tc.code)
			}
			if want := tc.code == scan.Internal; (len(errsOf(e))) == 1 != want {
				t.Errorf("hook calls = %d, want called=%v", len(errsOf(e)), want)
			}
		})
	}
}

// A quiet radar is a 404 no_recent_scan through the real pipeline.
func TestNoRecentScanIs404(t *testing.T) {
	e := newEnv(t)
	e.l2.set(func(f *fakeFetcher) { f.none = true })
	wantEnvelope(t, e.get(t, "/v1/scan/ATX"), http.StatusNotFound, "no_recent_scan")
	if len(errsOf(e)) != 0 {
		t.Error("a quiet radar called the error hook")
	}
}

// test_app.py::test_unexpected_exception_becomes_internal_without_leaking.
func TestUnexpectedErrorBecomesInternalWithoutLeaking(t *testing.T) {
	e := newEnv(t)
	cause := errors.New("s3://secret-bucket/key exploded")
	e.png.set(func(r *fakeRenderer) { r.err = cause })
	rec := e.get(t, "/v1/scan/ATX")
	wantEnvelope(t, rec, http.StatusInternalServerError, "internal")
	if strings.Contains(rec.Body.String(), "secret-bucket") {
		t.Errorf("leaked: %s", rec.Body.String())
	}
	errs := errsOf(e)
	if len(errs) != 1 || !errors.Is(errs[0], cause) {
		t.Errorf("hook errors = %v, want the cause", errs)
	}
}

// A panic in the pipeline's render flight and a panic in the server's own
// code both end as internal, without the panic value in the body.
func TestPanicsBecomeInternalWithoutLeaking(t *testing.T) {
	t.Run("render", func(t *testing.T) {
		e := newEnv(t)
		e.png.set(func(r *fakeRenderer) { r.panicv = "s3://secret-bucket/key panicked" })
		rec := e.get(t, "/v1/scan/ATX")
		wantEnvelope(t, rec, http.StatusInternalServerError, "internal")
		if strings.Contains(rec.Body.String(), "secret-bucket") {
			t.Errorf("leaked: %s", rec.Body.String())
		}
		if n := len(errsOf(e)); n != 1 {
			t.Errorf("hook calls = %d, want 1", n)
		}
	})
	t.Run("handler", func(t *testing.T) {
		stub := &readyStub{panicv: "secret-bucket panicked"}
		e := newEnv(t, func(c *envCfg) { c.ready = stub })
		rec := e.get(t, "/ready")
		b := wantEnvelope(t, rec, http.StatusInternalServerError, "internal")
		if b.Detail != "internal error" || strings.Contains(rec.Body.String(), "secret-bucket") {
			t.Errorf("body = %s", rec.Body.String())
		}
		errs := errsOf(e)
		if len(errs) != 1 {
			t.Fatalf("hook calls = %d, want 1", len(errs))
		}
		if strings.Contains(rec.Body.String(), errs[0].Error()) {
			t.Error("the hook error reached the body")
		}
	})
}

// test_app.py::test_bad_parameters_are_rejected_in_the_six_code_envelope.
func TestBadParametersAreRejectedInTheSixCodeEnvelope(t *testing.T) {
	for _, q := range []string{
		"source=l9", "format=jpeg", "encoding=rot13", "width=10", "width=99999", "range_km=1", "range_km=9999",
		"center_lat=200", "center_lon=-500", "height=199", "height=4001", "min_dbz=-33", "min_dbz=96",
		"product=" + strings.Repeat("p", 33), "view=" + strings.Repeat("v", 33), "width=abc", "range_km=far",
		"width=", "height=", "range_km=", "center_lat=", "center_lon=", "min_dbz=", "source=", "format=", "encoding=",
		"range_km=nan", "center_lat=NaN", "center_lon=nan", "format=geojson&min_dbz=nan", "range_km=0x1p6",
		"range_km=inf", "center_lat=-Inf", "format=geojson&min_dbz=+infinity",
	} {
		t.Run(q[:min(len(q), 20)], func(t *testing.T) {
			e := newEnv(t)
			rec := e.get(t, "/v1/scan/ATX?"+q)
			wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
			if e.l2.latest.Load() != 0 {
				t.Error("a rejected request reached the source")
			}
		})
	}
}

// The bounds sit exactly where app.py:181-201 puts them; the edge values pass.
func TestParameterBoundsAreInclusive(t *testing.T) {
	for _, q := range []string{
		"width=200", "width=4000", "height=200", "height=4000", "range_km=10", "range_km=460",
		"center_lat=-90", "center_lat=90", "center_lon=-180", "center_lon=180",
		"product=" + strings.Repeat("p", 32),
	} {
		t.Run(q[:min(len(q), 20)], func(t *testing.T) {
			e := newEnv(t)
			rec := e.get(t, "/v1/scan/ATX?"+q)
			if strings.HasPrefix(q, "product=") {
				// A 32-character product is valid input; the source rejects it.
				wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
				return
			}
			if rec.Code != http.StatusOK {
				t.Errorf("status = %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
	for _, q := range []string{"min_dbz=-32", "min_dbz=95"} {
		e := newEnv(t)
		if rec := e.get(t, "/v1/scan/ATX?format=geojson&"+q); rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d: %s", q, rec.Code, rec.Body.String())
		}
	}
}

// The min_dbz bounds are the config's GEOJSON_MIN_DBZ bounds (app.py:195-200).
func TestMinDBZBoundsMatchConfig(t *testing.T) {
	cfgAccepts := func(v string) bool {
		_, err := config.FromValues(func(k string) (string, bool) { return v, k == "GEOJSON_MIN_DBZ" }, 2)
		return err == nil
	}
	e := newEnv(t)
	for _, v := range []string{"-32", "95", "-32.5", "95.5", "0"} {
		rec := e.get(t, "/v1/scan/ATX?format=geojson&min_dbz="+v)
		if got := rec.Code == http.StatusOK; got != cfgAccepts(v) {
			t.Errorf("min_dbz=%s: server accepts %v, config accepts %v", v, got, cfgAccepts(v))
		}
	}
}

// Validation order: encoding, source, format are checked before the site.
func TestValidationOrder(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		query, detail string
	}{
		{"encoding=rot13&source=l9&format=jpeg", "encoding"},
		{"source=l9&format=jpeg", "source"},
		{"format=jpeg", "format"},
	} {
		rec := e.get(t, "/v1/scan/NOPE?"+tc.query)
		b := wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
		if !strings.Contains(b.Detail, tc.detail) {
			t.Errorf("%s: detail %q does not name %s", tc.query, b.Detail, tc.detail)
		}
	}
	// With all three valid, the unknown site is what is reported.
	wantEnvelope(t, e.get(t, "/v1/scan/NOPE"), http.StatusBadRequest, "unknown_site")
	// A parameter bound failure precedes the handler's own checks.
	b := wantEnvelope(t, e.get(t, "/v1/scan/ATX?width=10&encoding=rot13"), http.StatusBadRequest, "unsupported")
	if !strings.Contains(b.Detail, "invalid width") {
		t.Errorf("detail = %q", b.Detail)
	}
}

// test_app.py::test_only_named_png_params_count_as_supplied: a PNG-only
// parameter written at its default value still counts as supplied, and one
// that is not PNG-only never does.
func TestOnlyNamedPNGParamsCountAsSupplied(t *testing.T) {
	e := newEnv(t)
	if rec := e.get(t, "/v1/scan/ATX?format=geojson"); rec.Code != http.StatusOK {
		t.Fatalf("no params: status = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := e.get(t, "/v1/scan/ATX?format=geojson&unknown=1&product=base_reflectivity&min_dbz=20"); rec.Code != http.StatusOK {
		t.Fatalf("non-PNG params: status = %d: %s", rec.Code, rec.Body.String())
	}
	b := wantEnvelope(t, e.get(t, "/v1/scan/ATX?format=geojson&width=1000"), http.StatusBadRequest, "unsupported")
	if !strings.Contains(b.Detail, "width") {
		t.Errorf("detail = %q", b.Detail)
	}
}

// test_app.py::test_unknown_route_uses_the_envelope_too and
// test_router_http_exception_handler_maps_status_to_code: 4xx router statuses
// answer unsupported with the router's status.
func TestHumaOverrides(t *testing.T) {
	e := newEnv(t)
	t.Run("no_schema_member", func(t *testing.T) {
		for _, target := range []string{
			"/v1/scan/ATX?width=10", "/nope", "/v1/scan/ATX?encoding=base64", "/health", "/v1/scan/NOPE",
		} {
			rec := e.get(t, target)
			if strings.Contains(rec.Body.String(), "$schema") || rec.Header().Get("Link") != "" {
				t.Errorf("%s carries a schema link: %s %v", target, rec.Body.String(), rec.Header())
			}
		}
	})
	t.Run("width_below_the_bound", func(t *testing.T) {
		rec := e.get(t, "/v1/scan/ATX?width=10")
		b := wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
		if !strings.HasPrefix(b.Detail, "invalid width: ") {
			t.Errorf("detail = %q, want invalid width: <msg>", b.Detail)
		}
	})
	t.Run("unknown_route", func(t *testing.T) {
		rec := e.get(t, "/nope")
		b := wantEnvelope(t, rec, http.StatusNotFound, "unsupported")
		if b.Detail != "Not Found" {
			t.Errorf("detail = %q", b.Detail)
		}
		wantEnvelope(t, e.get(t, "/v1/nope"), http.StatusNotFound, "unsupported")
	})
	t.Run("wrong_method", func(t *testing.T) {
		rec := do(t, e.h, http.MethodPost, "/health")
		b := wantEnvelope(t, rec, http.StatusMethodNotAllowed, "unsupported")
		if b.Detail != "Method Not Allowed" {
			t.Errorf("detail = %q", b.Detail)
		}
		if !strings.Contains(rec.Header().Get("Allow"), "GET") {
			t.Errorf("Allow = %q", rec.Header().Get("Allow"))
		}
	})
}

// TestOpenAPIServed replaces test_app.py::test_openapi_schema_is_not_served:
// the Go service publishes its spec.
func TestOpenAPIServed(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/openapi.json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var spec struct {
		OpenAPI string `json:"openapi"`
		Info    struct {
			Title       string `json:"title"`
			Version     string `json:"version"`
			Description string `json:"description"`
		} `json:"info"`
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(spec.OpenAPI, "3.1") {
		t.Errorf("openapi = %q", spec.OpenAPI)
	}
	for _, p := range []string{"/v1/scan/{site}", "/health", "/ready"} {
		if _, ok := spec.Paths[p]; !ok {
			t.Errorf("spec lacks %s; has %v", p, slices.Sorted(maps.Keys(spec.Paths)))
		}
	}
	if spec.Info.Version != testVersion || spec.Info.Title != "radar" {
		t.Errorf("info = %+v", spec.Info)
	}
	if !strings.Contains(spec.Info.Description, "basemap") {
		t.Errorf("description does not state the basemap coverage behaviour: %q", spec.Info.Description)
	}
	docs := e.get(t, "/docs")
	if docs.Code != http.StatusOK || !strings.HasPrefix(docs.Header().Get("Content-Type"), "text/html") {
		t.Errorf("/docs: status %d, type %q", docs.Code, docs.Header().Get("Content-Type"))
	}
	// Design §6.4 (D19): the docs page is Scalar, not Huma's default Stoplight.
	if body := docs.Body.String(); !strings.Contains(body, "scalar") || strings.Contains(body, "stoplight") {
		t.Errorf("/docs is not the Scalar renderer: %.200q", body)
	}
}

// readyStub is a readiness handler with a call counter.
type readyStub struct {
	calls      atomic.Int32
	status     int
	body       string
	panicv     any
	writeFirst bool // panic after the response started, not before
}

func (s *readyStub) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.calls.Add(1)
	if s.panicv != nil && !s.writeFirst {
		panic(s.panicv)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(s.status)
	_, _ = io.WriteString(w, s.body)
	if s.panicv != nil {
		panic(s.panicv)
	}
}

const readyDoc = `{"status":"ready","version":"test","checks":[{"name":"sites_table","status":"pass"}]}`

// test_ready_route.py: the document, the codes and the no-cache header.
func TestReady(t *testing.T) {
	t.Run("returns_200_and_the_document", func(t *testing.T) {
		e := newEnv(t, func(c *envCfg) { c.ready = &readyStub{status: 200, body: readyDoc} })
		rec := e.get(t, "/ready")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		body := decodeJSON(t, rec)
		if body["status"] != "ready" || body["version"] != testVersion {
			t.Errorf("body = %v", body)
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
		}
	})
	t.Run("not_ready_is_503_with_the_same_shape", func(t *testing.T) {
		doc := `{"status":"not_ready","version":"test","checks":[{"name":"sites_table","status":"fail"}]}`
		e := newEnv(t, func(c *envCfg) { c.ready = &readyStub{status: 503, body: doc} })
		rec := e.get(t, "/ready")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d", rec.Code)
		}
		body := decodeJSON(t, rec)
		if _, has := body["error"]; has || body["status"] != "not_ready" {
			t.Errorf("body = %v, want a readiness document, not the error envelope", body)
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
		}
	})
	t.Run("asks_the_handler_every_time", func(t *testing.T) {
		stub := &readyStub{status: 200, body: readyDoc}
		e := newEnv(t, func(c *envCfg) { c.ready = stub })
		e.get(t, "/ready")
		e.get(t, "/ready")
		if stub.calls.Load() != 2 {
			t.Errorf("calls = %d, want 2", stub.calls.Load())
		}
	})
	t.Run("answers_503_when_no_handler_is_wired", func(t *testing.T) {
		e := newEnv(t)
		rec := e.get(t, "/ready")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d", rec.Code)
		}
		body := decodeJSON(t, rec)
		if body["status"] != "not_ready" || body["version"] != testVersion {
			t.Errorf("body = %v", body)
		}
		if !strings.Contains(rec.Body.String(), `"checks":[]`) {
			t.Errorf("checks is not an empty list: %s", rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
		}
	})
}

// test_matrix.py::test_every_matrix_cell_serves_over_http, with fake renderers
// and fetchers in place of the fixtures.
func TestEveryMatrixCellServesOverHTTP(t *testing.T) {
	for _, tc := range []struct {
		site, source, product, format, contentType, magic string
	}{
		{"ATX", "l2", testProduct, "png", "image/png", "\x89PNG"},
		{"ATX", "l2", testProduct, "geojson", "application/geo+json", `{"`},
		{"TLX", "l3", "N0B", "png", "image/png", "\x89PNG"},
		{"TLX", "l3", "N0B", "geojson", "application/geo+json", `{"`},
	} {
		t.Run(tc.site+"_"+tc.source+"_"+tc.format, func(t *testing.T) {
			e := newEnv(t)
			rec := e.get(t, fmt.Sprintf("/v1/scan/%s?source=%s&product=%s&format=%s", tc.site, tc.source, tc.product, tc.format))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get("Content-Type") != tc.contentType || !strings.HasPrefix(rec.Body.String(), tc.magic) {
				t.Errorf("type %q, body %q", rec.Header().Get("Content-Type"), rec.Body.Bytes()[:4])
			}
			var meta map[string]any
			if err := json.Unmarshal([]byte(rec.Header().Get("X-Radar-Metadata")), &meta); err != nil {
				t.Fatal(err)
			}
			sameCell := meta["site"] == tc.site && meta["source"] == tc.source && meta["format"] == tc.format
			if !sameCell || meta["bbox"] == nil {
				t.Errorf("metadata = %v", meta)
			}
			if _, ok := meta["vcp"].(float64); !ok {
				t.Errorf("vcp = %v", meta["vcp"])
			}
		})
	}
}

// test_matrix.py::test_embedded_geojson_metadata_is_a_strict_subset_of_the_header,
// with the real GeoJSON renderer: every key of the payload's metadata member is
// in X-Radar-Metadata with the same value.
func TestEmbeddedGeoJSONMetadataIsASubsetOfTheHeader(t *testing.T) {
	e := newEnv(t, func(c *envCfg) { c.realGeoJSON = true })
	rec := e.get(t, "/v1/scan/TLX?source=l3&product=N0B&format=geojson")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var header map[string]any
	if err := json.Unmarshal([]byte(rec.Header().Get("X-Radar-Metadata")), &header); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Type     string         `json:"type"`
		Metadata map[string]any `json:"metadata"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not the real renderer's JSON: %v", err)
	}
	if body.Type != "FeatureCollection" || len(body.Metadata) == 0 || len(body.Metadata) >= len(header) {
		t.Fatalf("type %q, %d embedded keys, %d header keys", body.Type, len(body.Metadata), len(header))
	}
	for k, v := range body.Metadata {
		if hv, ok := header[k]; !ok || fmt.Sprint(hv) != fmt.Sprint(v) {
			t.Errorf("%s: embedded %v, header %v (present %v)", k, v, hv, ok)
		}
	}
}

// test_matrix.py::test_png_options_rejected_on_the_geojson_path and
// test_view_is_rejected_on_the_geojson_path_too are covered by
// TestEveryPNGOnlyParamIsRejectedForGeoJSON, which also covers all six names.

// test_matrix.py::test_icao_and_lowercase_both_resolve, and the Review Focus
// 2 site forms: the same scan for tlx, TLX, KTLX and " ktlx ".
func TestScanSiteForms(t *testing.T) {
	e := newEnv(t)
	first := e.get(t, "/v1/scan/tlx")
	if first.Code != http.StatusOK {
		t.Fatalf("tlx: status = %d: %s", first.Code, first.Body.String())
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(first.Header().Get("X-Radar-Metadata")), &meta)
	if meta["site"] != "TLX" || meta["icao"] != "KTLX" {
		t.Errorf("metadata = %v", meta)
	}
	for _, site := range []string{"TLX", "KTLX", "%20ktlx%20"} {
		t.Run(site, func(t *testing.T) {
			rec := e.get(t, "/v1/scan/"+site)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
			}
			sameHeader := rec.Header().Get("X-Radar-Metadata") == first.Header().Get("X-Radar-Metadata")
			if !sameHeader || !bytes.Equal(rec.Body.Bytes(), first.Body.Bytes()) {
				t.Error("differs from the lower-case form")
			}
		})
	}
	t.Run("icao_lowercase", func(t *testing.T) {
		rec := e.get(t, "/v1/scan/katx")
		var meta map[string]any
		_ = json.Unmarshal([]byte(rec.Header().Get("X-Radar-Metadata")), &meta)
		if rec.Code != http.StatusOK || meta["site"] != "ATX" {
			t.Errorf("status %d, site %v", rec.Code, meta["site"])
		}
	})
	if e.png.calls.Load() != 2 { // one render for TLX (cached after), one for ATX
		t.Errorf("renders = %d, want 2", e.png.calls.Load())
	}
}

// Review Focus 2: an unknown site is rejected before any source call.
func TestUnknownSiteMakesNoS3Call(t *testing.T) {
	e := newEnv(t)
	for _, site := range []string{"XYZ", "KXYZ", "%20", "TLXX", "..%2F..%2Fetc"} {
		wantEnvelope(t, e.get(t, "/v1/scan/"+site), http.StatusBadRequest, "unknown_site")
	}
	for _, e2 := range []*fakeFetcher{e.l2, e.l3} {
		if e2.latest.Load() != 0 || e2.download.Load() != 0 {
			t.Errorf("source called: latest %d, download %d", e2.latest.Load(), e2.download.Load())
		}
	}
}

// test_metadata_contract.py: the header and the base64 member are JSON-equal to
// the committed envelope (same keys in the same order, same values).
func TestMetadataContract(t *testing.T) {
	fixture, err := readFixture("../../testdata/fixtures/metadata_envelope.json")
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, func(c *envCfg) { c.version, c.age = "1.4.0", 143250*time.Millisecond })
	e.l3.set(func(f *fakeFetcher) {
		f.product, f.elevation, f.vcp = "N0Q", 0.5, 212
		f.scanTime = time.Date(2026, 9, 22, 17, 4, 31, 0, time.UTC)
	})
	e.geo.set(func(r *fakeRenderer) { r.bbox = []float64{-99.1, 34.0, -95.4, 36.6} })
	rec := e.get(t, "/v1/scan/TLX?source=l3&product=N0B&format=geojson")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	want := orderedKeys(t, fixture)
	header := rec.Header().Get("X-Radar-Metadata")
	if got := orderedKeys(t, []byte(header)); !slices.Equal(got, want) {
		t.Errorf("header keys = %v, want %v", got, want)
	}
	assertJSONEqual(t, "header", []byte(header), fixture)

	b64 := e.get(t, "/v1/scan/TLX?source=l3&product=N0B&format=geojson&encoding=base64")
	var body struct {
		Metadata json.RawMessage `json:"metadata"`
	}
	if err := json.Unmarshal(b64.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got := orderedKeys(t, body.Metadata); !slices.Equal(got, want) {
		t.Errorf("base64 metadata keys = %v, want %v", got, want)
	}
	assertJSONEqual(t, "base64 metadata", body.Metadata, fixture)
}

// test_level3.py::test_build_sources_builds_only_what_exists: the Level II and
// Level III sources register under "l2" and "l3", and "l2" is the default.
// Constructing them needs no S3 call.
func TestBuildSourcesBuildsOnlyWhatExists(t *testing.T) {
	l2, l3 := level2.New(nil), level3.New(nil)
	srcs := map[string]pipeline.Source{
		l2.Name(): {Products: l2.Products(), DefaultProduct: l2.DefaultProduct(), Fetcher: l2},
		l3.Name(): {Products: l3.Products(), DefaultProduct: l3.DefaultProduct(), Fetcher: l3},
	}
	if got := slices.Sorted(maps.Keys(srcs)); !slices.Equal(got, []string{"l2", "l3"}) {
		t.Errorf("sources = %v, want [l2 l3]", got)
	}
	if pipeline.DefaultSource != "l2" {
		t.Errorf("default source = %q", pipeline.DefaultSource)
	}
	if got := pipeline.SourceNames(); !slices.Equal(got, []string{"l2", "l3"}) {
		t.Errorf("SourceNames = %v", got)
	}
}

// m.Request and m.RenderDuration are recorded in the handler, on cache hits
// too (app.py:241-265).
func TestRequestMetricsAreRecordedInTheHandler(t *testing.T) {
	e := newEnv(t)
	for range 2 { // the second is a cache hit
		if rec := e.get(t, "/v1/scan/ATX"); rec.Code != http.StatusOK {
			t.Errorf("status = %d", rec.Code)
		}
	}
	e.png.set(func(r *fakeRenderer) { r.err = &scan.Error{Code: scan.DecodeFailed, Detail: "x"} })
	e.get(t, "/v1/scan/ATX?width=601")
	e.get(t, "/v1/scan/NOPE")
	e.get(t, "/v1/scan/ATX?width=10") // rejected before the handler: not counted

	out := e.scrape(t)
	if !hasLine(out, "radar_requests_total{", `format="png"`, `outcome="ok"`, `source="l2"`, "} 2") {
		t.Errorf("two ok requests not counted:\n%s", out)
	}
	decodeFailed := hasLine(out, "radar_requests_total{", `outcome="decode_failed"`, "} 1")
	unknownSite := hasLine(out, "radar_requests_total{", `outcome="unknown_site"`, "} 1")
	if !decodeFailed || !unknownSite {
		t.Errorf("error outcomes not counted:\n%s", out)
	}
	if !hasLine(out, "radar_render_duration_seconds_count{", `format="png"`, `source="l2"`, "} 2") {
		t.Errorf("render duration not recorded for the miss and the hit:\n%s", out)
	}
	if hasLine(out, "radar_render_duration_seconds_count{", "} 3") {
		t.Error("a failed request recorded a duration")
	}
}

// TestRadarclientAgainstServer drives the real server with the Go client.
func TestRadarclientAgainstServer(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	cl, err := radarclient.New(radarclient.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	png, err := cl.PNG(ctx, "ATX")
	if err != nil {
		t.Fatalf("PNG: %v", err)
	}
	pm := png.Metadata
	if !bytes.Equal(png.Data, e.png.payload) || pm.Site != "ATX" || pm.Format != "png" || pm.ServiceVersion != testVersion || !pm.ScanTime.Equal(when) {
		t.Errorf("PNG scan = %d bytes, %+v", len(png.Data), png.Metadata)
	}

	gj, err := cl.GeoJSON(ctx, "TLX", radarclient.WithSource(radarclient.SourceL3), radarclient.WithMinDBZ(25))
	if err != nil {
		t.Fatalf("GeoJSON: %v", err)
	}
	if !bytes.Equal(gj.Data, e.geo.payload) || gj.Metadata.Source != radarclient.SourceL3 || gj.Metadata.BBox == nil {
		t.Errorf("GeoJSON scan = %s, %+v", gj.Data, gj.Metadata)
	}

	b64, err := cl.PNG(ctx, "ATX", radarclient.WithEncoding(radarclient.EncodingBase64))
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	if !bytes.Equal(b64.Data, png.Data) || b64.Metadata.Site != png.Metadata.Site || !b64.Metadata.ScanTime.Equal(png.Metadata.ScanTime) {
		t.Error("base64 and raw encodings differ")
	}

	_, err = cl.PNG(ctx, "ATX", radarclient.WithRangeKM(1))
	var apiErr *radarclient.APIError
	if !errors.Is(err, radarclient.ErrUnsupported) || !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Errorf("a 400 gave %v, want ErrUnsupported", err)
	}
}

// TestDeadlineReturnsEnvelope: a handler that outlives its deadline answers in
// the envelope. With one worker and one queue slot, the request holding the
// worker gets internal (500); one waiting for the worker gets queue_full
// (503 + Retry-After: 2).
func TestDeadlineReturnsEnvelope(t *testing.T) {
	e := newEnv(t, func(c *envCfg) {
		c.workers, c.depth = 1, 1
		c.opts = append(c.opts, WithHandlerDeadline(50*time.Millisecond))
	})
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.png.set(func(r *fakeRenderer) {
		r.block = func() {
			once.Do(func() { close(started) })
			<-release
		}
	})
	t.Cleanup(func() { close(release) })

	holder := make(chan *httptest.ResponseRecorder, 1)
	go func() { holder <- do(t, e.h, http.MethodGet, "/v1/scan/ATX") }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the renderer never started")
	}
	waiter := make(chan *httptest.ResponseRecorder, 1)
	go func() { waiter <- do(t, e.h, http.MethodGet, "/v1/scan/ATX?width=600") }()

	row1, row2 := await(t, holder), await(t, waiter)
	wantEnvelope(t, row1, http.StatusInternalServerError, "internal")
	wantEnvelope(t, row2, http.StatusServiceUnavailable, "queue_full")
	if row2.Header().Get("Retry-After") != "2" {
		t.Errorf("Retry-After = %q", row2.Header().Get("Retry-After"))
	}
	if e.png.calls.Load() != 1 {
		t.Errorf("renders started = %d, want 1", e.png.calls.Load())
	}
}

// TestHandlerDeadlineDefault: the default is 50 s and the option replaces it.
func TestHandlerDeadlineDefault(t *testing.T) {
	st := defaultSettings()
	if st.deadline != 50*time.Second {
		t.Errorf("default deadline = %v, want 50s", st.deadline)
	}
	WithHandlerDeadline(7 * time.Second)(&st)
	if st.deadline != 7*time.Second {
		t.Errorf("deadline = %v", st.deadline)
	}
}

// TestErrorHookCalledOnInternal: the hook sees every internal outcome, with the
// request, and nothing else.
func TestErrorHookCalledOnInternal(t *testing.T) {
	e := newEnv(t)
	cause := errors.New("boom")
	e.png.set(func(r *fakeRenderer) { r.err = &scan.Error{Code: scan.Internal, Detail: "internal error", Err: cause} })
	e.get(t, "/v1/scan/ATX")
	e.l2.set(func(f *fakeFetcher) { f.none = true })
	e.get(t, "/v1/scan/ATX?width=700") // no_recent_scan: not internal
	e.get(t, "/v1/scan/ATX?width=10")  // validation: not internal
	var failed []AccessRecord
	for _, r := range e.hook.all() {
		if r.Cause != nil {
			failed = append(failed, r)
		}
	}
	if len(failed) != 1 || !errors.Is(failed[0].Cause, cause) {
		t.Fatalf("hook records with a cause = %+v, want exactly the internal cause", failed)
	}
	if failed[0].Path != "/v1/scan/ATX" || failed[0].Method != http.MethodGet {
		t.Errorf("hook record = %s %s", failed[0].Method, failed[0].Path)
	}
}

// await receives one response, failing the test if the request outlives every
// deadline.
func await(t *testing.T, ch <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case rec := <-ch:
		return rec
	case <-time.After(10 * time.Second):
		t.Fatal("a request outlived its deadline")
		return nil
	}
}

// A client that hangs up mid-request is not a service failure: the outcome is
// still counted as internal, but the error hook (a WARN in cmd/radar) is not
// called for it.
func TestClientDisconnectSkipsTheErrorHook(t *testing.T) {
	e := newEnv(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.png.set(func(r *fakeRenderer) {
		r.block = func() {
			once.Do(func() { close(entered) })
			<-release
		}
	})
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/scan/ATX", http.NoBody))
		done <- rec
	}()
	<-entered
	cancel() // the client disconnects while the render runs
	rec := await(t, done)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	r := only(t, e)
	if r.Cause != nil {
		t.Errorf("a client disconnect carried a cause: %v", r.Cause)
	}
	if !r.ClientGone || r.Code != scan.Internal || r.Status != http.StatusInternalServerError {
		t.Errorf("record = %+v, want ClientGone, internal, 500", r)
	}
	if !hasLine(e.scrape(t), "radar_requests_total{", `outcome="internal"`, "} 1") {
		t.Error("the disconnect was not counted as an internal outcome")
	}
}
