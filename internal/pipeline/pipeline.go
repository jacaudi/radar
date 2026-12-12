package pipeline

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/jacaudi/radar/internal/cache"
	"github.com/jacaudi/radar/internal/catalog"
	"github.com/jacaudi/radar/internal/clutter"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/metrics"
	"github.com/jacaudi/radar/internal/queue"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// Request is one scan request, already parsed by the HTTP layer. Source and
// Format default to "l2" and "png" when empty, Product to the source's default.
// SuppliedPNGParams names the PNG-only query parameters the caller actually
// sent; values cannot tell (a default-valued option is indistinguishable from
// an omitted one). MinDBZ is nil when the caller did not ask for a floor.
type Request struct {
	Site, Source, Product, Format string
	Opts                          scan.RenderOptions
	SuppliedPNGParams             []string
	MinDBZ                        *float64
	// Require is the minimum completeness the caller demands; zero is unset
	// (design §4.2).
	Require scan.Require
	// At is the time to serve the scan at, UTC, whole seconds; nil serves the
	// newest (at= design §4.1).
	At *time.Time
	// Tilt is the tilt to serve, 1 the lowest distinct angle; 0 is unset,
	// which serves tilt 1 (issue #47).
	Tilt int
	// Fresh, when set, is asked whether the caller already holds the payload
	// about to be served, given its validator, before that payload is looked
	// up or rendered. A true answer ends the request with a NotModified
	// response (HTTP If-None-Match, issue #51).
	Fresh func(validator string) bool
	// Overlays names the overlays to draw over the scan, such as
	// scan.OverlayStormTracks; empty draws none (issue #49).
	Overlays []string
	// TrackLimit is how many storm cells a storm-track overlay draws; nil
	// when the caller did not say, which is auto. It needs a storm-track
	// overlay.
	TrackLimit *scan.TrackLimit
	// ProbMin is the lowest ProbSevere an object of the ProbSevere overlay
	// needs to be drawn; nil when the caller did not say, which is auto. It
	// needs the ProbSevere overlay (issue #50).
	ProbMin *scan.ProbMin
}

// Response is a served payload with the envelope that travels with it.
type Response struct {
	Payload   []byte
	Metadata  scan.Metadata
	MediaType string
	CacheHit  bool
	// Spans360 is whether the served sweep covers the full circle (design §4.2).
	Spans360 bool
	// Validator identifies the payload and what it was served for: its cache
	// key, the require it met, the service version and a digest of the
	// configuration. Equal validators mean equal payload bytes, and a payload
	// that met the request's require. It leaves out data_age_seconds and
	// anything the request did not resolve, such as unknown query parameters.
	Validator string
	// NotModified is set when Request.Fresh answered true. Payload is then
	// nil, and Metadata is set only when the payload was cached: nothing was
	// rendered.
	NotModified bool
	// Final is set when the served scan can no longer change: an at= scan
	// resolved past the live window, complete, with a newer volume known
	// (see final). The HTTP layer marks it immutable (issue #51).
	Final bool
}

// Option configures New.
type Option func(*Pipeline)

// WithFallbackHook registers a function called with the source name, 3-char
// site code and reason of every discovery that fell back (design §6.2). The
// library logs nothing above Debug; cmd/radar logs through this hook.
func WithFallbackHook(h func(source, site, reason string)) Option {
	return func(p *Pipeline) { p.hook = h }
}

// WithClock replaces time.Now for data ages, discovery TTLs and the published
// staleness bound, so tests need no sleeps.
func WithClock(now func() time.Time) Option {
	return func(p *Pipeline) { p.now = now }
}

// pubKey identifies a published entry: the target's site code, source, the
// source's default product and the output format.
type pubKey struct{ site, source, product, format string }

// published is what the poller last told the pipeline about one target.
type published struct {
	ref       *scan.Ref // nil until something is published
	confirmed time.Time
}

