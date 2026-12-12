//go:build integration

package radarclient_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/radarclient"
)

// baseURL is where task smoke:client points this test. A fixture cannot
// prove real header casing through a real ASGI stack, the real Content-Type
// per encoding, the real base64 envelope, or a real Retry-After.
func baseURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("RADAR_BASE_URL")
	if url == "" {
		t.Skip("RADAR_BASE_URL is unset; run via `task smoke:client`")
	}
	return url
}

// siteFor reads the site from the environment rather than hardcoding it:
// taskfile.yml's SITE var owns that value, and a const here would silently
// diverge from it — rendering a different, unwarmed site while smoke:wire
// still passed.
func siteFor(t *testing.T) string {
	t.Helper()
	if s := os.Getenv("RADAR_SITE"); s != "" {
		return s
	}
	t.Skip("RADAR_SITE is unset; run via `task smoke:client`")
	return ""
}

func newClient(t *testing.T) *radarclient.Client {
	t.Helper()
	// nil is the package default base transport.
	return newClientVia(t, nil)
}

// wireRecorder is a base transport that remembers what the last attempt put
// on the wire and what came back. Scan.Data is identical under both encodings
// by design, which is exactly why the payload cannot show which exchange
// happened; the query and the Content-Type can.
type wireRecorder struct {
	mu          sync.Mutex
	encoding    string
	contentType string
}

func (w *wireRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.encoding = req.URL.Query().Get("encoding")
	w.contentType = resp.Header.Get("Content-Type")
	return resp, nil
}

func (w *wireRecorder) last() (encoding, contentType string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.encoding, w.contentType
}

