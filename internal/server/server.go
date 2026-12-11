package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/jacaudi/radar/internal/metrics"
	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/scan"
)

// defaultDeadline bounds one handler: just under the 60 s client timeout, so
// the client reads the envelope instead of timing out.
const defaultDeadline = 50 * time.Second

// apiDescription is the OpenAPI description (design §6.7.2).
const apiDescription = "Latest NEXRAD radar scans as PNG images or GeoJSON isobands.\n\n" +
	`Every error is {"error": <code>, "detail": <text>} with a code from unknown_site, ` +
	"unsupported, no_recent_scan, decode_failed, queue_full and internal.\n\n" +
	"PNG basemap coverage: the basemap layers cover lon -180..-50, lat 5..75 (CONUS, Alaska, " +
	"Hawaii, Puerto Rico, southern Canada, northern Mexico) and lon 135..155, lat 5..25 (Guam). " +
	"center_lat and center_lon accept any point on Earth, but a view outside those coverage " +
	"boxes renders without basemap layers: water background, radar echoes and furniture only."

// settings is what the options configure.
type settings struct {
	deadline time.Duration
	hook     func(ctx context.Context, rec AccessRecord)
}

func defaultSettings() settings {
	return settings{deadline: defaultDeadline, hook: func(context.Context, AccessRecord) {}}
}

// Option configures New.
type Option func(*settings)

// WithHandlerDeadline bounds every request's context. The default is 50 s.
func WithHandlerDeadline(d time.Duration) Option {
	return func(s *settings) { s.deadline = d }
}

// service holds what the handlers share.
type service struct {
	p       *pipeline.Pipeline
	ready   http.Handler
	m       *metrics.Instruments
	version string
	started time.Time
	st      settings
}

// requestKey carries the request's *AccessRecord through the context, so the
// resolver, the handler and the Huma transformer can fill it in.
type requestKey struct{}

// New builds the HTTP handler. ready serves /ready; nil answers 503
// not_ready with no checks. The first call per process installs the Huma
// error overrides.
func New(p *pipeline.Pipeline, ready http.Handler, m *metrics.Instruments, version string, opts ...Option) http.Handler {
	installOverrides()
	st := defaultSettings()
	for _, o := range opts {
		o(&st)
	}
	s := &service{p: p, ready: ready, m: m, version: version, started: time.Now(), st: st}

	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("radar", version)
	cfg.Info.Description = apiDescription
	cfg.CreateHooks = nil // no $schema member in any body
	cfg.Formats = map[string]huma.Format{"application/json": huma.DefaultJSONFormat}
	cfg.DefaultFormat = "application/json"
	cfg.DocsRenderer = huma.DocsRendererScalar // design §6.4
	cfg.Transformers = append(cfg.Transformers, recordCode)
	api := humago.New(mux, cfg)
	s.registerHealth(api)
	s.registerReady(api)
	s.registerScan(api)
	return s.guard(mux)
}

// guard is the outermost handler: it recovers panics, answers the router's
// own 404 and 405 in the envelope, and hands every request's record to the
// access hook exactly once, after the response.
func (s *service) guard(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		scanPath := isScanPath(r.URL.Path)
		if scanPath {
			allowCrossOrigin(w.Header())
		}
		tw := &trackWriter{ResponseWriter: w, noStoreErrors: scanPath}
		rec := &AccessRecord{Method: r.Method, Path: r.URL.Path}
		defer func() { //nolint:contextcheck // the hook gets the request's own context, r.Context()
			v := recover()
			abort := v == http.ErrAbortHandler //nolint:errorlint // the sentinel is compared by identity, as net/http does
			if v != nil && !abort {
				// The path stays out of the cause: it is client input, and the
				// access line already carries it, cut to size.
				rec.Cause = fmt.Errorf("panic: %v\n%s", v, debug.Stack())
				rec.Code = scan.Internal
				if !tw.wrote {
					writeEnvelope(tw, newAPIError(scan.Internal, internalDetail))
				}
			}
			rec.Status, rec.Bytes, rec.Duration = tw.statusCode(), tw.bytes, time.Since(started)
			s.st.hook(r.Context(), *rec)
			if abort {
				panic(v)
			}
		}()
		r2 := r.WithContext(context.WithValue(r.Context(), requestKey{}, rec))
		if _, pattern := mux.Handler(r2); pattern == "" {
			if s.routerMiss(tw, r2, mux) {
				return
			}
		}
		mux.ServeHTTP(tw, r2)
	})
}

