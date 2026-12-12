package pipeline

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/cache"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/metrics"
	"github.com/jacaudi/radar/internal/queue"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

var when = time.Date(2026, 9, 18, 14, 32, 7, 0, time.UTC)

const (
	testProduct = "base_reflectivity"
	testVersion = "test-1.2.3"
)

// fakeFetcher is a Fetcher with call counters and knobs for the scan it
// reports.
type fakeFetcher struct {
	source   string
	products []string

	latest, download, decode atomic.Int32

	mu          sync.Mutex
	identity    string
	locator     []string
	complete    bool
	none        bool
	fallback    string
	rays        int
	value       float32 // every decoded gate's value
	downloadErr error
	lastRef     scan.Ref
	onLatest    func()
	onLatestCtx func(context.Context)
	onDownload  func()

	history      []scan.Ref
	historyErr   error
	historyCalls atomic.Int32
	historyN     atomic.Int32 // the n of the latest History call
	onHistory    func()
	raysFor      func(scan.Ref) int
	decodeErrFor func(scan.Ref) error

	newestIn                 *scan.Ref
	newestInErr              error
	newestInCalls            atomic.Int32
	newestInFrom, newestInTo time.Time // the window of the latest NewestIn call
	onNewestIn               func()
	newestInFor              func(from, to time.Time) *scan.Ref // when set, the answer for each window, in place of newestIn
}

func newFetcher(source string, products ...string) *fakeFetcher {
	return &fakeFetcher{
		source: source, products: products, identity: "vol-1",
		locator: []string{"k"}, complete: true, rays: 1, value: 40,
	}
}