func newClientVia(t *testing.T, transport http.RoundTripper) *radarclient.Client {
	t.Helper()
	// 180s per attempt: a cold PNG render is 10-16s native and ~40s under
	// Rosetta, and the container in `task smoke` runs linux/amd64. Only the
	// PNG subtest is likely to be a cache hit — smoke:wire warms
	// ?source=l2&format=png (taskfile.yml) and nothing else — so the
	// GeoJSON subtest pays for a cold render, and even the PNG misses if a
	// new Level II chunk lands first (service.py folds the chunk count into
	// the cache key, and discovery TTL is 30s).
	c, err := radarclient.New(radarclient.Config{
		BaseURL:   baseURL(t),
		Timeout:   180 * time.Second,
		UserAgent: "radar-smoke-client/1",
		Transport: transport,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestIntegration_PNGGeoJSONEncodingsAndAnErrorPath(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	site := siteFor(t)

	t.Run("png_returns_bytes_and_a_decodable_envelope", func(t *testing.T) {
		scan, err := c.PNG(ctx, site, radarclient.WithSource(radarclient.SourceL2))
		if err != nil {
			t.Fatalf("PNG: %v", err)
		}
		if len(scan.Data) == 0 {
			t.Fatal("PNG returned zero bytes")
		}
		if len(scan.Data) < 8 || string(scan.Data[1:4]) != "PNG" {
			t.Errorf("Data does not start with a PNG signature: % x", scan.Data[:min(8, len(scan.Data))])
		}
		if scan.Metadata.Site == "" || scan.Metadata.Format != "png" {
			t.Errorf("Metadata = %+v, want a populated envelope with format=png", scan.Metadata)
		}
		if scan.Metadata.ScanTime.IsZero() {
			t.Error("ScanTime is zero; the RFC3339 parse did not run")
		}
	})

	t.Run("geojson_parses_as_a_FeatureCollection", func(t *testing.T) {
		scan, err := c.GeoJSON(ctx, site, radarclient.WithSource(radarclient.SourceL2))
		if err != nil {
			t.Fatalf("GeoJSON: %v", err)
		}
		var doc struct {
			Type     string            `json:"type"`
			Features []json.RawMessage `json:"features"`
		}
		if err := json.Unmarshal(scan.Data, &doc); err != nil {
			t.Fatalf("GeoJSON body is not JSON: %v", err)
		}
		if doc.Type != "FeatureCollection" {
			t.Errorf("type = %q, want FeatureCollection", doc.Type)
		}
		if scan.Metadata.Format != "geojson" {
			t.Errorf("Metadata.Format = %q, want geojson", scan.Metadata.Format)
		}
	})

	t.Run("base64_yields_byte-identical_data", func(t *testing.T) {
		wire := &wireRecorder{}
		c := newClientVia(t, wire)

		// The PAIR is tried twice. Discovery is cached for 30s and the Level
		// II chunk count is part of the render's cache key, so a chunk that
		// lands between the two calls makes the second one a newer scan:
		// about one run in a thousand. A mismatch twice running is not that.
		var raw, b64 *radarclient.Scan
		for attempt := range 2 {
			var err error
			raw, err = c.GeoJSON(ctx, site, radarclient.WithSource(radarclient.SourceL2))
			if err != nil {
				t.Fatalf("GeoJSON raw: %v", err)
			}
			b64, err = c.GeoJSON(ctx, site,
				radarclient.WithSource(radarclient.SourceL2),
				radarclient.WithEncoding(radarclient.EncodingBase64))
			if err != nil {
				t.Fatalf("GeoJSON base64: %v", err)
			}
			if bytes.Equal(raw.Data, b64.Data) {
				break
			}
			t.Logf("attempt %d: %d raw bytes vs %d base64 bytes; a new chunk may have landed between the calls",
				attempt+1, len(raw.Data), len(b64.Data))
		}
		if !bytes.Equal(raw.Data, b64.Data) {
			t.Fatalf("encoding changed the payload twice running: %d raw bytes vs %d base64 bytes",
				len(raw.Data), len(b64.Data))
		}

		// Equal payloads do not show that the base64 path ran: a client that
		// dropped WithEncoding would fetch raw twice and compare equal. The
		// last exchange on the wire is the second call's, and it must have
		// asked for base64 and been answered with the JSON envelope.
		encoding, contentType := wire.last()
		if encoding != "base64" {
			t.Errorf("the second request carried encoding=%q, want base64: WithEncoding did not reach the wire", encoding)
		}
		if !strings.HasPrefix(contentType, "application/json") {
			t.Errorf("the second response was %q, want the application/json envelope", contentType)
		}

		// The same scan under both encodings, so the same identity. Only the
		// identity: data_age_seconds grows between the two calls.
		rm, bm := raw.Metadata, b64.Metadata
		if bm.Format != "geojson" || bm.Site != rm.Site || bm.Product != rm.Product || !bm.ScanTime.Equal(rm.ScanTime) {
			t.Errorf("base64 Metadata = %+v, want the same site, product and scan time as raw %+v", bm, rm)
		}
	})

	t.Run("png_with_storm_tracks_reports_the_overlay", func(t *testing.T) {
		// Whether the radar has storms is up to the weather, so this pins
		// the contract, not a drawing: one status, and a drawn one names a
		// volume at most 20 minutes before the scan.
		scan, err := c.PNG(ctx, site, radarclient.WithSource(radarclient.SourceL2),
			radarclient.WithOverlays(radarclient.OverlayStormTracks, radarclient.OverlayStormTrackHistory))
		if err != nil {
			t.Fatalf("PNG: %v", err)
		}
		o := scan.Metadata.Overlays
		if len(o) != 2 || o[0].Name != radarclient.OverlayStormTrackHistory || o[1].Name != radarclient.OverlayStormTracks {
			t.Fatalf("Overlays = %+v, want storm_track_history then storm_tracks", o)
		}
		for _, s := range o {
			if lag := scan.Metadata.ScanTime.Sub(s.VolumeTime); s.Drawn && (lag < 0 || lag > 20*time.Minute) {
				t.Errorf("%s from %v drawn over a scan at %v", s.Name, s.VolumeTime, scan.Metadata.ScanTime)
			}
			if s.Drawn && (s.Shown > s.Cells || s.Shown > 12) {
				t.Errorf("%s shown %d of %d cells, want at most 12 under the default track limit", s.Name, s.Shown, s.Cells)
			}
		}
	})

	t.Run("geojson_with_prob_severe_reports_the_overlay", func(t *testing.T) {
		// The feed publishes a national file every two minutes, so a live
		// scan normally gets one; the weather decides how many objects.
		// This pins the contract: one status, and a drawn one names a file
		// at most 20 minutes before the scan, its version, and every object
		// over the scan written (prob_min=auto keeps all in GeoJSON).
		scan, err := c.GeoJSON(ctx, site, radarclient.WithSource(radarclient.SourceL2),
			radarclient.WithOverlays(radarclient.OverlayProbSevere), radarclient.WithProbMin(radarclient.ProbMinAuto))
		if err != nil {
			t.Fatalf("GeoJSON: %v", err)
		}
		o := scan.Metadata.Overlays
		if len(o) != 1 || o[0].Name != radarclient.OverlayProbSevere {
			t.Fatalf("Overlays = %+v, want prob_severe", o)
		}
		if s := o[0]; s.Drawn {
			if lag := scan.Metadata.ScanTime.Sub(s.ValidTime); lag < 0 || lag > 20*time.Minute || s.Product == "" || s.Shown != s.Objects {
				t.Errorf("status %+v over a scan at %v", s, scan.Metadata.ScanTime)
			}
		}
	})

	t.Run("a_real_server-side_error_returns_a_code_from_the_closed_set", func(t *testing.T) {
		// This must make a ROUND TRIP. GeoJSON(ctx, "ZZZ") would not: the
		// local allowlist guard short-circuits it with zero requests, and
		// Task 7 already covers that path against httptest. What is
		// untested without a container is decodeAPIError against a REAL
		// envelope, at real header casing, through a real ASGI stack.
		//
		// width=10 violates app.py:189's ge=200, so FastAPI's
		// RequestValidationError reaches _validation_handler (app.py:72-84)
		// and comes back as 400 {"error":"unsupported","detail":"invalid
		// width: ..."} — for zero render cost, and one attempt under the
		// retry table's 400 row.
		_, err := c.PNG(ctx, site, radarclient.WithWidth(10))
		if err == nil {
			t.Fatal("PNG with width=10 succeeded; the service did not reject it")
		}
		if !errors.Is(err, radarclient.ErrUnsupported) {
			t.Fatalf("err = %v, want ErrUnsupported", err)
		}
		var apiErr *radarclient.APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("errors.As did not yield *APIError; err = %v", err)
		}
		if apiErr.Status != 400 {
			t.Errorf("Status = %d, want 400", apiErr.Status)
		}
		if apiErr.Detail == "" {
			t.Error("Detail is empty; the envelope's detail did not survive decoding")
		}
		closed := map[string]bool{
			"unknown_site": true, "unsupported": true, "no_recent_scan": true,
			"decode_failed": true, "queue_full": true, "internal": true,
		}
		if !closed[apiErr.Code] {
			t.Errorf("Code = %q, which is outside the closed set", apiErr.Code)
		}
	})

	t.Run("the_local_allowlist_guard_still_fires", func(t *testing.T) {
		if _, err := c.GeoJSON(ctx, "ZZZ"); !errors.Is(err, radarclient.ErrUnknownSite) {
			t.Fatalf("GeoJSON(ZZZ) err = %v, want ErrUnknownSite", err)
		}
	})
}

// TestIntegration_Tilt asks the real service for an upper tilt of real data
// (issue #47): Level II tilt 2 is a higher angle than tilt 1 and says so in
// the envelope, and Level III tilt 3 is served as N1B.
func TestIntegration_Tilt(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	site := siteFor(t)

	low, err := c.PNG(ctx, site, radarclient.WithSource(radarclient.SourceL2))
	if err != nil {
		t.Fatalf("PNG tilt 1: %v", err)
	}
	high, err := c.PNG(ctx, site, radarclient.WithSource(radarclient.SourceL2), radarclient.WithTilt(2))
	if err != nil {
		t.Fatalf("PNG tilt 2: %v", err)
	}
	if low.Metadata.Tilt != 1 || high.Metadata.Tilt != 2 || high.Metadata.ElevationDeg <= low.Metadata.ElevationDeg {
		t.Errorf("tilt 1 = %d at %v°, tilt 2 = %d at %v°; want 1 and 2, the second higher",
			low.Metadata.Tilt, low.Metadata.ElevationDeg, high.Metadata.Tilt, high.Metadata.ElevationDeg)
	}

	l3, err := c.GeoJSON(ctx, site, radarclient.WithSource(radarclient.SourceL3), radarclient.WithTilt(3))
	if errors.Is(err, radarclient.ErrNoRecentScan) {
		t.Skipf("no recent Level III N1B for %s", site)
	}
	if err != nil {
		t.Fatalf("GeoJSON l3 tilt 3: %v", err)
	}
	if l3.Metadata.Tilt != 3 || l3.Metadata.Product != "N1B" || l3.Metadata.ElevationDeg <= 0.5 {
		t.Errorf("l3 tilt 3 = tilt %d product %q at %v°, want tilt 3 N1B above 0.5°",
			l3.Metadata.Tilt, l3.Metadata.Product, l3.Metadata.ElevationDeg)
	}
	_, err = c.PNG(ctx, site, radarclient.WithSource(radarclient.SourceL3), radarclient.WithTilt(7))
	if !errors.Is(err, radarclient.ErrUnsupported) {
		t.Errorf("l3 tilt 7: err = %v, want ErrUnsupported", err)
	}
}