// routerMiss answers the mux's own 404 and 405 in the envelope with the
// router's status (app.py:86-103: an unknown route is not an unknown site).
// It reports false for anything else, such as a redirect, which the mux
// answers itself.
func (*service) routerMiss(w http.ResponseWriter, r *http.Request, mux *http.ServeMux) bool {
	h, _ := mux.Handler(r)
	probe := &statusProbe{header: http.Header{}}
	h.ServeHTTP(probe, r)
	if probe.status != http.StatusNotFound && probe.status != http.StatusMethodNotAllowed {
		return false
	}
	if allow := probe.header.Get("Allow"); allow != "" {
		w.Header().Set("Allow", allow)
	}
	e := newAPIError(scan.Unsupported, http.StatusText(probe.status))
	e.status = probe.status
	if rec := recordOf(r.Context()); rec != nil {
		rec.Code = e.Code
	}
	writeEnvelope(w, e)
	return true
}

// statusProbe captures a handler's status and headers and drops its body.
type statusProbe struct {
	header http.Header
	status int
}

func (p *statusProbe) Header() http.Header { return p.header }

func (p *statusProbe) Write(b []byte) (int, error) { return len(b), nil }

func (p *statusProbe) WriteHeader(status int) { p.status = status }

// allowCrossOrigin lets a page on any origin read a /v1/scan response,
// whatever its status, and its X-Radar-Metadata and ETag (issue #51). * needs
// no Vary: Origin, which an echoed origin would (Fetch, HTTP responses;
// MDN, Access-Control-Allow-Origin); requests carry no credentials. Only
// the CORS-safelisted response headers are readable without the expose list.
// A plain GET with no custom header is not preflighted, so there is no
// OPTIONS handler.
func allowCrossOrigin(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "X-Radar-Metadata, ETag")
}

// isScanPath reports whether path is under /v1/scan, routed or not.
func isScanPath(path string) bool {
	return path == "/v1/scan" || strings.HasPrefix(path, "/v1/scan/")
}

// trackWriter notes whether the response has started, so a panic after the
// headers went out does not write a second envelope, and records the status
// and body size for the access record. With noStoreErrors it marks every
// 4xx and 5xx Cache-Control: no-store, whoever wrote it: a cached
// no_recent_scan would hide the scan that arrives seconds later (RFC 9110
// §15.1 lets a cache keep a 404 without a directive; RFC 9111 §5.2.2.5).
type trackWriter struct {
	http.ResponseWriter

	noStoreErrors bool
	wrote         bool
	status        int   // the first status written; net/http ignores later ones
	bytes         int64 // body bytes the handler wrote
}

func (w *trackWriter) WriteHeader(status int) {
	if w.noStoreErrors && status >= http.StatusBadRequest && !w.wrote {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.wrote = true
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *trackWriter) Write(b []byte) (int, error) {
	w.wrote = true
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	if err != nil {
		return n, fmt.Errorf("server: write response: %w", err)
	}
	return n, nil
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *trackWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// statusCode is the status the response carried: the first one written, or
// 200 when the handler wrote only a body (net/http's implicit status).
func (w *trackWriter) statusCode() int {
	if w.status == 0 && w.wrote {
		return http.StatusOK
	}
	return w.status
}

// healthBody is app.py:118-125.
type healthBody struct {
	Status        string  `json:"status"`
	Version       string  `json:"version"`
	UptimeSeconds float64 `json:"uptime_seconds"`
}

type healthOutput struct{ Body healthBody }

func (s *service) registerHealth(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "health",
		Method:      http.MethodGet,
		Path:        "/health",
		Summary:     "Liveness",
		Description: "Liveness only. Touches no dependency and performs no I/O.",
	}, func(context.Context, *struct{}) (*healthOutput, error) {
		up := time.Since(s.started).Seconds()
		return &healthOutput{Body: healthBody{Status: "ok", Version: s.version, UptimeSeconds: float64(int64(up*1000+0.5)) / 1000}}, nil
	})
}

// notReadyDoc is the document /ready answers when no readiness handler is
// wired (app.py:141-146): an empty list of checks, which a nil slice would
// encode as null.
func (s *service) notReadyDoc() []byte {
	version, err := json.Marshal(s.version)
	if err != nil { // a string cannot fail to marshal
		version = []byte(`""`)
	}
	return []byte(`{"status":"not_ready","version":` + string(version) + `,"checks":[]}`)
}

func (s *service) registerReady(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "ready",
		Method:      http.MethodGet,
		Path:        "/ready",
		Summary:     "Readiness",
		Description: "Readiness with every upstream dependency enumerated: 200 when the replica should " +
			"receive traffic, 503 with the same document when not. Never cached.",
		Responses: map[string]*huma.Response{
			"200": {Description: "Ready"},
			"503": {Description: "Not ready"},
		},
	}, func(context.Context, *struct{}) (*huma.StreamResponse, error) {
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			r, w := humago.Unwrap(hctx)
			// A cached readiness answer is worse than none (app.py:153).
			w.Header().Set("Cache-Control", "no-store")
			if s.ready == nil {
				body := s.notReadyDoc()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write(body) //nolint:errcheck // the client may be gone; there is nothing to do with a failed write
				return
			}
			s.ready.ServeHTTP(w, r)
		}}, nil
	})
}