// Pipeline serves scan requests. It is safe for concurrent use.
type Pipeline struct {
	root      context.Context //nolint:containedctx // flights derive from the service root context (design §6.1)
	cfg       config.Config
	version   string
	cfgSum    string // configSum(cfg), part of every validator
	sources   map[string]Source
	renderers map[string]Renderer
	cache     *cache.Cache
	queue     *queue.Queue
	m         *metrics.Instruments
	now       func() time.Time
	hook      func(source, site, reason string)
	group     singleflight.Group // discovery flights
	flights   *flights           // render flights
	discSlots chan struct{}      // one token per running on-demand discovery
	atSlots   chan struct{}      // one token per at listing holding a discovery slot

	mu       sync.Mutex // guards disc, pollMemo, pub, fullSnap, steps and notScanned
	disc     map[discKey]discovered
	pollMemo map[discKey]discovered // the poller's private stale-fallback memo, never the shared cache
	pub      map[pubKey]published
	fullSnap map[discKey]scan.Ref // the newest full-circle snapshot rendered per target, design §4.3
	steps    map[discKey]stepBack // the last History listing per target, design §4.4
	// notScanned holds, per volume snapshot and tilt, the error of a decode
	// that had not reached the tilt yet (issue #47).
	notScanned map[string]error

	pollTimeout time.Duration // bounds one poller discovery

	overlays map[string]overlayEntry       // by overlay name; see WithOverlay
	ovMatch  map[overlayDiscKey]discovered // memoised overlay matches, guarded by mu
}

// New wires a pipeline. ctx is the service root context: shared discovery
// flights run under it, so they end at shutdown and at no caller's disconnect.
// sources and renderers are keyed by source name ("l2", "l3") and format name
// ("png", "geojson").
func New(ctx context.Context, cfg config.Config, version string, sources map[string]Source, renderers map[string]Renderer, c *cache.Cache, q *queue.Queue, m *metrics.Instruments, opts ...Option) *Pipeline {
	p := &Pipeline{
		root: ctx, cfg: cfg, version: version, cfgSum: configSum(cfg), sources: sources, renderers: renderers,
		cache: c, queue: q, m: m, now: time.Now, flights: newFlights(),
		discSlots: make(chan struct{}, maxConcurrentDiscoveries), atSlots: make(chan struct{}, maxConcurrentAtListings),
		disc: make(map[discKey]discovered), pollMemo: make(map[discKey]discovered), pollTimeout: discoveryTimeout, pub: make(map[pubKey]published), fullSnap: make(map[discKey]scan.Ref), steps: make(map[discKey]stepBack),
		notScanned: make(map[string]error),
	}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Serve runs one request: validate, discover (or use the published scan),
// look up the cache, and on a miss admit, download, decode, clip, mask, render
// and cache. Cache hits bypass the queue.
func (p *Pipeline) Serve(ctx context.Context, r Request) (Response, error) {
	srcName := cmp.Or(r.Source, DefaultSource)
	format := cmp.Or(r.Format, DefaultFormat)
	src, err := p.resolveSource(srcName)
	if err != nil {
		return Response{}, err
	}
	rend, ok := p.renderers[format]
	if !ok {
		return Response{}, p.unknownFormat()
	}
	site, found := sites.Lookup(r.Site)
	if !found {
		return Response{}, &scan.Error{Code: scan.UnknownSite, Detail: "unknown radar site"}
	}
	if err := rejectUnsupported(rend, format, r); err != nil {
		return Response{}, err
	}
	if err := p.overlayRequest(&r); err != nil {
		return Response{}, err
	}
	product := cmp.Or(r.Product, src.DefaultProduct)
	// Validated before anything is keyed on it: the product arrives from the
	// query string with only a length bound, and nothing downstream may grow
	// with distinct rejected strings.
	if !slices.Contains(src.Products, product) {
		return Response{}, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("product %q is not served by source %q; valid products are %v", product, srcName, src.Products)}
	}
	if r.MinDBZ != nil && inCatalogue(product) {
		return Response{}, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("[min_dbz] is not supported for product %q", product)}
	}
	// The tilt is resolved before anything is keyed on it: tilt 1 is the
	// request without one, and a catalogued tilt is served as its own key.
	if r.Tilt, product, err = resolveTilt(src, srcName, product, r.Tilt); err != nil {
		return Response{}, err
	}
	opts := applyView(site, r.Opts)
	floor := p.cfg.GeoJSONMinDBZ
	if r.MinDBZ != nil {
		floor = *r.MinDBZ
	}
	if r.At != nil {
		return p.serveAt(ctx, r, srcName, src, rend, site, product, format, opts, floor)
	}

	ref, err := p.newestRef(ctx, srcName, src, site, product, format, opts, r.MinDBZ, r.Tilt)
	if err != nil {
		return Response{}, err
	}
	if ref == nil {
		return Response{}, &scan.Error{Code: scan.NoRecentScan, Detail: fmt.Sprintf("no recent %s scan for %s", srcName, site.Code)}
	}
	if r.Require == "" {
		return p.serveNewest(ctx, r, srcName, src, rend, site, product, *ref, opts, floor, format, window{})
	}
	return p.serveRequire(ctx, r, srcName, src, rend, site, product, *ref, opts, floor, format, window{})
}