func (f *fakeFetcher) set(fn func(*fakeFetcher)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeFetcher) Latest(ctx context.Context, site sites.Site, product string) (*scan.Ref, error) {
	f.latest.Add(1)
	f.mu.Lock()
	hook, ctxHook := f.onLatest, f.onLatestCtx
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if ctxHook != nil {
		ctxHook(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if !slices.Contains(f.products, product) {
		return nil, &scan.Error{Code: scan.Unsupported, Detail: "no"}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.none {
		return nil, nil //nolint:nilnil // a quiet radar is a nil ref, as in the real sources
	}
	return &scan.Ref{
		Source: f.source, Site: site, Product: product, RequestedProduct: product,
		Identity: f.identity, ScanTime: when, UploadedAt: when, Complete: f.complete,
		Locator: slices.Clone(f.locator), Fallback: f.fallback,
	}, nil
}

// History returns the last n of history, oldest first, as the real sources do.
func (f *fakeFetcher) History(_ context.Context, site sites.Site, _ string, n int) ([]scan.Ref, error) {
	f.historyCalls.Add(1)
	f.historyN.Store(int32(n))
	f.mu.Lock()
	hook, err, all := f.onHistory, f.historyErr, f.history
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	out := slices.Clone(all[max(0, len(all)-n):])
	for i := range out {
		out[i].Site = site
		out[i].Locator = slices.Clone(out[i].Locator)
	}
	return out, nil
}

// NewestIn records the window it was asked for and returns a copy of newestIn
// (nil for none), whatever the window: a test sets the answer it wants, or
// sets newestInFor to answer per window.
func (f *fakeFetcher) NewestIn(_ context.Context, site sites.Site, _ string, from, to time.Time) (*scan.Ref, error) {
	f.newestInCalls.Add(1)
	f.mu.Lock()
	f.newestInFrom, f.newestInTo = from, to
	hook, err, ref := f.onNewestIn, f.newestInErr, f.newestIn
	if f.newestInFor != nil {
		ref = f.newestInFor(from, to)
	}
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil || ref == nil {
		return nil, err
	}
	out := *ref
	out.Site = site
	out.Locator = slices.Clone(ref.Locator)
	return &out, nil
}

func (f *fakeFetcher) Download(_ context.Context, ref scan.Ref) ([]byte, error) {
	f.download.Add(1)
	f.mu.Lock()
	f.lastRef = ref
	hook, err := f.onDownload, f.downloadErr
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	return []byte("raw"), nil
}

// Decode returns the smallest sweep ClipToRange can work on: rays rays, gates
// at 50, 150 and 250 km, every gate a finite value (40 dBZ unless set).
func (f *fakeFetcher) Decode(_ context.Context, _ []byte, ref scan.Ref) (*scan.DecodedScan, error) {
	f.decode.Add(1)
	f.mu.Lock()
	rays, raysFor, decodeErrFor, value := f.rays, f.raysFor, f.decodeErrFor, f.value
	f.mu.Unlock()
	if raysFor != nil {
		rays = raysFor(ref)
	}
	if decodeErrFor != nil {
		if err := decodeErrFor(ref); err != nil {
			return nil, err
		}
	}
	const gates = 3
	d := &scan.DecodedScan{
		Site: ref.Site, Source: f.source, Product: ref.Product, RequestedProduct: ref.RequestedProduct,
		ScanTime: ref.ScanTime, UploadedAt: ref.UploadedAt, ElevationDeg: 0.48, Tilt: max(ref.Tilt, 1), VCP: 35, Complete: ref.Complete,
		RadarLat: ref.Site.Lat, RadarLon: ref.Site.Lon,
		FirstGateM: 50000, GateSpacingM: 100000, NGates: gates,
		REF: make([]float32, rays*gates),
	}
	for i := range rays {
		d.Azimuth = append(d.Azimuth, float64(i)*360/float64(rays))
		d.Elevation = append(d.Elevation, 0.48)
	}
	for i := range d.REF {
		d.REF[i] = value
	}
	return d, nil
}

func (f *fakeFetcher) lastDownloaded() scan.Ref {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastRef
}

// fakeRenderer records what reached it.
type fakeRenderer struct {
	name, media string
	view, min   bool

	calls atomic.Int32

	onRender func()                   // set only while no render is running
	onDraw   func(scan.RenderOptions) // called with each render's options

	mu       sync.Mutex
	payload  []byte
	opts     scan.RenderOptions
	excluded []bool
	ref      []float32
	err      error
}

func newPNG() *fakeRenderer {
	return &fakeRenderer{name: "png", media: "image/png", view: true, payload: []byte("PNGDATA")}
}

func newGeoJSON() *fakeRenderer {
	return &fakeRenderer{name: "geojson", media: "application/geo+json", min: true, payload: []byte("{}")}
}

func (r *fakeRenderer) Name() string             { return r.name }
func (r *fakeRenderer) MediaType() string        { return r.media }
func (r *fakeRenderer) AcceptsViewOptions() bool { return r.view }
func (r *fakeRenderer) AcceptsMinDBZ() bool      { return r.min }

func (r *fakeRenderer) Render(_ context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error) {
	r.calls.Add(1)
	if r.onRender != nil {
		r.onRender()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.opts = opts
	if r.onDraw != nil {
		r.onDraw(opts)
	}
	r.excluded = slices.Clone(excluded)
	r.ref = slices.Clone(d.REF)
	if r.err != nil {
		return nil, nil, r.err
	}
	return slices.Clone(r.payload), []float64{-1, -1, 1, 1}, nil
}

func (r *fakeRenderer) setPayload(b []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.payload = b
}

func (r *fakeRenderer) seen() (scan.RenderOptions, []bool, []float32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.opts, slices.Clone(r.excluded), slices.Clone(r.ref)
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

type parts struct {
	p       *Pipeline
	l2      *fakeFetcher
	l3      *fakeFetcher
	gj      *fakeRenderer
	png     *fakeRenderer
	cache   *cache.Cache
	queue   *queue.Queue
	clock   *fakeClock
	metrics http.Handler
	cfg     config.Config
	hooked  *hookLog
}

type hookLog struct {
	mu   sync.Mutex
	rows [][3]string
}

func (h *hookLog) add(source, site, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rows = append(h.rows, [3]string{source, site, reason})
}

func (h *hookLog) all() [][3]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.rows)
}

func testConfig(t *testing.T, mods ...func(*config.Config)) config.Config {
	t.Helper()
	cfg, err := config.FromValues(func(string) (string, bool) { return "", false }, 2)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	cfg.DiscoveryTTL = 0
	cfg.Style.DespeckleSize = 1
	for _, m := range mods {
		m(&cfg)
	}
	return cfg
}

// newParts wires a pipeline with an l2 fake source, a png fake renderer, a
// geojson fake renderer and a controllable clock.
func newParts(t *testing.T, mods ...func(*config.Config)) *parts {
	t.Helper()
	return newPartsQ(t, 2, 4, mods...)
}

func newPartsQ(t *testing.T, workers, depth int, mods ...func(*config.Config)) *parts {
	t.Helper()
	cfg := testConfig(t, mods...)
	c, err := cache.New(10_000, 10)
	if err != nil {
		t.Fatal(err)
	}
	q, err := queue.New(workers, depth, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	m, h, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	l2 := newFetcher("l2", testProduct)
	l3 := newFetcher("l3", append([]string{"N0Q"}, l3Tilts...)...)
	png, gj := newPNG(), newGeoJSON()
	clock := &fakeClock{t: when.Add(10 * time.Second)}
	hooked := &hookLog{}
	p := New(t.Context(), cfg, testVersion,
		map[string]Source{
			"l2": {Products: []string{testProduct}, DefaultProduct: testProduct, Fetcher: l2},
			"l3": {Products: []string{"N0B", "N0Q"}, DefaultProduct: "N0B", Fetcher: l3, Tilts: l3TiltsOf},
		},
		map[string]Renderer{"png": png, "geojson": gj},
		c, q, m, WithClock(clock.Now), WithFallbackHook(hooked.add))
	return &parts{p: p, l2: l2, l3: l3, gj: gj, png: png, cache: c, queue: q, clock: clock, metrics: h, cfg: cfg, hooked: hooked}
}

// l3Tilts are the fake Level III source's reflectivity tilt keys, as the real
// catalogue lists them.
var l3Tilts = []string{"N0B", "NAB", "N1B", "NBB", "N2B", "N3B"}

// l3TiltsOf is the fake Level III source's tilt catalogue.
func l3TiltsOf(product string) []string {
	switch product {
	case "N0B":
		return l3Tilts
	case "N0Q":
		return []string{"N0Q"}
	}
	return nil
}

func req(mods ...func(*Request)) Request {
	r := Request{Site: "ATX", Source: "l2", Format: "png", Opts: scan.DefaultRenderOptions()}
	for _, m := range mods {
		m(&r)
	}
	return r
}

func withOpts(mod func(*scan.RenderOptions)) func(*Request) {
	return func(r *Request) { mod(&r.Opts) }
}

func mustServe(t *testing.T, p *Pipeline, r Request) Response {
	t.Helper()
	resp, err := p.Serve(t.Context(), r)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	return resp
}

func wantCode(t *testing.T, err error, code scan.ErrorCode) *scan.Error {
	t.Helper()
	var se *scan.Error
	if !errors.As(err, &se) {
		t.Fatalf("error = %v (%T), want *scan.Error", err, err)
	}
	if se.Code != code {
		t.Fatalf("code = %q (%v), want %q", se.Code, se, code)
	}
	return se
}

func scrape(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	return rec.Body.String()
}

// --- ported from the Python service's test_service.py (removed after v0.1.0) ---

func TestServesARender(t *testing.T) {
	pt := newParts(t)
	resp := mustServe(t, pt.p, req())
	if string(resp.Payload) != "PNGDATA" || resp.MediaType != "image/png" || resp.CacheHit {
		t.Errorf("resp = %q %q hit=%v", resp.Payload, resp.MediaType, resp.CacheHit)
	}
	md := resp.Metadata
	if md.Site != "ATX" || md.Format != "png" || md.ServiceVersion != testVersion {
		t.Errorf("metadata = %+v", md)
	}
	if want := []float64{-1, -1, 1, 1}; !slices.Equal(md.BBox, want) {
		t.Errorf("bbox = %v, want %v", md.BBox, want)
	}
	if got := pt.png.calls.Load(); got != 1 {
		t.Errorf("renders = %d, want 1", got)
	}
}

func TestUnknownSiteIsRejectedBeforeAnyFetch(t *testing.T) {
	pt := newParts(t)
	_, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Site = "ZZZ" }))
	wantCode(t, err, scan.UnknownSite)
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d, want 0", got)
	}
}

