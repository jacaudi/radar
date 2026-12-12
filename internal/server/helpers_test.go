package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/cache"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/metrics"
	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/queue"
	"github.com/jacaudi/radar/internal/render/geojson"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

var when = time.Date(2026, 9, 18, 14, 32, 7, 0, time.UTC)

const (
	testProduct = "base_reflectivity"
	testVersion = "test"
)

// fakeFetcher is a pipeline.Fetcher over a one-ray sweep, with call counters.
type fakeFetcher struct {
	source   string
	products []string

	latest, download, newestInCalls atomic.Int32

	mu         sync.Mutex
	none       bool
	newer      time.Time // when set, a second volume vol-2 started then: Latest returns it, History lists both
	incomplete bool      // vol-1 and its decode are not complete
	newerOpen  bool      // vol-2 is listed incomplete
	archive    bool      // NewestIn returns archive refs
	elevation  float64
	vcp        int
	scanTime   time.Time
	product    string // decoded product when it differs from the requested one
	lastLatest string
}

func newFetcher(source string, products ...string) *fakeFetcher {
	return &fakeFetcher{source: source, products: products, elevation: 0.48, vcp: 35, scanTime: when}
}

func (f *fakeFetcher) set(fn func(*fakeFetcher)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeFetcher) lastProduct() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastLatest
}

func (f *fakeFetcher) Latest(_ context.Context, site sites.Site, product string) (*scan.Ref, error) {
	f.latest.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastLatest = product
	return f.latestRef(site, product), nil
}

// latestRef is the ref Latest returns, nil for a quiet radar. f.mu is held.
func (f *fakeFetcher) latestRef(site sites.Site, product string) *scan.Ref {
	refs := f.refs(site, product)
	if len(refs) == 0 {
		return nil
	}
	return &refs[len(refs)-1]
}

// refs are the volumes the fake holds, oldest first: vol-1 at when, and vol-2
// when newer is set. f.mu is held.
func (f *fakeFetcher) refs(site sites.Site, product string) []scan.Ref {
	if f.none {
		return nil
	}
	refs := []scan.Ref{{
		Source: f.source, Site: site, Product: product, RequestedProduct: product,
		Identity: "vol-1", ScanTime: when, UploadedAt: when, Complete: !f.incomplete, Locator: []string{"k"},
	}}
	if !f.newer.IsZero() {
		refs = append(refs, scan.Ref{
			Source: f.source, Site: site, Product: product, RequestedProduct: product,
			Identity: "vol-2", ScanTime: f.newer, UploadedAt: f.newer, Complete: !f.newerOpen, Locator: []string{"k2"},
		})
	}
	return refs
}

// NewestIn returns the newest volume whose ScanTime lies in [from, to], else
// nil, Superseded when a volume after to exists. It counts the call but not as
// a Latest call.
func (f *fakeFetcher) NewestIn(_ context.Context, site sites.Site, product string, from, to time.Time) (*scan.Ref, error) {
	f.newestInCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	refs := f.refs(site, product)
	for i := range slices.Backward(refs) {
		if ref := refs[i]; !ref.ScanTime.Before(from) && !ref.ScanTime.After(to) {
			if f.archive { // an archive ref's completeness is known only once decoded
				ref.Archive, ref.Complete = true, false
			}
			ref.Superseded = refs[len(refs)-1].ScanTime.After(to)
			return &ref, nil
		}
	}
	return nil, nil //nolint:nilnil // none in the window is a nil ref, as in the real sources
}

// History lists every volume, oldest first, or nothing for a quiet radar. It
// counts as a Latest call.
func (f *fakeFetcher) History(_ context.Context, site sites.Site, product string, _ int) ([]scan.Ref, error) {
	f.latest.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refs(site, product), nil
}

func (f *fakeFetcher) Download(context.Context, scan.Ref) ([]byte, error) {
	f.download.Add(1)
	return []byte("raw"), nil
}