// newestRef is the newest scan of the target as the service knows it: the
// published scan when the request is one the poller renders (which renders
// no tilt), else discovery. It is nil when the radar has nothing recent.
func (p *Pipeline) newestRef(ctx context.Context, srcName string, src Source, site sites.Site, product, format string, opts scan.RenderOptions, minDBZ *float64, tilt int) (*scan.Ref, error) {
	if tilt == 0 {
		if ref := p.publishedRef(srcName, src, site, product, format, opts, minDBZ); ref != nil {
			return ref, nil
		}
	}
	return p.discover(ctx, srcName, src, site, product)
}

// resolveTilt validates a request's tilt for product and resolves it to the
// tilt to key on, 0 for tilt 1 (the request without one), and the product to
// list: a source with a tilt catalogue lists the key of the tilt, any other
// finds the tilt in the decoded volume (issue #47).
func resolveTilt(src Source, srcName, product string, tilt int) (int, string, error) {
	switch {
	case tilt < 0:
		return 0, "", &scan.Error{Code: scan.Unsupported, Detail: "tilt must be a whole number of 1 or more"}
	case tilt <= 1:
		return 0, product, nil
	case src.Tilts == nil:
		return tilt, product, nil
	}
	keys := src.Tilts(product)
	if tilt > len(keys) {
		return 0, "", &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("tilt must be 1 to %d for %s product %s (%s)", len(keys), srcName, product, strings.Join(keys, " "))}
	}
	return tilt, keys[tilt-1], nil
}

// serveNewest serves the newest ref with no require. When ref is a volume
// still being written that has not reached the requested tilt, or the cut its
// product is drawn from (Level II velocity at the start of every volume), it
// serves the newest complete volume before it inside w instead, and the
// not-scanned 404 stands when there is none (issues #47, #48).
func (p *Pipeline) serveNewest(ctx context.Context, r Request, srcName string, src Source, rend Renderer, site sites.Site, product string, ref scan.Ref, opts scan.RenderOptions, floor float64, format string, w window) (Response, error) {
	resp, err := p.serveRef(ctx, r, src, rend, ref, opts, floor, format)
	if err == nil || !tiltNotReached(ref, err) {
		return resp, err
	}
	cand, serr := p.stepBackRef(ctx, srcName, src, site, product, ref, w)
	if serr != nil {
		return Response{}, serr
	}
	if cand == nil {
		return Response{}, err
	}
	return p.serveRef(ctx, r, src, rend, *cand, opts, floor, format)
}

// tiltNotReached reports whether err says ref, a volume still being written,
// has not scanned the requested tilt yet.
func tiltNotReached(ref scan.Ref, err error) bool {
	return !ref.Complete && errors.Is(err, scan.ErrTiltNotScanned)
}