func TestSiteForms(t *testing.T) {
	pt := newParts(t)
	for _, site := range []string{"ATX", "atx", "KATX", " katx "} {
		if got := mustServe(t, pt.p, req(func(r *Request) { r.Site = site })).Metadata.Site; got != "ATX" {
			t.Errorf("site %q served %q, want ATX", site, got)
		}
	}
}

func TestUnknownSourceIsRejected(t *testing.T) {
	pt := newParts(t)
	_, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Source = "l9" }))
	wantCode(t, err, scan.Unsupported)
}

func TestSourceValidByNameButNotConfiguredIsUnsupported(t *testing.T) {
	cfg := testConfig(t)
	c, _ := cache.New(1000, 4)
	q, _ := queue.New(1, 1, time.Second)
	m, _, _ := metrics.New()
	p := New(t.Context(), cfg, testVersion,
		map[string]Source{"l2": {Products: []string{testProduct}, DefaultProduct: testProduct, Fetcher: newFetcher("l2", testProduct)}},
		map[string]Renderer{"png": newPNG()}, c, q, m)
	_, err := p.Serve(t.Context(), req(func(r *Request) { r.Source = "l3" }))
	wantCode(t, err, scan.Unsupported)
}

func TestUnknownFormatIsUnsupported(t *testing.T) {
	pt := newParts(t)
	_, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Format = "gif" }))
	wantCode(t, err, scan.Unsupported)
}

func TestSourceAndFormatDefault(t *testing.T) {
	pt := newParts(t)
	resp := mustServe(t, pt.p, req(func(r *Request) { r.Source, r.Format = "", "" }))
	if resp.Metadata.Source != "l2" || resp.Metadata.Format != "png" {
		t.Errorf("defaults served %s/%s, want l2/png", resp.Metadata.Source, resp.Metadata.Format)
	}
}

// Port of test_level3.py's test_registry_exposes_both_names; the other Task 13
// ledger test, test_build_sources_builds_only_what_exists, needs the
// S3-backed constructors and lives with the wiring in Task 26.
func TestSourceNamesRegistry(t *testing.T) {
	if got := SourceNames(); !slices.Equal(got, []string{"l2", "l3"}) {
		t.Errorf("SourceNames() = %v, want [l2 l3]", got)
	}
	if DefaultSource != "l2" {
		t.Errorf("DefaultSource = %q, want l2", DefaultSource)
	}
}

func TestNoRecentScan(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.none = true })
	_, err := pt.p.Serve(t.Context(), req())
	wantCode(t, err, scan.NoRecentScan)
}

func TestSecondIdenticalRequestHitsTheCache(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req())
	resp := mustServe(t, pt.p, req())
	if !resp.CacheHit || string(resp.Payload) != "PNGDATA" {
		t.Errorf("second request: hit=%v payload=%q", resp.CacheHit, resp.Payload)
	}
	if pt.png.calls.Load() != 1 || pt.l2.download.Load() != 1 {
		t.Errorf("renders %d downloads %d, want 1 and 1", pt.png.calls.Load(), pt.l2.download.Load())
	}
}

func TestDiscoveryStillRunsOnACacheHit(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req())
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 2 {
		t.Errorf("Latest calls = %d, want 2 (identity is part of the key)", got)
	}
}

func TestNewScanIdentityInvalidatesTheCache(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req())
	pt.l2.set(func(f *fakeFetcher) { f.identity = "vol-2" })
	if resp := mustServe(t, pt.p, req()); resp.CacheHit {
		t.Error("a new identity was served from the cache")
	}
	if pt.png.calls.Load() != 2 {
		t.Errorf("renders = %d, want 2", pt.png.calls.Load())
	}
}

func TestEveryRenderOptionIsPartOfTheCacheKey(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := map[string][2]func(*scan.RenderOptions){
		"width":  {func(o *scan.RenderOptions) { o.Width = 400 }, func(o *scan.RenderOptions) { o.Width = 401 }},
		"height": {func(o *scan.RenderOptions) { o.Height = 400 }, func(o *scan.RenderOptions) { o.Height = 401 }},
		"range_km": {
			func(o *scan.RenderOptions) { o.RangeKM = 100 },
			func(o *scan.RenderOptions) { o.RangeKM = 200 },
		},
		"center_lat": {
			func(o *scan.RenderOptions) { o.CenterLat, o.CenterLon = f(35), f(-97) },
			func(o *scan.RenderOptions) { o.CenterLat, o.CenterLon = f(36), f(-97) },
		},
		"center_lon": {
			func(o *scan.RenderOptions) { o.CenterLat, o.CenterLon = f(35), f(-97) },
			func(o *scan.RenderOptions) { o.CenterLat, o.CenterLon = f(35), f(-98) },
		},
	}
	for name, mods := range cases {
		t.Run(name, func(t *testing.T) {
			pt := newParts(t)
			mustServe(t, pt.p, req(withOpts(mods[0])))
			mustServe(t, pt.p, req(withOpts(mods[1])))
			if got := pt.png.calls.Load(); got != 2 {
				t.Errorf("renders = %d, want 2: the option is not in the key", got)
			}
		})
	}
}

func TestFormatIsPartOfTheCacheKey(t *testing.T) {
	pt := newParts(t)
	png := mustServe(t, pt.p, req())
	gj := mustServe(t, pt.p, req(func(r *Request) { r.Format = "geojson" }))
	if png.MediaType == gj.MediaType || gj.CacheHit {
		t.Errorf("png %q and geojson %q (hit=%v) shared an entry", png.MediaType, gj.MediaType, gj.CacheHit)
	}
}