// Decode returns the smallest sweep ClipToRange can work on: one ray, gates at
// 50, 150 and 250 km, every gate a finite 40 dBZ.
func (f *fakeFetcher) Decode(_ context.Context, _ []byte, ref scan.Ref) (*scan.DecodedScan, error) {
	f.mu.Lock()
	elevation, product, vcp, st, complete := f.elevation, f.product, f.vcp, f.scanTime, !f.incomplete || ref.Identity != "vol-1"
	f.mu.Unlock()
	product = cmp.Or(product, ref.Product)
	d := &scan.DecodedScan{
		Site: ref.Site, Source: f.source, Product: product, RequestedProduct: ref.RequestedProduct,
		ScanTime: st, UploadedAt: ref.UploadedAt, ElevationDeg: elevation, Tilt: max(ref.Tilt, 1), VCP: vcp, Complete: complete,
		RadarLat: ref.Site.Lat, RadarLon: ref.Site.Lon,
		FirstGateM: 50000, GateSpacingM: 100000, NGates: 3,
		Azimuth: []float64{0}, Elevation: []float64{elevation},
		REF: []float32{40, 40, 40},
	}
	return d, nil
}

// fakeRenderer records the options that reached it and can block, fail or
// panic.
type fakeRenderer struct {
	name, media string
	view, min   bool

	calls atomic.Int32

	mu      sync.Mutex
	payload []byte
	opts    scan.RenderOptions
	err     error
	bbox    []float64
	panicv  any
	block   func() // runs inside Render, before it returns
}

func newPNG() *fakeRenderer {
	return &fakeRenderer{name: "png", media: "image/png", view: true, payload: []byte("\x89PNG\r\n\x1a\nDATA"), bbox: []float64{-1, -1, 1, 1}}
}

func newGeoJSON() *fakeRenderer {
	return &fakeRenderer{name: "geojson", media: "application/geo+json", min: true,
		payload: []byte(`{"type":"FeatureCollection","features":[]}`), bbox: []float64{-1, -1, 1, 1}}
}

func (r *fakeRenderer) Name() string             { return r.name }
func (r *fakeRenderer) MediaType() string        { return r.media }
func (r *fakeRenderer) AcceptsViewOptions() bool { return r.view }
func (r *fakeRenderer) AcceptsMinDBZ() bool      { return r.min }

func (r *fakeRenderer) Render(_ context.Context, _ *scan.DecodedScan, _ []bool, opts scan.RenderOptions) ([]byte, []float64, error) {
	r.calls.Add(1)
	r.mu.Lock()
	block, pv, err, payload, bbox := r.block, r.panicv, r.err, slices.Clone(r.payload), slices.Clone(r.bbox)
	r.opts = opts
	r.mu.Unlock()
	if block != nil {
		block()
	}
	if pv != nil {
		panic(pv)
	}
	if err != nil {
		return nil, nil, err
	}
	return payload, bbox, nil
}

func (r *fakeRenderer) set(fn func(*fakeRenderer)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(r)
}

func (r *fakeRenderer) seen() scan.RenderOptions {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.opts
}

// hookLog records what the access hook saw.
type hookLog struct {
	mu   sync.Mutex
	recs []AccessRecord
}

func (h *hookLog) hook(_ context.Context, rec AccessRecord) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, rec)
}

func (h *hookLog) all() []AccessRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.recs)
}

// errsOf is the causes the access hook carried: one per request the service
// failed (an internal outcome or a recovered panic).
func errsOf(e *env) []error {
	var errs []error
	for _, r := range e.hook.all() {
		if r.Cause != nil {
			errs = append(errs, r.Cause)
		}
	}
	return errs
}

// only is the single record the access hook saw, failing the test unless
// there was exactly one.
func only(t *testing.T, e *env) AccessRecord {
	t.Helper()
	recs := e.hook.all()
	if len(recs) != 1 {
		t.Fatalf("access hook calls = %d, want 1: %+v", len(recs), recs)
	}
	return recs[0]
}