// maxUnscanned bounds the not-scanned memo. A snapshot ages out of use within
// a volume (about 5 minutes), so the memo is simply emptied when full.
const maxUnscanned = 256

// unscannedKey names one snapshot of a volume at one tilt: whether it holds
// the tilt depends on nothing else.
func unscannedKey(ref scan.Ref) string {
	return strings.Join([]string{ref.Source, ref.Site.Code, ref.Product, ref.Identity, locatorTag(ref), fmt.Sprintf("t%d", ref.Tilt)}, "|")
}

// unscanned is the remembered not-scanned error of ref's snapshot at its
// tilt, or nil. Remembering it spares every later request for that snapshot
// a download and a decode in a queue slot; a new chunk is a new snapshot,
// tried again (issue #47). Tilt 1 is remembered too: a product's cut can be
// missing there (issue #48).
func (p *Pipeline) unscanned(ref scan.Ref) error {
	if ref.Complete {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.notScanned[unscannedKey(ref)]
}

// markUnscanned remembers that ref's snapshot has not reached its tilt.
func (p *Pipeline) markUnscanned(ref scan.Ref, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.notScanned) >= maxUnscanned {
		clear(p.notScanned)
	}
	p.notScanned[unscannedKey(ref)] = err
}

// serveRef serves one ref at the request's tilt under its own options and
// floor: the
// caller's Fresh, then the cache lookup, then a render flight on a miss. The
// no-require path and every rung of the require ladder share it.
func (p *Pipeline) serveRef(ctx context.Context, r Request, src Source, rend Renderer, ref scan.Ref, opts scan.RenderOptions, floor float64, format string) (Response, error) {
	ref.Tilt = r.Tilt
	if err := p.unscanned(ref); err != nil {
		return Response{}, err
	}
	resp, err := p.serveTiltRef(ctx, r, src, rend, ref, opts, floor, format)
	if err != nil && tiltNotReached(ref, err) {
		p.markUnscanned(ref, err)
	}
	return resp, err
}

// serveTiltRef is serveRef once the tilt is set and the snapshot is not known
// to lack it.
func (p *Pipeline) serveTiltRef(ctx context.Context, r Request, src Source, rend Renderer, ref scan.Ref, opts scan.RenderOptions, floor float64, format string) (Response, error) {
	ovs, err := p.matchOverlays(ctx, r.Overlays, ref)
	if err != nil {
		return Response{}, err
	}
	key := cacheKey(ref, format, opts, floor) + overlayKey(ovs)
	v := p.validator(key, r.Require)
	e, hit := p.cache.Get(key)
	// An archive object's completeness is in the file (at= design §4.4), and
	// final needs it, so an uncached archive ref is rendered before Fresh is
	// asked; the caller compares its validator afterwards.
	// A NotModified miss renders nothing, so it leaves the require ladder's
	// full-sweep memory (recordFull) as it was: a later require=sweep request
	// may step back through History instead. Accepted: that costs a listing,
	// never a wrong answer.
	if r.Fresh != nil && (hit || !ref.Archive) && r.Fresh(v) {
		resp := Response{MediaType: rend.MediaType()}
		if hit {
			resp = p.hitResponse(e, rend, ref)
			resp.Payload = nil
		}
		resp.Validator, resp.NotModified = v, true
		return resp, nil
	}
	if hit {
		resp := p.hitResponse(e, rend, ref)
		resp.Validator = v
		return resp, nil
	}
	resp, err := p.renderMiss(ctx, src, rend, ref, opts, floor, key, ovs)
	resp.Validator = v
	return resp, err
}

// validator is Response.Validator for the payload under key served for rq.
func (p *Pipeline) validator(key string, rq scan.Require) string {
	return strings.Join([]string{key, "q" + string(rq), p.version, p.cfgSum}, "|")
}

// configSum is a short digest of cfg. Settings change rendered bytes without
// changing a cache key (colour scale, clutter floors, GeoJSON levels, basemap
// layers), so every setting is folded in: a setting that does not draw costs
// clients one full download after it changes, a missing one would serve them
// stale bytes. Config holds only values, so %+v prints the same in every
// process.
func configSum(cfg config.Config) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%+v", cfg))
	return hex.EncodeToString(sum[:8])
}