func TestGrowingLevel2VolumeIsNotServedFromCache(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.complete = false })
	mustServe(t, pt.p, req())
	pt.l2.set(func(f *fakeFetcher) { f.locator, f.complete = []string{"k", "k2"}, true })
	if resp := mustServe(t, pt.p, req()); resp.CacheHit {
		t.Error("a volume that gained a chunk was served from the cache")
	}
	if pt.png.calls.Load() != 2 {
		t.Errorf("renders = %d, want 2", pt.png.calls.Load())
	}
}

func TestTwoSitesWithTheSameIdentityAreNotConflated(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req(func(r *Request) { r.Site = "ATX" }))
	mustServe(t, pt.p, req(func(r *Request) { r.Site = "TLX" }))
	if pt.png.calls.Load() != 2 {
		t.Errorf("renders = %d, want 2", pt.png.calls.Load())
	}
}

func TestDataAgeIsRecomputedOnACacheHit(t *testing.T) {
	pt := newParts(t)
	first := mustServe(t, pt.p, req())
	pt.clock.advance(5 * time.Second)
	second := mustServe(t, pt.p, req())
	if !second.CacheHit {
		t.Fatal("second request missed")
	}
	if first.Metadata.DataAgeSeconds != 10 || second.Metadata.DataAgeSeconds != 15 {
		t.Errorf("ages = %v, %v, want 10, 15", first.Metadata.DataAgeSeconds, second.Metadata.DataAgeSeconds)
	}
}

func TestDataAgeIsClampedAtZero(t *testing.T) {
	pt := newParts(t)
	pt.clock.set(when.Add(-5 * time.Second))
	if got := mustServe(t, pt.p, req()).Metadata.DataAgeSeconds; got != 0 {
		t.Errorf("age = %v, want 0 (NTP skew is not an error)", got)
	}
}

func TestOversizedPayloadIsRejectedAndNotCached(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.MaxPayloadBytes = 100 })
	pt.png.setPayload(make([]byte, 200))
	_, err := pt.p.Serve(t.Context(), req())
	wantCode(t, err, scan.Internal)
	if got := pt.cache.Len(); got != 0 {
		t.Errorf("cache holds %d entries, want 0", got)
	}
}

func TestDownloadAndDecodeRunInsideTheQueue(t *testing.T) {
	pt := newParts(t)
	var busy atomic.Int32
	pt.l2.set(func(f *fakeFetcher) { f.onDownload = func() { busy.Store(int32(pt.queue.Busy())) } })
	mustServe(t, pt.p, req())
	if got := busy.Load(); got != 1 {
		t.Errorf("workers busy during Download = %d, want 1: the fetch is outside the queue", got)
	}
	if got := pt.queue.Busy(); got != 0 {
		t.Errorf("workers busy after Serve = %d, want 0", got)
	}
}

func TestQueueFullIsReported(t *testing.T) {
	pt := newPartsQ(t, 1, 1)
	hold, err := pt.queue.Admit(t.Context()) // the only worker
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	go func() { // the only waiting slot
		rel, err := pt.queue.Admit(t.Context())
		if err == nil {
			rel()
		}
	}()
	for pt.queue.Depth() < 2 {
		time.Sleep(time.Millisecond)
	}
	_, err = pt.p.Serve(t.Context(), req())
	wantCode(t, err, scan.QueueFull) // the code only; the detail text is the queue's
}

func TestOptionsOnlyPNGAcceptsAreRejectedForGeoJSON(t *testing.T) {
	pt := newParts(t)
	_, err := pt.p.Serve(t.Context(), req(func(r *Request) {
		r.Format, r.SuppliedPNGParams = "geojson", []string{"width"}
	}))
	se := wantCode(t, err, scan.Unsupported)
	if !strings.Contains(se.Detail, "width") {
		t.Errorf("detail %q does not name the parameter", se.Detail)
	}
}

func TestGeoJSONWithNoSuppliedPNGOptionsIsFine(t *testing.T) {
	pt := newParts(t)
	resp := mustServe(t, pt.p, req(func(r *Request) { r.Format = "geojson" }))
	if string(resp.Payload) != "{}" {
		t.Errorf("payload = %q", resp.Payload)
	}
}

func TestDefaultProductIsUsedWhenNoneIsGiven(t *testing.T) {
	pt := newParts(t)
	if got := mustServe(t, pt.p, req()).Metadata.Product; got != testProduct {
		t.Errorf("product = %q, want %q", got, testProduct)
	}
}

func TestErrorFromFetcherNeverLeaksItsCause(t *testing.T) {
	pt := newParts(t)
	cause := errors.New("AccessDenied bucket unidata-nexrad-level3 key TLX_N0B_2026_09_18_14_30_00")
	pt.l2.set(func(f *fakeFetcher) {
		f.downloadErr = &scan.Error{Code: scan.Internal, Detail: "storage request failed", Err: cause}
	})
	_, err := pt.p.Serve(t.Context(), req())
	se := wantCode(t, err, scan.Internal)
	if strings.Contains(se.Detail, "unidata") || strings.Contains(se.Detail, "TLX_N0B") {
		t.Errorf("detail %q leaks the cause", se.Detail)
	}
	if !errors.Is(err, cause) {
		t.Error("the cause is not reachable with errors.Is")
	}
}

func TestViewPresetResolvesToConcreteCenterAndRange(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req(withOpts(func(o *scan.RenderOptions) { o.View = "metro" })))
	opts, _, _ := pt.png.seen()
	if opts.CenterLat == nil || opts.CenterLon == nil || *opts.CenterLat != 47.61 || *opts.CenterLon != -122.33 || opts.RangeKM != 70 {
		t.Errorf("renderer saw %+v, want 47.61/-122.33/70", opts)
	}
	if opts.View != "" {
		t.Errorf("View = %q, want resolved away", opts.View)
	}
}

func TestUnknownViewIsRadarCentred(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req(func(r *Request) { r.Site = "TLX" }, withOpts(func(o *scan.RenderOptions) { o.View = "metro" })))
	opts, _, _ := pt.png.seen()
	if opts.CenterLat != nil || opts.CenterLon != nil || opts.RangeKM != 150 || opts.View != "" {
		t.Errorf("renderer saw %+v, want the radar-centred defaults", opts)
	}
}

