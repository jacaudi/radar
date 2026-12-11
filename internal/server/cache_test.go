package server

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/scan"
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

// TestScanErrorsAreNoStore pins issue #51 item 2: every 4xx and 5xx from
// /v1/scan says Cache-Control: no-store, whoever wrote it (the handler, Huma's
// validation or the router), and queue_full keeps its Retry-After.
func TestScanErrorsAreNoStore(t *testing.T) {
	for _, tc := range []struct {
		name, method, target string
		status               int
		setup                func(*env)
	}{
		{name: "unknown_site", method: http.MethodGet, target: "/v1/scan/ZZZ", status: 400},
		{name: "validation", method: http.MethodGet, target: "/v1/scan/ATX?width=abc", status: 400},
		{name: "unsupported", method: http.MethodGet, target: "/v1/scan/ATX?format=tiff", status: 400},
		{name: "no_recent_scan", method: http.MethodGet, target: "/v1/scan/ATX", status: 404,
			setup: func(e *env) { e.l2.set(func(f *fakeFetcher) { f.none = true }) }},
		{name: "router 405", method: http.MethodPost, target: "/v1/scan/ATX", status: 405},
		{name: "decode_failed", method: http.MethodGet, target: "/v1/scan/ATX", status: 502,
			setup: func(e *env) {
				e.png.set(func(r *fakeRenderer) { r.err = &scan.Error{Code: scan.DecodeFailed, Detail: "d"} })
			}},
		{name: "queue_full", method: http.MethodGet, target: "/v1/scan/ATX", status: 503,
			setup: func(e *env) {
				e.png.set(func(r *fakeRenderer) { r.err = &scan.Error{Code: scan.QueueFull, Detail: "d"} })
			}},
		{name: "internal", method: http.MethodGet, target: "/v1/scan/ATX", status: 500,
			setup: func(e *env) { e.png.set(func(r *fakeRenderer) { r.panicv = "boom" }) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if tc.setup != nil {
				tc.setup(e)
			}
			rec := do(t, e.h, tc.method, tc.target)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if got := rec.Header().Get("ETag"); got != "" {
				t.Errorf("an error carries ETag %q", got)
			}
			if tc.status == 503 && rec.Header().Get("Retry-After") != "2" {
				t.Errorf("Retry-After = %q, want 2", rec.Header().Get("Retry-After"))
			}
		})
	}
}

// TestNonScanResponsesKeepTheirCaching pins that no-store stays a /v1/scan
// rule: /health and the router's 404 for other paths are unchanged.
func TestNonScanResponsesKeepTheirCaching(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{"/health", "/nope"} {
		if got := e.get(t, target).Header().Get("Cache-Control"); got != "" {
			t.Errorf("%s: Cache-Control = %q, want none", target, got)
		}
	}
}