// renderMiss joins (or starts) the render flight for key. The flight admits,
// re-checks the cache, downloads, decodes and renders under the service root
// context; this caller waits on its own ctx and leaves alone (design §6.1).
func (p *Pipeline) renderMiss(ctx context.Context, src Source, rend Renderer, ref scan.Ref, opts scan.RenderOptions, floor float64, key string, ovs []overlayMatch) (Response, error) {
	fl, ch := p.flights.join(p.root, key, p.cfg.RenderQueueTimeout+renderFlightGrace, p.flightWork(src, rend, ref, opts, floor, key, ovs)) //nolint:contextcheck // flights derive from the service root context (design §6.1)
	defer p.flights.leave(key, fl)
	select {
	case res := <-ch:
		if res.Err != nil {
			return Response{}, envelope(res.Err)
		}
		resp, _ := res.Val.(Response)
		return resp, nil
	case <-ctx.Done():
		return Response{}, p.flights.ended(fl, ctx.Err())
	}
}

// flightWork is the body of a render flight: admit, re-check the cache, render.
func (p *Pipeline) flightWork(src Source, rend Renderer, ref scan.Ref, opts scan.RenderOptions, floor float64, key string, ovs []overlayMatch) flightFunc {
	return func(ctx context.Context, admitted func()) (Response, error) {
		release, err := p.queue.Admit(ctx)
		if err != nil {
			return Response{}, err
		}
		defer release()
		admitted()
		// Cancelled between admission and the mark: the last waiter left first.
		if err := ctx.Err(); err != nil {
			return Response{}, err
		}
		// A render that finished while this flight queued is not repeated.
		if e, hit := p.cache.Get(key); hit {
			return p.hitResponse(e, rend, ref), nil
		}
		e, err := p.renderWork(ctx, src, rend, ref, opts, floor, key, ovs)
		if err != nil {
			return Response{}, err
		}
		return Response{Payload: e.Payload, Metadata: e.Metadata, MediaType: e.MediaType, Spans360: e.Spans360}, nil
	}
}

// hitResponse serves a cached entry with its age recomputed.
func (p *Pipeline) hitResponse(e cache.Entry, rend Renderer, ref scan.Ref) Response {
	e.Metadata.DataAgeSeconds = p.dataAge(ref)
	return Response{Payload: e.Payload, Metadata: e.Metadata, MediaType: rend.MediaType(), CacheHit: true, Spans360: e.Spans360}
}

// renderWork is the expensive part, run only while a worker is held: the
// download and decode are inside the queue's bound along with the render. It
// caches the result. The matched overlays are loaded there too, and reported
// in the metadata.
func (p *Pipeline) renderWork(ctx context.Context, src Source, rend Renderer, ref scan.Ref, opts scan.RenderOptions, floor float64, key string, ovs []overlayMatch) (cache.Entry, error) {
	raw, err := src.Fetcher.Download(ctx, ref)
	if err != nil {
		return cache.Entry{}, err
	}
	d, err := src.Fetcher.Decode(ctx, raw, ref)
	if err != nil {
		return cache.Entry{}, err
	}
	// Between decode and render, so every format sees the same gates and the
	// bbox keeps describing one data extent per scan.
	render.ClipToRange(d, p.cfg.RangeLimitKM)
	excluded, floors, err := p.mask(ctx, d, rend, ref, floor)
	if err != nil {
		return cache.Entry{}, err
	}
	opts.Floors = floors
	statuses, err := loadOverlays(ctx, ovs, &opts)
	if err != nil {
		return cache.Entry{}, err
	}
	payload, bbox, err := rend.Render(ctx, d, excluded, opts)
	if err != nil {
		return cache.Entry{}, err
	}
	if len(payload) > p.cfg.MaxPayloadBytes {
		// Reject rather than truncate, and never cache it.
		return cache.Entry{}, &scan.Error{Code: scan.Internal, Detail: "rendered payload exceeds the configured limit"}
	}
	md := scan.NewMetadata(d, rend.Name(), bbox, p.dataAge(ref), p.version)
	md.Overlays = settledStatuses(statuses)
	e := cache.Entry{Payload: payload, Metadata: md, MediaType: rend.MediaType(), Spans360: d.Spans360()}
	p.cache.Set(key, e)
	// An archive ref is a past volume; rung 2 remembers only the live feed
	// (design §4.5), and only the lowest tilt, whose snapshots it keys.
	if e.Spans360 && !ref.Archive && ref.Tilt == 0 {
		p.recordFull(ref)
	}
	return e, nil
}