func TestViewPresetSharesACacheEntryWithItsExpansion(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req(withOpts(func(o *scan.RenderOptions) { o.View = "metro" })))
	lat, lon := 47.61, -122.33
	resp := mustServe(t, pt.p, req(withOpts(func(o *scan.RenderOptions) {
		o.CenterLat, o.CenterLon, o.RangeKM = &lat, &lon, 70
	})))
	if !resp.CacheHit {
		t.Error("the preset and its resolved values keyed differently")
	}
}

func TestGatesBeyondTheRangeLimitNeverReachTheRenderer(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.RangeLimitKM = 200 })
	mustServe(t, pt.p, req())
	_, _, ref := pt.png.seen()
	if len(ref) != 3 || math.IsNaN(float64(ref[0])) || math.IsNaN(float64(ref[1])) || !math.IsNaN(float64(ref[2])) {
		t.Errorf("REF reaching the renderer = %v, want only the 250 km gate clipped", ref)
	}
}

func TestClutterFloorPerFormat(t *testing.T) {
	pt := newParts(t) // PNG floor RENDER_CLUTTER_MIN_DBZ = 15, GeoJSON floor 20
	mustServe(t, pt.p, req())
	// The 250 km gate is past RANGE_LIMIT_KM (230) and always excluded.
	if _, ex, _ := pt.png.seen(); slices.Contains(ex[:2], true) {
		t.Errorf("PNG mask %v excludes a 40 dBZ gate under a 15 dBZ floor", ex)
	}

	gj := newGeoJSON()
	pt.p.renderers["geojson"] = gj
	floor := 50.0
	mustServe(t, pt.p, req(func(r *Request) { r.Format, r.MinDBZ = "geojson", &floor }))
	if _, ex, _ := gj.seen(); slices.Contains(ex, false) {
		t.Errorf("GeoJSON mask %v keeps a 40 dBZ gate under a 50 dBZ floor", ex)
	}
	// Without min_dbz the configured GEOJSON_MIN_DBZ (20) applies.
	pt.l2.set(func(f *fakeFetcher) { f.identity = "vol-2" })
	mustServe(t, pt.p, req(func(r *Request) { r.Format = "geojson" }))
	if _, ex, _ := gj.seen(); slices.Contains(ex[:2], true) {
		t.Errorf("GeoJSON default mask %v excludes a 40 dBZ gate under a 20 dBZ floor", ex)
	}
}

// TestRenderersLearnTheFloorsTheMaskWasBuiltWith: the GeoJSON renderer keeps
// the gates the dBZ floor alone excluded as data (option 2), so it must be told
// the floor and the RHO floor of the mask it receives.
func TestRenderersLearnTheFloorsTheMaskWasBuiltWith(t *testing.T) {
	pt := newParts(t) // PNG floor 15, GeoJSON floor 20, RHO floor 0.85
	mustServe(t, pt.p, req())
	if o, _, _ := pt.png.seen(); o.Floors == nil || *o.Floors != (scan.MaskFloors{MinDBZ: 15, MinRHO: 0.85}) {
		t.Errorf("PNG floors = %+v, want 15 dBZ and 0.85", o.Floors)
	}
	gj := newGeoJSON()
	pt.p.renderers["geojson"] = gj
	mustServe(t, pt.p, req(func(r *Request) { r.Format = "geojson" }))
	if o, _, _ := gj.seen(); o.Floors == nil || *o.Floors != (scan.MaskFloors{MinDBZ: 20, MinRHO: 0.85}) {
		t.Errorf("GeoJSON floors = %+v, want 20 dBZ and 0.85", o.Floors)
	}
	floor := 35.0
	mustServe(t, pt.p, req(func(r *Request) { r.Format, r.MinDBZ = "geojson", &floor }))
	if o, _, _ := gj.seen(); o.Floors == nil || o.Floors.MinDBZ != 35 {
		t.Errorf("GeoJSON floors with min_dbz=35: %+v", o.Floors)
	}
}

func TestDiscoveryCacheExpires(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 1 {
		t.Fatalf("Latest calls = %d, want 1", got)
	}
	pt.clock.advance(29 * time.Second)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d inside the TTL, want 1", got)
	}
	pt.clock.advance(2 * time.Second)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 2 {
		t.Errorf("Latest calls = %d after the TTL, want 2", got)
	}
}

func TestDiscoveryIsTTLCached(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 60 * time.Second })
	mustServe(t, pt.p, req())
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1", got)
	}
}

func TestNoScanResultIsCachedToo(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 60 * time.Second })
	pt.l2.set(func(f *fakeFetcher) { f.none = true })
	for range 2 {
		_, err := pt.p.Serve(t.Context(), req())
		wantCode(t, err, scan.NoRecentScan)
	}
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1: a quiet radar must not re-search every request", got)
	}
}

func TestDiscoveryErrorIsNotCached(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 60 * time.Second })
	pt.l2.set(func(f *fakeFetcher) { f.products = nil }) // Latest fails with unsupported
	if _, err := pt.p.Serve(t.Context(), req()); err == nil {
		t.Fatal("want an error from the fetcher")
	}
	pt.l2.set(func(f *fakeFetcher) { f.products = []string{testProduct} })
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 2 {
		t.Errorf("Latest calls = %d, want 2: the error was cached", got)
	}
}

func TestConcurrentDiscoveryMissesCoalesce(t *testing.T) {
	pt := newPartsQ(t, 2, 16, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	pt.l2.set(func(f *fakeFetcher) {
		f.onLatest = func() {
			once.Do(func() { close(entered) })
			<-release
		}
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := pt.p.Serve(t.Context(), req()); err != nil {
				t.Errorf("Serve: %v", err)
			}
		})
	}
	<-entered
	close(release)
	wg.Wait()
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1", got)
	}
}

