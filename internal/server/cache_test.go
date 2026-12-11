package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
)

// getWith serves one GET with the given request header fields.
func (e *env) getWith(t *testing.T, target string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	e.h.ServeHTTP(rec, req)
	return rec
}

// etagOf is the ETag of a 200 to target, failing the test when there is none.
func etagOf(t *testing.T, e *env, target string) string {
	t.Helper()
	rec := e.get(t, target)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status = %d, body %s", target, rec.Code, rec.Body.String())
	}
	tag := rec.Header().Get("ETag")
	if tag == "" {
		t.Fatalf("%s: no ETag", target)
	}
	return tag
}

// TestScanETagIsWeakAndStable pins issue #51 item 1: every 200 carries a weak
// ETag, and two requests for the same scan and options get the same one.
func TestScanETagIsWeakAndStable(t *testing.T) {
	for _, target := range []string{
		"/v1/scan/ATX",
		"/v1/scan/ATX?format=geojson",
		"/v1/scan/ATX?encoding=base64",
		"/v1/scan/ATX?source=l3",
	} {
		t.Run(target, func(t *testing.T) {
			e := newEnv(t)
			a, b := etagOf(t, e, target), etagOf(t, e, target)
			if a != b {
				t.Errorf("ETag changed between two requests: %q, %q", a, b)
			}
			if !strings.HasPrefix(a, `W/"`) || !strings.HasSuffix(a, `"`) {
				t.Errorf("ETag = %q, want a weak entity tag W/\"…\"", a)
			}
		})
	}
}

// TestScanETagDiffersByRepresentation pins that encoding, the options and the
// service version each change the tag.
func TestScanETagDiffersByRepresentation(t *testing.T) {
	e := newEnv(t)
	base := etagOf(t, e, "/v1/scan/ATX")
	for _, target := range []string{
		"/v1/scan/ATX?encoding=base64",
		"/v1/scan/ATX?width=800",
		"/v1/scan/ATX?range_km=100",
		"/v1/scan/ATX?format=geojson",
		"/v1/scan/ATX?require=volume",
	} {
		if got := etagOf(t, e, target); got == base {
			t.Errorf("%s: ETag %q equals the default request's", target, got)
		}
	}
	other := newEnv(t, func(c *envCfg) { c.version = "other" })
	if got := etagOf(t, other, "/v1/scan/ATX"); got == base {
		t.Errorf("another service version gave the same ETag %q", got)
	}
	// The same release under another render configuration draws other bytes.
	restyled := newEnv(t, func(c *envCfg) {
		c.mods = append(c.mods, func(cfg *config.Config) { cfg.Style.VMax += 5 })
	})
	if got := etagOf(t, restyled, "/v1/scan/ATX"); got == base {
		t.Errorf("another render configuration gave the same ETag %q", got)
	}
}

// TestScanETagIgnoresUnknownParams pins that an unknown query parameter
// changes neither the tag nor the body.
func TestScanETagIgnoresUnknownParams(t *testing.T) {
	e := newEnv(t)
	plain, extra := e.get(t, "/v1/scan/ATX"), e.get(t, "/v1/scan/ATX?x=1")
	if plain.Header().Get("ETag") != extra.Header().Get("ETag") {
		t.Errorf("ETag %q with ?x=1, %q without", extra.Header().Get("ETag"), plain.Header().Get("ETag"))
	}
	if plain.Body.String() != extra.Body.String() {
		t.Error("?x=1 changed the body")
	}
}

// want304 checks a 304: no body, the given ETag, and none of the
// representation's own header fields (RFC 9110 §15.4.5).
func want304(t *testing.T, rec *httptest.ResponseRecorder, tag string) {
	t.Helper()
	if rec.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304; body %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Errorf("304 has a %d-byte body", rec.Body.Len())
	}
	if got := rec.Header().Get("ETag"); got != tag {
		t.Errorf("ETag = %q, want %q", got, tag)
	}
	for _, h := range []string{"Content-Type", "X-Radar-Metadata"} {
		if v := rec.Header().Get(h); v != "" {
			t.Errorf("304 carries %s: %q", h, v)
		}
	}
}

// TestScanIfNoneMatchAnswers304WithoutRendering pins that a matching tag is
// answered from the resolved scan alone: a fresh service that never rendered
// the scan answers 304 without downloading or rendering it.
func TestScanIfNoneMatchAnswers304WithoutRendering(t *testing.T) {
	// An hour after the scan, at= takes the archive leg (serveCandidate).
	late := func(c *envCfg) { c.age = time.Hour }
	for _, tc := range []struct {
		target string
		mods   []func(*envCfg)
	}{
		{target: "/v1/scan/ATX"},
		{target: "/v1/scan/ATX?format=geojson"},
		{target: "/v1/scan/ATX?encoding=base64"},
		{target: "/v1/scan/ATX?require=volume"},
		{target: "/v1/scan/ATX?at=2026-09-18T14:32:07Z"},
		{target: "/v1/scan/ATX?at=2026-09-18T14:32:07Z&require=volume", mods: []func(*envCfg){late}},
	} {
		target := tc.target
		t.Run(target, func(t *testing.T) {
			tag := etagOf(t, newEnv(t, tc.mods...), target)
			e := newEnv(t, tc.mods...)
			if len(tc.mods) > 0 {
				defer func() {
					if n := e.l2.newestInCalls.Load(); n != 1 {
						t.Errorf("NewestIn calls = %d, want 1: the archive leg was not taken", n)
					}
				}()
			}
			want304(t, e.getWith(t, target, map[string]string{"If-None-Match": tag}), tag)
			if n := e.l2.download.Load(); n != 0 {
				t.Errorf("downloads = %d, want 0", n)
			}
			if n := e.png.calls.Load() + e.geo.calls.Load(); n != 0 {
				t.Errorf("renders = %d, want 0", n)
			}
		})
	}
}

// TestScanIfNoneMatchComparison pins the weak comparison of RFC 9110
// §8.8.3.2: W/ is ignored, any tag in a list may match, and * matches any
// current representation.
func TestScanIfNoneMatchComparison(t *testing.T) {
	tag := etagOf(t, newEnv(t), "/v1/scan/ATX")
	for name, inm := range map[string]string{
		"strong form": strings.TrimPrefix(tag, "W/"),
		"in a list":   `"nope", ` + tag + `, W/"other"`,
		"star":        "*",
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			want304(t, e.getWith(t, "/v1/scan/ATX", map[string]string{"If-None-Match": inm}), tag)
			if n := e.png.calls.Load(); n != 0 {
				t.Errorf("renders = %d, want 0", n)
			}
		})
	}
}

// TestScanStaleTagGetsFull200 pins that a tag that does not match is a full
// response with the current tag.
func TestScanStaleTagGetsFull200(t *testing.T) {
	e := newEnv(t)
	tag := etagOf(t, e, "/v1/scan/ATX")
	rec := e.getWith(t, "/v1/scan/ATX", map[string]string{"If-None-Match": `W/"stale"`})
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("status = %d with %d bytes, want a full 200", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("ETag"); got != tag {
		t.Errorf("ETag = %q, want %q", got, tag)
	}
	if rec.Header().Get("X-Radar-Metadata") == "" {
		t.Error("full 200 lost X-Radar-Metadata")
	}
}