// mask builds the excluded mask of d and returns the floors it was built
// with. A reflectivity product gets the clutter filter: the PNG's floor is
// the deployment-wide display cut, the GeoJSON floor a data floor, per
// request. The renderer is told those floors, so the GeoJSON one can tell a
// gate excluded only by the dBZ floor from the rest. Any other product is
// masked only where it has no data: a dBZ floor or an RHO cut means nothing
// for velocity, and would hide the low correlation coefficient of debris
// (issue #48). Its floors are nil.
func (p *Pipeline) mask(ctx context.Context, d *scan.DecodedScan, rend Renderer, ref scan.Ref, floor float64) ([]bool, *scan.MaskFloors, error) {
	if inCatalogue(ref.RequestedProduct) {
		excluded, err := clutter.Mask(ctx, d, 0, 0, 0, false)
		return excluded, nil, err
	}
	minDBZ := p.cfg.Style.ClutterMinDBZ
	if rend.AcceptsMinDBZ() {
		minDBZ = floor
	}
	excluded, err := clutter.Mask(ctx, d, minDBZ, p.cfg.Style.ClutterMinRhoHV, p.cfg.Style.DespeckleSize, p.cfg.Style.ClutterFilter)
	if err != nil {
		return nil, nil, err
	}
	return excluded, &scan.MaskFloors{MinDBZ: minDBZ, MinRHO: p.cfg.Style.ClutterMinRhoHV}, nil
}

// inCatalogue reports whether name is a product beyond reflectivity.
func inCatalogue(name string) bool {
	_, ok := catalog.Lookup(name)
	return ok
}

// RenderIdle is the pre-render entry (design §6.9, §6.11): it renders ref with
// the default options only when the queue is entirely idle, and never starts
// or joins a flight. rendered is false when the queue was busy; when the
// payload was already cached after admission, rendered is true and spans360
// comes from that entry.
func (p *Pipeline) RenderIdle(ctx context.Context, ref scan.Ref, format string) (rendered, spans360 bool, err error) {
	rend, ok := p.renderers[format]
	if !ok {
		return false, false, p.unknownFormat()
	}
	src, ok := p.sources[ref.Source]
	if !ok {
		return false, false, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("source %q is not configured", ref.Source)}
	}
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	release, ok := p.queue.AdmitIdle()
	if !ok {
		return false, false, nil
	}
	defer release()
	opts, floor := scan.DefaultRenderOptions(), p.cfg.GeoJSONMinDBZ
	key := cacheKey(ref, format, opts, floor)
	if e, hit := p.cache.Get(key); hit {
		return true, e.Spans360, nil
	}
	// Once admitted the render is the service's, as an on-demand flight is: it
	// runs under the root context with the flight deadline, so the poller
	// stopping mid-render neither abandons it nor lets it run unbounded
	// (design §6.1, D22).
	rctx, cancel := context.WithTimeout(p.root, p.cfg.RenderQueueTimeout+renderFlightGrace)
	defer cancel()
	e, err := p.renderWork(rctx, src, rend, ref, opts, floor, key, nil) //nolint:contextcheck // pre-renders run under the service root context (design §6.1)
	if err != nil {
		return false, false, err
	}
	return true, e.Spans360, nil
}