func TestDiscoveryCallerLeavesAlone(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	pt.l2.set(func(f *fakeFetcher) {
		f.onLatest = func() {
			once.Do(func() { close(entered) })
			<-release
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := pt.p.Serve(ctx, req()); done <- err }()
	<-entered
	cancel()
	if err := <-done; err == nil {
		t.Error("a cancelled caller got a response")
	}
	close(release)
	// The flight finished for nobody and filled the TTL cache.
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1: the abandoned flight's result was lost", got)
	}
}

func TestServeIsRaceFree(t *testing.T) {
	pt := newPartsQ(t, 2, 32, func(c *config.Config) { c.DiscoveryTTL = time.Second })
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			site := []string{"ATX", "TLX", "KATX"}[i%3]
			for range 5 {
				if _, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Site = site })); err != nil {
					t.Errorf("Serve: %v", err)
					return
				}
			}
			pt.p.Record(config.Target{Site: sites.Site{Code: "ATX"}, Source: "l2", Format: "png"}, nil, pt.clock.Now(), false)
			pt.p.PublishedAges(pt.clock.Now())
		})
	}
	wg.Wait()
}

// --- product validation, fallback, stale ---

func TestProductValidatedBeforeDiscovery(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	for i := range 50 {
		_, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Product = fmt.Sprintf("bogus-%d", i) }))
		wantCode(t, err, scan.Unsupported)
	}
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d, want 0: a rejected product reached discovery", got)
	}
	pt.p.mu.Lock()
	defer pt.p.mu.Unlock()
	if len(pt.p.disc) != 0 {
		t.Errorf("discovery cache holds %d entries after 50 rejected products", len(pt.p.disc))
	}
}

func TestStaleFallbackCachedTenMinutes(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	pt.l2.set(func(f *fakeFetcher) { f.fallback = "stale" })
	mustServe(t, pt.p, req())
	pt.clock.advance(9 * time.Minute)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d at 9 min, want 1", got)
	}
	pt.clock.advance(2 * time.Minute)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 2 {
		t.Errorf("Latest calls = %d at 11 min, want 2", got)
	}
}

func TestOrdinaryResultUsesTheConfiguredTTL(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	pt.l2.set(func(f *fakeFetcher) { f.fallback = "rotation" })
	mustServe(t, pt.p, req())
	pt.clock.advance(31 * time.Second)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 2 {
		t.Errorf("Latest calls = %d, want 2: only a stale ref gets the long TTL", got)
	}
}

func TestFallbackCountedAndHooked(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.fallback = "rotation" })
	mustServe(t, pt.p, req())
	body := scrape(t, pt.metrics)
	line := ""
	for l := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(l, "radar_discovery_fallback_total{") {
			line = l
		}
	}
	if !strings.Contains(line, `source="l2"`) || !strings.Contains(line, `reason="rotation"`) || !strings.HasSuffix(line, " 1") {
		t.Errorf("fallback counter line = %q", line)
	}
	if !strings.Contains(body, `radar_discovery_duration_seconds_count{`) {
		t.Error("no discovery duration recorded")
	}
	if got, want := pt.hooked.all(), [][3]string{{"l2", "ATX", "rotation"}}; !slices.Equal(got, want) {
		t.Errorf("hook calls = %v, want %v", got, want)
	}
}

func TestNoFallbackNoCountNoHook(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req())
	if strings.Contains(scrape(t, pt.metrics), "radar_discovery_fallback_total{") {
		t.Error("a plain discovery counted a fallback")
	}
	if got := pt.hooked.all(); len(got) != 0 {
		t.Errorf("hook called for a plain discovery: %v", got)
	}
}

func TestDiscoverIsUncachedAndCountsLikeServe(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = time.Hour })
	site, _ := sites.Lookup("ATX")
	pt.l2.set(func(f *fakeFetcher) { f.fallback = "rotation" })
	for range 2 {
		ref, err := pt.p.Discover(t.Context(), "l2", site, testProduct)
		if err != nil || ref == nil || ref.Identity != "vol-1" {
			t.Errorf("Discover = %+v, %v", ref, err)
		}
	}
	if got := pt.l2.latest.Load(); got != 2 {
		t.Errorf("Latest calls = %d, want 2: Discover must not use the shared cache", got)
	}
	if got := len(pt.hooked.all()); got != 2 {
		t.Errorf("hook calls = %d, want 2", got)
	}
	if _, err := pt.p.Discover(t.Context(), "l9", site, testProduct); err == nil {
		t.Error("Discover accepted an unknown source")
	}
}

// --- published entries ---

var atxL2PNG = config.Target{Site: sites.Site{Code: "ATX", ICAO: "KATX"}, Source: "l2", Format: "png"}

func publishedRef() *scan.Ref {
	site, _ := sites.Lookup("ATX")
	return &scan.Ref{
		Source: "l2", Site: site, Product: testProduct, RequestedProduct: testProduct,
		Identity: "pub-1", ScanTime: when, UploadedAt: when, Complete: true, Locator: []string{"k"},
	}
}

func withTarget(t config.Target) func(*config.Config) {
	return func(c *config.Config) { c.PrewarmTargets = []config.Target{t} }
}

func TestPublishedEntryUsedWhenFresh(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now().Add(-100*time.Second), true)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d, want 0: the published scan should replace discovery", got)
	}
	if got := pt.l2.lastDownloaded().Identity; got != "pub-1" {
		t.Errorf("rendered scan %q, want the published pub-1", got)
	}
}

func TestPublishedEntryAtTheBoundIsStillUsed(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG)) // 120 + 2×30 + 0 = 180 s
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now().Add(-180*time.Second), true)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d at exactly the bound, want 0", got)
	}
}

func TestPublishedEntryIgnoredWhenStale(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now().Add(-181*time.Second), true)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1: a stale published entry must not be used", got)
	}
	if got := pt.l2.lastDownloaded().Identity; got != "vol-1" {
		t.Errorf("rendered scan %q, want the discovered vol-1", got)
	}
}

func TestPublishedBoundGrowsWithTargets(t *testing.T) {
	two := func(c *config.Config) {
		other := config.Target{Site: sites.Site{Code: "TLX", ICAO: "KTLX"}, Source: "l3", Format: "geojson"}
		c.PrewarmTargets = []config.Target{atxL2PNG, other}
	}
	pt := newParts(t, two) // 180 + 30 = 210 s
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now().Add(-205*time.Second), true)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d at 205 s with two targets, want 0", got)
	}
}