// envCfg is what newEnv wires; tests change it before the server is built.
type envCfg struct {
	workers, depth int
	queueTimeout   time.Duration
	age            time.Duration // pipeline clock minus the upload time
	version        string
	ready          http.Handler
	opts           []Option
	mods           []func(*config.Config)
	realGeoJSON    bool // serve format=geojson with the real renderer, not the fake
	pipelineOpts   []pipeline.Option
}

// env is a server over a real pipeline with fake sources and renderers.
type env struct {
	h       http.Handler
	l2, l3  *fakeFetcher
	png     *fakeRenderer
	geo     *fakeRenderer
	metrics http.Handler
	hook    *hookLog
}

func newEnv(t *testing.T, mods ...func(*envCfg)) *env {
	t.Helper()
	ec := &envCfg{workers: 2, depth: 4, queueTimeout: 10 * time.Second, age: 10 * time.Second, version: testVersion}
	for _, m := range mods {
		m(ec)
	}
	cfg, err := config.FromValues(func(string) (string, bool) { return "", false }, 2)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	cfg.DiscoveryTTL = 0
	cfg.Style.DespeckleSize = 1
	for _, m := range ec.mods {
		m(&cfg)
	}
	c, err := cache.New(10_000, 10)
	if err != nil {
		t.Fatal(err)
	}
	q, err := queue.New(ec.workers, ec.depth, ec.queueTimeout)
	if err != nil {
		t.Fatal(err)
	}
	m, mh, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	e := &env{
		l2: newFetcher("l2", testProduct), l3: newFetcher("l3", "N0B", "N0Q"),
		png: newPNG(), geo: newGeoJSON(), metrics: mh, hook: &hookLog{},
	}
	renderers := map[string]pipeline.Renderer{"png": e.png, "geojson": e.geo}
	if ec.realGeoJSON {
		var levels []float64
		for _, v := range cfg.DBZLevelValues() {
			levels = append(levels, float64(v))
		}
		renderers["geojson"] = geojson.New(levels, cfg.GeoJSONDecimate, cfg.Style.VMin, cfg.Style.VMax)
	}
	p := pipeline.New(t.Context(), cfg, ec.version,
		map[string]pipeline.Source{
			"l2": {Products: []string{testProduct}, DefaultProduct: testProduct, Fetcher: e.l2},
			"l3": {Products: []string{"N0B", "N0Q"}, DefaultProduct: "N0B", Fetcher: e.l3},
		},
		renderers,
		c, q, m, append([]pipeline.Option{pipeline.WithClock(func() time.Time { return when.Add(ec.age) })}, ec.pipelineOpts...)...)
	opts := append([]Option{WithAccessHook(e.hook.hook)}, ec.opts...)
	e.h = New(p, ec.ready, m, ec.version, opts...)
	return e
}

// do serves one request and returns the recorded response.
func do(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody))
	return rec
}

func (e *env) get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, e.h, http.MethodGet, target)
}

// scrape returns the Prometheus exposition.
func (e *env) scrape(t *testing.T) string {
	t.Helper()
	rec := do(t, e.metrics, http.MethodGet, "/metrics")
	b, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// errBody decodes the six-code envelope.
type errBody struct {
	Error  string `json:"error"`
	Detail string `json:"detail"`
}

func hasLine(body string, parts ...string) bool {
	for line := range strings.SplitSeq(body, "\n") {
		if !strings.HasPrefix(line, "#") && containsAll(line, parts) {
			return true
		}
	}
	return false
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// orderedKeys returns the top-level member names of a JSON object in order.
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
		keys = append(keys, tok.(string)) //nolint:forcetypeassert // an object's member names are strings
		if err := dec.Decode(new(any)); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

// assertJSONEqual compares two JSON documents by value, numbers as numbers.
func assertJSONEqual(t *testing.T, what string, got, want []byte) {
	t.Helper()
	norm := func(raw []byte) string {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		b, err := json.Marshal(v) // map keys are sorted
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if g, w := norm(got), norm(want); g != w {
		t.Errorf("%s = %s, want %s", what, g, w)
	}
}

func readFixture(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return b, nil
}