func (p *Pipeline) resolveSource(name string) (Source, error) {
	if !slices.Contains(SourceNames(), name) {
		return Source{}, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("source must be one of %v", SourceNames())}
	}
	src, ok := p.sources[name]
	if !ok {
		return Source{}, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("source %q is not configured", name)}
	}
	return src, nil
}

// Formats lists the names of the configured renderers, sorted: the valid
// values of the format parameter.
func (p *Pipeline) Formats() []string { return slices.Sorted(maps.Keys(p.renderers)) }

func (p *Pipeline) unknownFormat() error {
	return &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("format must be one of %v", p.Formats())}
}

// rejectUnsupported fails loud rather than silently ignoring a caller's
// options: PNG-only parameters on a renderer without view options, and
// min_dbz on one that has no per-request floor.
func rejectUnsupported(rend Renderer, format string, r Request) error {
	if !rend.AcceptsViewOptions() && len(r.SuppliedPNGParams) > 0 {
		names := slices.Sorted(slices.Values(r.SuppliedPNGParams))
		return &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("%v are not supported for format %q", names, format)}
	}
	if r.MinDBZ != nil && !rend.AcceptsMinDBZ() {
		return &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("[min_dbz] is not supported for format %q", format)}
	}
	return nil
}

// dataAge is the seconds since the scan was uploaded, clamped at zero: the
// clamp absorbs sub-second skew between this clock and S3's.
func (p *Pipeline) dataAge(ref scan.Ref) float64 {
	return max(0, p.now().Sub(ref.UploadedAt).Seconds())
}

// viewPreset is a named framing: a centre and a range.
type viewPreset struct{ lat, lon, rangeKM float64 }

// resolveView returns the preset for a site (3-char or ICAO, any case) and
// view name, or false when there is none. ATX/metro centres on downtown
// Seattle at 70 km, which covers the Puget Sound conurbation.
func resolveView(site, view string) (viewPreset, bool) {
	views := map[[2]string]viewPreset{
		{"ATX", "metro"}: {lat: 47.61, lon: -122.33, rangeKM: 70},
	}
	code := strings.ToUpper(strings.TrimSpace(site))
	code = code[max(0, len(code)-3):]
	v, ok := views[[2]string{code, strings.ToLower(view)}]
	return v, ok
}

// applyView resolves a named view into concrete centre and range, so the cache
// key folds in the resolved values: two requests that land on the same view
// share an entry. An unknown view is not an error; it falls back to the
// radar-centred default.
func applyView(site sites.Site, opts scan.RenderOptions) scan.RenderOptions {
	if opts.View == "" {
		return opts
	}
	preset, ok := resolveView(site.Code, opts.View)
	opts.View = ""
	if ok {
		lat, lon := preset.lat, preset.lon
		opts.CenterLat, opts.CenterLon, opts.RangeKM = &lat, &lon, preset.rangeKM
	}
	return opts
}

// cacheKey is the identity of one rendered payload: the fields of the Python
// _cache_key, in its order. The encoding is absent on purpose (raw and base64
// share a payload); the requested product, the locator length (a growing
// Level II volume is a different payload) and the floor are present. A tilt
// adds a last field, so a request without one keeps the key it had before
// tilts (issue #47).
func cacheKey(ref scan.Ref, format string, opts scan.RenderOptions, minDBZ float64) string {
	coord := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.3f", *v)
	}
	fields := []string{
		ref.Source,
		ref.Site.Code,
		ref.Product,
		ref.RequestedProduct,
		format,
		ref.Identity,
		locatorTag(ref),
		fmt.Sprintf("%dx%d", opts.Width, opts.Height),
		fmt.Sprintf("r%.1f", opts.RangeKM),
		fmt.Sprintf("c%s,%s", coord(opts.CenterLat), coord(opts.CenterLon)),
		fmt.Sprintf("m%.1f", minDBZ),
	}
	if ref.Tilt > 0 {
		fields = append(fields, fmt.Sprintf("t%d", ref.Tilt))
	}
	// Auto, the default, adds nothing, so every other key stays as it was.
	if k := opts.TrackLimit.Key(); k != "" {
		fields = append(fields, "l"+k)
	}
	if k := opts.ProbMin.Key(); k != "" {
		fields = append(fields, "p"+k)
	}
	return strings.Join(fields, "|")
}

