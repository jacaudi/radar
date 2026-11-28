//go:build integration

package radarclient_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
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

	t.Run("png returns bytes and a decodable envelope", func(t *testing.T) {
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

	t.Run("geojson parses as a FeatureCollection", func(t *testing.T) {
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

	t.Run("base64 yields byte-identical data", func(t *testing.T) {
		raw, err := c.GeoJSON(ctx, site, radarclient.WithSource(radarclient.SourceL2))
		if err != nil {
			t.Fatalf("GeoJSON raw: %v", err)
		}
		b64, err := c.GeoJSON(ctx, site,
			radarclient.WithSource(radarclient.SourceL2),
			radarclient.WithEncoding(radarclient.EncodingBase64))
		if err != nil {
			t.Fatalf("GeoJSON base64: %v", err)
		}
		if !bytes.Equal(raw.Data, b64.Data) {
			t.Errorf("encoding changed the payload: %d raw bytes vs %d base64 bytes",
				len(raw.Data), len(b64.Data))
		}
	})

	t.Run("a real server-side error returns a code from the closed set", func(t *testing.T) {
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

	t.Run("the local allowlist guard still fires", func(t *testing.T) {
		_, err := c.GeoJSON(ctx, "ZZZ")
		if !errors.Is(err, radarclient.ErrUnknownSite) {
			t.Fatalf("GeoJSON(ZZZ) err = %v, want ErrUnknownSite", err)
		}
	})
}