// TestScanHeadMatchesGet pins issue #51 item 2 (RFC 9110 §9.3.2): HEAD answers
// with the status and every header field GET does, and no body. It runs over
// a real listener, which is what drops a HEAD body.
func TestScanHeadMatchesGet(t *testing.T) {
	e := newEnv(t)
	// Bodies past net/http's 2 KiB buffer get no Content-Length unless the
	// handler sets one, and then HEAD could not tell the size.
	e.png.set(func(r *fakeRenderer) { r.payload = bytes.Repeat([]byte("p"), 9000) })
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	call := func(method, target string, header map[string]string) (status int, h http.Header, body []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+target, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range header {
			req.Header.Set(k, v)
		}
		// The transport would ask for gzip itself and hide Content-Encoding.
		req.Header.Set("Accept-Encoding", cmp.Or(header["Accept-Encoding"], "identity"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err = io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, body
	}
	for _, tc := range []struct {
		target string
		header map[string]string
	}{
		{target: "/v1/scan/ATX"},
		{target: "/v1/scan/ATX?format=geojson"},
		{target: "/v1/scan/ATX?format=geojson", header: map[string]string{"Accept-Encoding": "gzip"}},
		{target: "/v1/scan/ATX?encoding=base64"},
		{target: "/v1/scan/ZZZ"},
		{target: "/v1/scan/ATX", header: map[string]string{"If-None-Match": "*"}},
	} {
		t.Run(tc.target+fmt.Sprint(tc.header), func(t *testing.T) {
			getStatus, g, _ := call(http.MethodGet, tc.target, tc.header)
			headStatus, h, body := call(http.MethodHead, tc.target, tc.header)
			if headStatus != getStatus {
				t.Errorf("HEAD status %d, GET %d", headStatus, getStatus)
			}
			if len(body) != 0 {
				t.Errorf("HEAD has a %d-byte body", len(body))
			}
			for _, hdr := range []http.Header{g, h} {
				hdr.Del("Date")
			}
			if !maps.EqualFunc(g, h, slices.Equal) {
				t.Errorf("header fields differ\n GET  %v\n HEAD %v", g, h)
			}
			if getStatus == http.StatusOK && g.Get("Content-Length") == "" {
				t.Errorf("a 200 without Content-Length: %v", g)
			}
		})
	}
}

const (
	latestPolicy = "max-age=30, stale-while-revalidate=60, stale-if-error=300"
	pinnedPolicy = "max-age=86400, immutable"
	// atWhen pins the fake's vol-1, which started at when.
	atWhen = "/v1/scan/ATX?at=2026-09-18T14:32:07Z"
)

// archived is an hour after vol-1, so an at= request for it takes the archive
// leg, with vol-2 ten minutes after it: vol-1 is superseded.
func archived(c *envCfg) { c.age = time.Hour }

func superseded(e *env) { e.l2.set(func(f *fakeFetcher) { f.newer = when.Add(10 * time.Minute) }) }

// TestScanCacheControl pins issue #51 item 3: a latest 200 and its 304 carry
// the short policy; an at= 200 whose scan is complete and superseded carries
// the pinned one; a partial scan, the newest volume and a scan the live edge
// served carry the short policy.
func TestScanCacheControl(t *testing.T) {
	for _, tc := range []struct {
		name, target, want string
		mods               []func(*envCfg)
		setup              func(*env)
	}{
		{name: "latest", target: "/v1/scan/ATX", want: latestPolicy},
		{name: "latest geojson base64", target: "/v1/scan/ATX?format=geojson&encoding=base64", want: latestPolicy},
		{name: "at, complete and superseded", target: atWhen, want: pinnedPolicy,
			mods: []func(*envCfg){archived}, setup: superseded},
		{name: "at, archive object, complete and superseded", target: atWhen, want: pinnedPolicy,
			mods: []func(*envCfg){archived}, setup: func(e *env) {
				superseded(e)
				e.l2.set(func(f *fakeFetcher) { f.archive = true })
			}},
		{name: "at, partial", target: atWhen, want: latestPolicy,
			mods: []func(*envCfg){archived}, setup: func(e *env) {
				superseded(e)
				e.l2.set(func(f *fakeFetcher) { f.incomplete = true })
			}},
		{name: "at, archive object decoded partial", target: atWhen, want: latestPolicy,
			mods: []func(*envCfg){archived}, setup: func(e *env) {
				superseded(e)
				e.l2.set(func(f *fakeFetcher) { f.archive, f.incomplete = true, true })
			}},
		{name: "at, newest volume, archive leg", target: atWhen, want: latestPolicy,
			mods: []func(*envCfg){archived}},
		{name: "at, newest volume, live edge", target: atWhen, want: latestPolicy},
		// Twenty minutes after vol-1, an at five minutes after it is served
		// the volume before vol-2 by the live edge, from its chunk set: inside
		// the live window the answer can still move (at= design §4.3).
		{name: "at, superseded, live edge", target: "/v1/scan/ATX?at=2026-09-18T14:37:07Z", want: latestPolicy,
			mods: []func(*envCfg){func(c *envCfg) { c.age = 20 * time.Minute }}, setup: superseded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.mods...)
			if tc.setup != nil {
				tc.setup(e)
			}
			rec := e.get(t, tc.target)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.want {
				t.Errorf("200 Cache-Control = %q, want %q", got, tc.want)
			}
			tag := rec.Header().Get("ETag")
			// The 304 to a fresh service, that has nothing cached, says the same.
			fresh := newEnv(t, tc.mods...)
			if tc.setup != nil {
				tc.setup(fresh)
			}
			nm := fresh.getWith(t, tc.target, map[string]string{"If-None-Match": tag})
			want304(t, nm, tag)
			if got := nm.Header().Get("Cache-Control"); got != tc.want {
				t.Errorf("304 Cache-Control = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestScanArchiveMissRendersBeforeItsVerdict pins the one 304 that renders: an
// archive object's completeness is in the file, and the pinned policy needs
// it, so a match on an archive scan nothing has cached is rendered first. The
// next match is answered from the cache.
func TestScanArchiveMissRendersBeforeItsVerdict(t *testing.T) {
	setup := func(e *env) {
		superseded(e)
		e.l2.set(func(f *fakeFetcher) { f.archive = true })
	}
	first := newEnv(t, archived)
	setup(first)
	tag := etagOf(t, first, atWhen)
	e := newEnv(t, archived)
	setup(e)
	for i := range 2 {
		rec := e.getWith(t, atWhen, map[string]string{"If-None-Match": tag})
		want304(t, rec, tag)
		if got := rec.Header().Get("Cache-Control"); got != pinnedPolicy {
			t.Errorf("request %d: Cache-Control = %q", i, got)
		}
	}
	if n := e.png.calls.Load(); n != 1 {
		t.Errorf("renders = %d, want 1", n)
	}
}

// gunzip decodes a gzip body, failing the test on a bad stream.
func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func realGeo(c *envCfg) { c.realGeoJSON = true }

const geoTarget = "/v1/scan/ATX?format=geojson"

// TestGeoJSONGzip pins issue #51 item 4: a GeoJSON request that accepts gzip
// gets it, the decoded body is byte-identical to the uncompressed one, and
// both carry Vary: Accept-Encoding.
func TestGeoJSONGzip(t *testing.T) {
	e := newEnv(t, realGeo)
	plain := e.get(t, geoTarget)
	gz := e.getWith(t, geoTarget, map[string]string{"Accept-Encoding": "gzip"})
	if plain.Code != http.StatusOK || gz.Code != http.StatusOK {
		t.Fatalf("status = %d, %d", plain.Code, gz.Code)
	}
	if got := gz.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := plain.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("uncompressed Content-Encoding = %q", got)
	}
	if !bytes.Equal(gunzip(t, gz.Body.Bytes()), plain.Body.Bytes()) {
		t.Error("the decoded gzip body differs from the uncompressed body")
	}
	if !bytes.Contains(plain.Body.Bytes(), []byte(`"FeatureCollection"`)) {
		t.Errorf("uncompressed body is not GeoJSON: %.80s", plain.Body.String())
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{"plain": plain, "gzip": gz} {
		if got := rec.Header().Get("Vary"); got != "Accept-Encoding" {
			t.Errorf("%s: Vary = %q, want Accept-Encoding", name, got)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/geo+json" {
			t.Errorf("%s: Content-Type = %q", name, got)
		}
	}
}

// TestGeoJSONETagPerEncoding pins that each content coding has its own tag,
// the gzip one suffixed inside the quotes (RFC 9110 §8.8.1, §8.8.3.3), and
// that each tag is answered 304 for its own coding, with Vary, without
// rendering. A tag of the other coding is a full response.
func TestGeoJSONETagPerEncoding(t *testing.T) {
	e := newEnv(t)
	gzHeader := map[string]string{"Accept-Encoding": "gzip"}
	plainTag := etagOf(t, e, geoTarget)
	gz := e.getWith(t, geoTarget, gzHeader)
	gzTag := gz.Header().Get("ETag")
	if want := strings.TrimSuffix(plainTag, `"`) + `-gzip"`; gzTag != want {
		t.Fatalf("gzip ETag = %q, want %q", gzTag, want)
	}
	for _, tc := range []struct {
		name, inm string
		header    map[string]string
		want      int
	}{
		{name: "gzip tag, gzip request", inm: gzTag, header: gzHeader, want: http.StatusNotModified},
		{name: "plain tag, plain request", inm: plainTag, want: http.StatusNotModified},
		{name: "plain tag, gzip request", inm: plainTag, header: gzHeader, want: http.StatusOK},
		{name: "gzip tag, plain request", inm: gzTag, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh := newEnv(t)
			h := map[string]string{"If-None-Match": tc.inm}
			maps.Copy(h, tc.header)
			rec := fresh.getWith(t, geoTarget, h)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if got := rec.Header().Get("Vary"); got != "Accept-Encoding" {
				t.Errorf("Vary = %q, want Accept-Encoding", got)
			}
			if tc.want == http.StatusNotModified {
				want304(t, rec, tc.inm)
				if n := fresh.geo.calls.Load(); n != 0 {
					t.Errorf("renders = %d, want 0", n)
				}
			}
		})
	}
}

// TestUncompressedRepresentations pins that PNG and base64 are never
// compressed and carry no Vary, and that GeoJSON stays uncompressed unless
// Accept-Encoding lets gzip through (RFC 9110 §12.5.3).
func TestUncompressedRepresentations(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{"/v1/scan/ATX", "/v1/scan/ATX?encoding=base64", "/v1/scan/ATX?format=geojson&encoding=base64"} {
		rec := e.getWith(t, target, map[string]string{"Accept-Encoding": "gzip"})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", target, rec.Code)
		}
		for _, h := range []string{"Content-Encoding", "Vary"} {
			if got := rec.Header().Get(h); got != "" {
				t.Errorf("%s: %s = %q, want none", target, h, got)
			}
		}
	}
	for ae, want := range map[string]string{
		"":                     "",
		"identity":             "",
		"gzip;q=0":             "",
		"gzip;q=0, identity":   "",
		"*;q=0":                "",
		"br":                   "",
		"gzip;q=nope":          "",
		"gzip;q=-1, *":         "",
		"gzip":                 "gzip",
		"GZip;Q=0.5":           "gzip",
		"br, gzip;q=0.5":       "gzip",
		"*":                    "gzip",
		"deflate, x-gzip;q=.1": "gzip",
	} {
		h := map[string]string{}
		if ae != "" {
			h["Accept-Encoding"] = ae
		}
		rec := e.getWith(t, geoTarget, h)
		if got := rec.Header().Get("Content-Encoding"); got != want {
			t.Errorf("Accept-Encoding %q: Content-Encoding = %q, want %q", ae, got, want)
		}
	}
}

// TestGeoJSONErrorsAreNotCompressed pins that only a 200 is compressed: the
// error envelope stays plain JSON.
func TestGeoJSONErrorsAreNotCompressed(t *testing.T) {
	e := newEnv(t)
	e.l2.set(func(f *fakeFetcher) { f.none = true })
	rec := e.getWith(t, geoTarget, map[string]string{"Accept-Encoding": "gzip"})
	wantEnvelope(t, rec, http.StatusNotFound, "no_recent_scan")
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("Content-Encoding = %q", got)
	}
}

// TestScanCORS pins issue #51 item 5: every /v1/scan response, whatever its
// format, encoding or status, lets a page on another origin read it and its
// X-Radar-Metadata and ETag, with one Access-Control-Allow-Origin: * and no
// Vary: Origin.
func TestScanCORS(t *testing.T) {
	tag := etagOf(t, newEnv(t), "/v1/scan/ATX")
	for _, tc := range []struct {
		name, method, target string
		header               map[string]string
		status               int
		setup                func(*env)
	}{
		{name: "png", target: "/v1/scan/ATX", status: 200},
		{name: "geojson", target: geoTarget, status: 200},
		{name: "geojson gzip", target: geoTarget, header: map[string]string{"Accept-Encoding": "gzip"}, status: 200},
		{name: "base64", target: "/v1/scan/ATX?encoding=base64", status: 200},
		{name: "304", target: "/v1/scan/ATX", header: map[string]string{"If-None-Match": tag}, status: 304},
		{name: "400", target: "/v1/scan/ZZZ", status: 400},
		{name: "404", target: "/v1/scan/ATX", status: 404,
			setup: func(e *env) { e.l2.set(func(f *fakeFetcher) { f.none = true }) }},
		{name: "405", method: http.MethodPost, target: "/v1/scan/ATX", status: 405},
		{name: "500", target: "/v1/scan/ATX", status: 500,
			setup: func(e *env) { e.png.set(func(r *fakeRenderer) { r.panicv = "boom" }) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if tc.setup != nil {
				tc.setup(e)
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), cmp.Or(tc.method, http.MethodGet), tc.target, http.NoBody)
			req.Header.Set("Origin", "https://maps.example.org")
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			e.h.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			h := rec.Header()
			if got := h.Values("Access-Control-Allow-Origin"); !slices.Equal(got, []string{"*"}) {
				t.Errorf("Access-Control-Allow-Origin = %q, want exactly *", got)
			}
			if got := h.Values("Access-Control-Expose-Headers"); !slices.Equal(got, []string{"X-Radar-Metadata, ETag"}) {
				t.Errorf("Access-Control-Expose-Headers = %q", got)
			}
			for _, v := range h.Values("Vary") {
				if strings.Contains(strings.ToLower(v), "origin") {
					t.Errorf("Vary = %q names Origin", v)
				}
			}
		})
	}
}

// TestNonScanResponsesHaveNoCORS pins that CORS stays a /v1/scan rule.
func TestNonScanResponsesHaveNoCORS(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{"/health", "/nope", "/openapi.json"} {
		if got := e.get(t, target).Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("%s: Access-Control-Allow-Origin = %q", target, got)
		}
	}
}

// TestScanCacheContractInOpenAPI pins issue #51 item 6 (Zalando rule 227):
// the OpenAPI document declares, with a description each, the caching and
// CORS headers of the 200 and the 304, the 304 itself, no-store on errors,
// and the policies in the operation's description.
func TestScanCacheContractInOpenAPI(t *testing.T) {
	type header struct {
		Description string `json:"description"`
	}
	type response struct {
		Description string            `json:"description"`
		Headers     map[string]header `json:"headers"`
		Content     map[string]struct {
			Schema struct {
				Ref string `json:"$ref"`
			} `json:"schema"`
		} `json:"content"`
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Description string              `json:"description"`
			Responses   map[string]response `json:"responses"`
			Parameters  []struct {
				Name string `json:"name"`
				In   string `json:"in"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	e := newEnv(t)
	if err := json.Unmarshal(e.get(t, "/openapi.json").Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	op := spec.Paths["/v1/scan/{site}"]["get"]
	cors := []string{"Access-Control-Allow-Origin", "Access-Control-Expose-Headers"}
	for status, names := range map[string][]string{
		"200": append([]string{"ETag", "Cache-Control", "Vary", "Content-Encoding", "X-Radar-Metadata"}, cors...),
		"304": append([]string{"ETag", "Cache-Control", "Vary"}, cors...),
	} {
		r, ok := op.Responses[status]
		if !ok {
			t.Errorf("no %s response", status)
			continue
		}
		for _, n := range names {
			if h, ok := r.Headers[n]; !ok || h.Description == "" {
				t.Errorf("%s: header %s missing or undescribed", status, n)
			}
		}
	}
	// Every status of the six error codes is declared with the envelope.
	for _, code := range scan.ErrorCodes() {
		status := strconv.Itoa(code.Status())
		errResp, ok := op.Responses[status]
		if !ok {
			t.Errorf("no %s response for %s", status, code)
			continue
		}
		if !strings.Contains(errResp.Description, "no-store") {
			t.Errorf("%s: description %q does not say no-store", status, errResp.Description)
		}
		if ref := errResp.Content["application/json"].Schema.Ref; !strings.HasSuffix(ref, "/ApiError") {
			t.Errorf("%s: schema = %q, want the ApiError envelope", status, ref)
		}
		for _, n := range cors {
			if h, ok := errResp.Headers[n]; !ok || h.Description == "" {
				t.Errorf("%s: header %s missing or undescribed", status, n)
			}
		}
	}
	for _, want := range []string{"max-age=30", "immutable", "If-None-Match", "Accept-Encoding", "data_age_seconds"} {
		if !strings.Contains(op.Description, want) {
			t.Errorf("operation description does not mention %s", want)
		}
	}
	if !slices.ContainsFunc(op.Parameters, func(p struct {
		Name string `json:"name"`
		In   string `json:"in"`
	}) bool {
		return p.Name == "If-None-Match" && p.In == "header"
	}) {
		t.Error("no If-None-Match header parameter")
	}
}

// TestScanIfNoneMatchStarOnlyMatchesA200 pins RFC 9110 §13.2.1: * matches any
// current representation, so it is judged on the answer the request would
// get. A request that would fail is the failure, not a 304; one that would
// succeed is a 304 with that answer's tag.
func TestScanIfNoneMatchStarOnlyMatchesA200(t *testing.T) {
	star := map[string]string{"If-None-Match": "*"}
	e := newEnv(t)
	tag := etagOf(t, e, "/v1/scan/ATX")
	want304(t, e.getWith(t, "/v1/scan/ATX", star), tag)

	// The fake's one-ray sweep never spans 360°: require=sweep is a 404.
	e = newEnv(t)
	wantEnvelope(t, e.getWith(t, "/v1/scan/ATX?require=sweep", star), http.StatusNotFound, "no_recent_scan")
	e.l2.set(func(f *fakeFetcher) { f.none = true })
	wantEnvelope(t, e.getWith(t, "/v1/scan/ATX", star), http.StatusNotFound, "no_recent_scan")
}

// TestScanRequireLadder304 pins the require ladder's short-circuit: a tag of
// the rung that met require is a 304 without rendering it, and the tag of the
// same payload served without require is no match, since that payload never
// met require.
func TestScanRequireLadder304(t *testing.T) {
	// vol-2 is the newest and still open, so require=volume steps back to
	// vol-1 through the History listing (rung 3).
	ladder := func(e *env) {
		superseded(e)
		e.l2.set(func(f *fakeFetcher) { f.newerOpen = true })
	}
	const target = "/v1/scan/ATX?require=volume"
	first := newEnv(t)
	ladder(first)
	rec := first.get(t, target)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("X-Radar-Metadata"), `"complete":true`) {
		t.Fatalf("served %s, want the complete vol-1", rec.Header().Get("X-Radar-Metadata"))
	}
	tag := rec.Header().Get("ETag")

	e := newEnv(t)
	ladder(e)
	want304(t, e.getWith(t, target, map[string]string{"If-None-Match": tag}), tag)
	if n := e.png.calls.Load(); n != 0 {
		t.Errorf("renders = %d, want 0", n)
	}

	// The newest payload's tag without require is not a require=sweep tag:
	// rung 1 is that very payload, which never spans 360° in the fake, so
	// the answer is the 404, not a 304.
	e = newEnv(t)
	plainTag := etagOf(t, e, "/v1/scan/ATX")
	wantEnvelope(t, e.getWith(t, "/v1/scan/ATX?require=sweep", map[string]string{"If-None-Match": plainTag}),
		http.StatusNotFound, "no_recent_scan")
}

// TestScan304AccessRecord pins that a 304 is logged as one: its status, and
// what it confirmed when the payload was cached.
func TestScan304AccessRecord(t *testing.T) {
	e := newEnv(t)
	tag := etagOf(t, e, "/v1/scan/ATX")
	want304(t, e.getWith(t, "/v1/scan/ATX", map[string]string{"If-None-Match": tag}), tag)
	recs := e.hook.all()
	last := recs[len(recs)-1]
	if last.Status != http.StatusNotModified || last.Code != "" || last.Scan == nil || last.Scan.Served == nil {
		t.Fatalf("access record = %+v", last)
	}
	if last.Scan.Served.ScanTime.String() != "2026-09-18T14:32:07Z" {
		t.Errorf("served scan_time = %s", last.Scan.Served.ScanTime)
	}
}