// locatorTag is the cache-key field for the locator: n<len> for a chunks or
// Level III ref, a<len> for an archive ref, so an archive object never shares
// a payload with a chunks snapshot of the same identity (design §4.5).
func locatorTag(ref scan.Ref) string {
	if ref.Archive {
		return fmt.Sprintf("a%d", len(ref.Locator))
	}
	return fmt.Sprintf("n%d", len(ref.Locator))
}

// isDefaultOptions reports whether resolved options equal the render
// defaults, by value (a default written out is still the default).
func isDefaultOptions(o scan.RenderOptions) bool {
	d := scan.DefaultRenderOptions()
	return o.Width == d.Width && o.Height == d.Height && o.RangeKM == d.RangeKM &&
		o.CenterLat == nil && o.CenterLon == nil && o.View == ""
}

// publishedRef returns the scan the poller published for this request's
// target, or nil when the request must discover. It applies only to requests
// the poller renders: default options, the source's default product and no
// per-request floor; and only while the target was confirmed within the
// staleness bound (design §6.9).
func (p *Pipeline) publishedRef(source string, src Source, site sites.Site, product, format string, opts scan.RenderOptions, minDBZ *float64) *scan.Ref {
	if minDBZ != nil || product != src.DefaultProduct || !isDefaultOptions(opts) {
		return nil
	}
	p.mu.Lock()
	e, ok := p.pub[pubKey{site: site.Code, source: source, product: product, format: format}]
	p.mu.Unlock()
	if !ok || e.ref == nil || p.now().Sub(e.confirmed) > p.stalenessBound() {
		return nil
	}
	return e.ref
}

// stalenessBound is how long after its last confirmation a target's published
// scan is still used: the re-render interval plus two poll intervals, plus one
// interval per additional target.
func (p *Pipeline) stalenessBound() time.Duration {
	extra := time.Duration(max(len(p.cfg.PrewarmTargets), 1) - 1)
	return p.cfg.PrewarmMinRerender + 2*p.cfg.PrewarmInterval + extra*p.cfg.PrewarmInterval
}

// Status reports, for a scan and format rendered with the default options,
// whether its payload is cached, whether a render of it is in flight, and the
// cached sweep's Spans360.
func (p *Pipeline) Status(ref scan.Ref, format string) (cached, inFlight, spans360 bool) {
	key := cacheKey(ref, format, scan.DefaultRenderOptions(), p.cfg.GeoJSONMinDBZ)
	e, ok := p.cache.Get(key)
	return ok, p.flights.has(key), ok && e.Spans360
}

// Record tells the pipeline what the poller learned about target t at time at.
// It always confirms the target; when published is true it also replaces the
// target's published scan with ref. The target's product is its source's
// default (design §6.9).
func (p *Pipeline) Record(t config.Target, ref *scan.Ref, at time.Time, published bool) {
	src, ok := p.sources[t.Source]
	if !ok {
		return
	}
	key := pubKey{site: t.Site.Code, source: t.Source, product: src.DefaultProduct, format: t.Format}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.pub[key]
	e.confirmed = at
	if published && ref != nil {
		cp := *ref
		e.ref = &cp
	}
	p.pub[key] = e
}

// PublishedAges returns, per (site, source, format), the age at now of the
// scan each target last published. Targets with nothing published are absent.
func (p *Pipeline) PublishedAges(now time.Time) map[[3]string]float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[[3]string]float64, len(p.pub))
	for k, e := range p.pub {
		if e.ref != nil {
			out[[3]string{k.site, k.source, k.format}] = max(0, now.Sub(e.ref.UploadedAt).Seconds())
		}
	}
	return out
}