func TestNonDefaultOptionsIgnorePublished(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now(), true)
	mustServe(t, pt.p, req(withOpts(func(o *scan.RenderOptions) { o.Width = 600 })))
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1: non-default options must discover normally", got)
	}
	// Options written out at their default values are still the defaults.
	pt.l2.latest.Store(0)
	mustServe(t, pt.p, req(withOpts(func(o *scan.RenderOptions) { o.Width, o.Height, o.RangeKM = 1000, 1100, 150 })))
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d for explicit defaults, want 0", got)
	}
}

func TestMinDBZIgnoresPublishedGeoJSON(t *testing.T) {
	target := config.Target{Site: sites.Site{Code: "ATX", ICAO: "KATX"}, Source: "l2", Format: "geojson"}
	pt := newParts(t, withTarget(target))
	pt.p.Record(target, publishedRef(), pt.clock.Now(), true)
	floor := 30.0
	mustServe(t, pt.p, req(func(r *Request) { r.Format, r.MinDBZ = "geojson", &floor }))
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1: min_dbz given, discover normally", got)
	}
	pt.l2.latest.Store(0)
	mustServe(t, pt.p, req(func(r *Request) { r.Format = "geojson" }))
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d without min_dbz, want 0", got)
	}
}

func TestNonDefaultProductIgnoresPublished(t *testing.T) {
	tlx, _ := sites.Lookup("TLX")
	target := config.Target{Site: tlx, Source: "l3", Format: "geojson"}
	pt := newParts(t, withTarget(target))
	l3 := pt.p.sources["l3"].Fetcher.(*fakeFetcher) //nolint:forcetypeassert // the test wired it
	ref := &scan.Ref{
		Source: "l3", Site: tlx, Product: "N0B", RequestedProduct: "N0B", Identity: "pub-l3",
		ScanTime: when, UploadedAt: when, Complete: true, Locator: []string{"k"},
	}
	pt.p.Record(target, ref, pt.clock.Now(), true)

	mustServe(t, pt.p, req(func(r *Request) { r.Site, r.Source, r.Format, r.Product = "TLX", "l3", "geojson", "N0Q" }))
	if got := l3.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d for product N0Q, want 1", got)
	}
	l3.latest.Store(0)
	mustServe(t, pt.p, req(func(r *Request) { r.Site, r.Source, r.Format = "TLX", "l3", "geojson" }))
	if got := l3.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d for the default product, want 0", got)
	}
	if got := l3.lastDownloaded().Identity; got != "pub-l3" {
		t.Errorf("rendered %q, want pub-l3", got)
	}
}

func TestRecordConfirmsWithoutPublishing(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now(), false)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d, want 1: nothing was published", got)
	}
	if got := pt.p.PublishedAges(pt.clock.Now()); len(got) != 0 {
		t.Errorf("PublishedAges = %v, want empty", got)
	}
	// Publishing later uses the earlier confirmation's replacement.
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now(), true)
	pt.l2.latest.Store(0)
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d after publishing, want 0", got)
	}
}

func TestRecordWithoutPublishKeepsThePreviousEntryAndRefreshesConfirmation(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now().Add(-400*time.Second), true)
	pt.p.Record(atxL2PNG, nil, pt.clock.Now(), false) // confirmed again, nothing new rendered
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 0 {
		t.Errorf("Latest calls = %d, want 0: the confirmation should have kept the entry fresh", got)
	}
}

func TestPublishedAges(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	pt.p.Record(atxL2PNG, publishedRef(), pt.clock.Now(), true)
	got := pt.p.PublishedAges(when.Add(100 * time.Second))
	want := map[[3]string]float64{{"ATX", "l2", "png"}: 100}
	if len(got) != 1 || got[[3]string{"ATX", "l2", "png"}] != want[[3]string{"ATX", "l2", "png"}] {
		t.Errorf("PublishedAges = %v, want %v", got, want)
	}
}

func TestStatus(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.rays = 720 })
	site, _ := sites.Lookup("ATX")
	ref, err := pt.p.Discover(t.Context(), "l2", site, testProduct)
	if err != nil || ref == nil {
		t.Fatalf("Discover: %v %v", ref, err)
	}
	if cached, inFlight, spans := pt.p.Status(*ref, "png"); cached || inFlight || spans {
		t.Errorf("Status before any render = %v %v %v", cached, inFlight, spans)
	}
	mustServe(t, pt.p, req())
	if cached, inFlight, spans := pt.p.Status(*ref, "png"); !cached || inFlight || !spans {
		t.Errorf("Status after a render = cached %v inFlight %v spans360 %v, want true false true", cached, inFlight, spans)
	}
	if cached, _, _ := pt.p.Status(*ref, "geojson"); cached {
		t.Error("Status reported the PNG entry for geojson")
	}
}

func TestStatusUsesTheConfiguredGeoJSONFloor(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.GeoJSONMinDBZ = 25 })
	site, _ := sites.Lookup("ATX")
	ref, _ := pt.p.Discover(t.Context(), "l2", site, testProduct)
	mustServe(t, pt.p, req(func(r *Request) { r.Format = "geojson" })) // no min_dbz: the configured floor
	if cached, _, _ := pt.p.Status(*ref, "geojson"); !cached {
		t.Error("Status keyed the default GeoJSON request on a different floor than Serve")
	}
}

// --- key shape, views, min_dbz ---

func TestCacheKeyFields(t *testing.T) {
	site, _ := sites.Lookup("ATX")
	ref := scan.Ref{
		Source: "l2", Site: site, Product: "P", RequestedProduct: "RP", Identity: "id",
		Locator: []string{"a", "b"},
	}
	lat, lon := 47.61, -122.33
	o := scan.DefaultRenderOptions()
	o.Width, o.Height, o.RangeKM, o.CenterLat, o.CenterLon = 600, 700, 70, &lat, &lon
	got := cacheKey(ref, "png", o, 20)
	want := "l2|ATX|P|RP|png|id|n2|600x700|r70.0|c47.610,-122.330|m20.0"
	if got != want {
		t.Errorf("key = %q, want %q", got, want)
	}
	want = "l2|ATX|P|RP|geojson|id|n2|1000x1100|r150.0|c-,-|m20.0"
	if got := cacheKey(ref, "geojson", scan.DefaultRenderOptions(), 20); got != want {
		t.Errorf("default-option key = %q, want %q", got, want)
	}
}

func TestMinDBZRejectedByARendererThatDoesNotAcceptIt(t *testing.T) {
	pt := newParts(t)
	floor := 20.0
	_, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.MinDBZ = &floor }))
	se := wantCode(t, err, scan.Unsupported)
	if !strings.Contains(se.Detail, "min_dbz") {
		t.Errorf("detail %q does not name min_dbz", se.Detail)
	}
}

func TestTwoFloorsDoNotShareACacheEntry(t *testing.T) {
	pt := newParts(t)
	gj := newGeoJSON()
	pt.p.renderers["geojson"] = gj
	serve := func(min *float64) Response {
		return mustServe(t, pt.p, req(func(r *Request) { r.Format, r.MinDBZ = "geojson", min }))
	}
	f20, f35 := 20.0, 35.0
	first, second, again := serve(&f20), serve(&f35), serve(&f20)
	if first.CacheHit || second.CacheHit {
		t.Error("a different floor was served a cached payload")
	}
	if !again.CacheHit {
		t.Error("the same floor should hit the cache")
	}
	if got := gj.calls.Load(); got != 2 {
		t.Errorf("renders = %d, want 2", got)
	}
}

func TestViewsResolveByThreeCharCodeAnyCase(t *testing.T) {
	for _, code := range []string{"ATX", "atx", "KATX", "katx"} {
		v, ok := resolveView(code, "metro")
		if !ok {
			t.Errorf("resolveView(%q, metro) not found", code)
			continue
		}
		if v.lon < -180 || v.lon > 180 || v.lat < -90 || v.lat > 90 || v.rangeKM <= 0 {
			t.Errorf("resolveView(%q) = %+v out of bounds", code, v)
		}
	}
}

func TestViewsResolveReturnsNoneForUnknownCombinations(t *testing.T) {
	for _, c := range [][2]string{{"ATX", ""}, {"ATX", "nope"}, {"TLX", "metro"}} {
		if _, ok := resolveView(c[0], c[1]); ok {
			t.Errorf("resolveView(%q, %q) resolved, want none", c[0], c[1])
		}
	}
}

// Formats lists the configured renderers' names, sorted: the server validates
// the format query parameter against it before labelling a metric with it.
func TestFormats(t *testing.T) {
	p := newParts(t)
	if got := p.p.Formats(); !slices.Equal(got, []string{"geojson", "png"}) {
		t.Errorf("Formats = %v, want [geojson png]", got)
	}
}

// A radar down for maintenance answers with a stale fallback; the poller must
// not repeat the full search every cycle (design §6.2 step 6).
func TestDiscoverMemoisesStaleFallback(t *testing.T) {
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	site, _ := sites.Lookup("ATX")
	pt.l2.set(func(f *fakeFetcher) { f.fallback = "stale" })
	discover := func() *scan.Ref {
		t.Helper()
		ref, err := pt.p.Discover(t.Context(), "l2", site, testProduct)
		if err != nil || ref == nil {
			t.Fatalf("Discover = %v, %v", ref, err)
		}
		return ref
	}
	discover()
	pt.clock.advance(9 * time.Minute)
	if ref := discover(); ref.Fallback != "stale" {
		t.Errorf("memoised ref fallback = %q", ref.Fallback)
	}
	if got := pt.l2.latest.Load(); got != 1 {
		t.Errorf("Latest calls = %d at 9 min, want 1", got)
	}
	pt.clock.advance(2 * time.Minute)
	discover()
	if got := pt.l2.latest.Load(); got != 2 {
		t.Errorf("Latest calls = %d at 11 min, want 2", got)
	}
	// The memo is private: it neither reads nor fills the on-demand cache.
	mustServe(t, pt.p, req())
	if got := pt.l2.latest.Load(); got != 3 {
		t.Errorf("Latest calls = %d after Serve, want 3: the poller must not fill the shared cache", got)
	}
}

func TestDiscoverDoesNotMemoiseOrdinaryResults(t *testing.T) {
	pt := newParts(t)
	site, _ := sites.Lookup("ATX")
	for range 2 {
		if _, err := pt.p.Discover(t.Context(), "l2", site, testProduct); err != nil {
			t.Fatal(err)
		}
	}
	if got := pt.l2.latest.Load(); got != 2 {
		t.Errorf("Latest calls = %d, want 2", got)
	}
}

// A request deadline during discovery is the same internal envelope a render
// flight gives (flight.go ended), not a bare wrapped context error.
func TestDiscoveryDeadlineIsInternalEnvelope(t *testing.T) {
	pt := newParts(t)
	release := make(chan struct{})
	defer close(release)
	pt.l2.set(func(f *fakeFetcher) { f.onLatest = func() { <-release } })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := pt.p.Serve(ctx, req())
	se := wantCode(t, err, scan.Internal)
	if se.Detail != "request deadline exceeded" {
		t.Errorf("detail = %q", se.Detail)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cause lost: %v", err)
	}
}

// The poller's own discovery is bounded too.
func TestPollerDiscoveryHasItsOwnTimeout(t *testing.T) {
	pt := newParts(t)
	pt.p.pollTimeout = 20 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	pt.l2.set(func(f *fakeFetcher) {
		f.onLatestCtx = func(ctx context.Context) {
			select {
			case <-ctx.Done():
			case <-release:
			}
		}
	})
	site, _ := sites.Lookup("ATX")
	if _, err := pt.p.Discover(t.Context(), "l2", site, testProduct); err == nil {
		t.Fatal("a hung discovery returned no error")
	}
}

// fullRays is a ray count that spans 360 degrees.
func fullRays() int { return 360 }
