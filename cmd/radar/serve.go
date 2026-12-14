package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jacaudi/radar/internal/cache"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/metrics"
	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/prewarm"
	"github.com/jacaudi/radar/internal/probsevere"
	"github.com/jacaudi/radar/internal/queue"
	"github.com/jacaudi/radar/internal/readiness"
	"github.com/jacaudi/radar/internal/render/geojson"
	"github.com/jacaudi/radar/internal/render/png"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/server"
	"github.com/jacaudi/radar/internal/source/level2"
	"github.com/jacaudi/radar/internal/source/level3"
)

const (
	mib = 1024 * 1024

	// perRenderBytes is the resident memory one render may need, for the
	// startup footprint line (main.py used 250 MiB for matplotlib). It is
	// BenchmarkRenderStorm's largest B/op (46,570,744, about 44.4 MiB, with
	// GOMAXPROCS=4) rounded up to a multiple of 50 MiB (Task 29, Step 3).
	perRenderBytes = 50 * mib

	// shortQueueTimeout is the queue wait below which a single worker is a
	// configuration smell: one slow render makes every other request time out.
	shortQueueTimeout = 5 * time.Second
)

// Server timeouts (design §7): ReadHeader, Read, Write, Idle.
const (
	apiReadHeaderTimeout = 5 * time.Second
	apiReadTimeout       = 10 * time.Second
	apiWriteTimeout      = 55 * time.Second
	adminWriteTimeout    = 10 * time.Second
	idleTimeout          = 120 * time.Second

	// handlerDeadline bounds each API request's context so a request that runs
	// out of time answers with its envelope before the server's write timeout
	// cuts the connection (design §6.1).
	handlerDeadline = apiWriteTimeout - 5*time.Second
)

// serveParams is everything serve needs: the two listeners and handlers, the
// background loops, and the three shutdown steps it sequences.
type serveParams struct {
	API, Admin                 http.Handler
	APIListener, AdminListener net.Listener
	Drain                      func() // marks the service not ready
	Sleep                      func(d time.Duration)
	DrainWait, ShutdownTimeout time.Duration
	HandlerDeadline            time.Duration                     // the API handlers' request deadline
	Background                 []func(ctx context.Context) error // run until the poller context ends
	CancelRoot                 context.CancelFunc
}

// serve runs both servers and the background loops until ctx is cancelled
// (SIGTERM, SIGINT) or a server fails, then shuts down per go-standards
// §13.1: mark not ready, wait for the drain, stop the poller, stop accepting
// and let in-flight requests finish within ShutdownTimeout, cancel the root
// context. It returns nil after a clean shutdown.
func serve(ctx context.Context, p serveParams) error {
	pollCtx, stopPoll := context.WithCancel(context.WithoutCancel(ctx))
	defer stopPoll()
	defer p.CancelRoot()

	api := newServer(p.API, apiWriteTimeout)
	admin := newServer(p.Admin, adminWriteTimeout)
	g, gctx := errgroup.WithContext(context.WithoutCancel(ctx))
	for _, s := range []struct {
		srv *http.Server
		ln  net.Listener
	}{{api, p.APIListener}, {admin, p.AdminListener}} {
		g.Go(func() error {
			if err := s.srv.Serve(s.ln); !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("serve %s: %w", s.ln.Addr(), err)
			}
			return nil
		})
	}
	for _, bg := range p.Background {
		g.Go(func() error { return bg(pollCtx) })
	}
	g.Go(func() error {
		select {
		case <-ctx.Done():
		case <-gctx.Done():
		}
		p.Drain()
		p.Sleep(p.DrainWait)
		stopPoll()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.ShutdownTimeout)
		defer cancel()
		var errs []error
		for _, s := range []*http.Server{api, admin} {
			if err := s.Shutdown(sctx); err != nil {
				errs = append(errs, fmt.Errorf("shutdown: %w", err))
			}
		}
		// Root-context work (flights, a pre-render in progress) is bounded by
		// the drain plus the shutdown timeout, not by its own deadline.
		p.CancelRoot()
		return errors.Join(errs...)
	})
	return g.Wait()
}

func newServer(h http.Handler, writeTimeout time.Duration) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: apiReadHeaderTimeout,
		ReadTimeout:       apiReadTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}
}

// serveCommand loads the configuration, wires the service and serves until
// ctx ends. A bad environment, a failed wiring or a failed listen is returned.
func serveCommand(ctx context.Context, lookup func(string) (string, bool), stdout io.Writer) error {
	cfg, err := loadConfig(lookup, runtime.GOMAXPROCS(0))
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	if setMemLimit(lookup) {
		logger.DebugContext(ctx, "memory limit set from the cgroup", "percent", memLimitPercent)
	}
	logStartup(ctx, logger, cfg)

	rootCtx, cancelRoot := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRoot()
	p, err := build(rootCtx, cfg, logger)
	if err != nil {
		return fmt.Errorf("startup: %w", err)
	}
	p.CancelRoot = cancelRoot
	var lc net.ListenConfig
	if p.APIListener, err = lc.Listen(ctx, "tcp", ":"+strconv.Itoa(cfg.Port)); err != nil {
		return fmt.Errorf("listen on port %d: %w", cfg.Port, err)
	}
	if p.AdminListener, err = lc.Listen(ctx, "tcp", ":"+strconv.Itoa(cfg.AdminPort)); err != nil {
		return errors.Join(fmt.Errorf("listen on admin port %d: %w", cfg.AdminPort, err), p.APIListener.Close())
	}
	logger.InfoContext(ctx, "listening", "version", version, "port", cfg.Port, "admin_port", cfg.AdminPort)
	if err := serve(ctx, p); err != nil {
		return err
	}
	logger.InfoContext(ctx, "shutdown complete")
	return nil
}

// logStartup keeps main.py's footprint arithmetic and its single-worker
// warning.
func logStartup(ctx context.Context, logger *slog.Logger, cfg config.Config) {
	worst := (int64(cfg.CacheMaxBytes) + int64(cfg.RenderWorkers)*perRenderBytes) / mib
	logger.InfoContext(ctx, "startup footprint (size the container limit above this)",
		"cache_max_bytes", cfg.CacheMaxBytes,
		"render_workers", cfg.RenderWorkers,
		"per_render_bytes", perRenderBytes,
		"worst_case_resident_mb", worst,
	)
	if cfg.RenderWorkers == 1 && cfg.RenderQueueTimeout < shortQueueTimeout {
		logger.WarnContext(ctx, "one render worker with a short queue timeout: one slow render makes other requests time out",
			"render_workers", cfg.RenderWorkers,
			"render_queue_timeout", cfg.RenderQueueTimeout.String(),
		)
	}
}

// build wires every package. ctx is the service root context the pipeline's
// shared flights run under (serve cancels it last); the hooks log under it.
func build(ctx context.Context, cfg config.Config, logger *slog.Logger) (serveParams, error) {
	inst, metricsHandler, err := metrics.New()
	if err != nil {
		return serveParams{}, fmt.Errorf("metrics: %w", err)
	}
	payloads, err := cache.New(int64(cfg.CacheMaxBytes), cfg.CacheMaxEntries)
	if err != nil {
		return serveParams{}, fmt.Errorf("cache: %w", err)
	}
	renderQueue, err := queue.New(cfg.RenderWorkers, cfg.RenderQueueDepth, cfg.RenderQueueTimeout)
	if err != nil {
		return serveParams{}, fmt.Errorf("render queue: %w", err)
	}
	pngRenderer, err := png.New(cfg.Style, version)
	if err != nil {
		return serveParams{}, fmt.Errorf("png renderer: %w", err)
	}
	levels := make([]float64, 0, len(cfg.DBZLevelValues()))
	for _, v := range cfg.DBZLevelValues() {
		levels = append(levels, float64(v))
	}
	geoRenderer := geojson.New(levels, cfg.GeoJSONDecimate, cfg.Style.VMin, cfg.Style.VMax)

	clientL2 := s3.New(cfg.S3BucketL2, cfg.AWSRegion)
	clientL3 := s3.New(cfg.S3BucketL3, cfg.AWSRegion)
	l2 := level2.New(clientL2, level2.WithArchive(s3.New(cfg.S3BucketL2Archive, cfg.AWSRegion)))
	l3 := level3.New(clientL3)
	clientMRMS := s3.New(cfg.S3BucketMRMS, cfg.AWSRegion)
	sources := map[string]pipeline.Source{
		scan.SourceL2: {Products: l2.Products(), DefaultProduct: l2.DefaultProduct(), Fetcher: l2},
		scan.SourceL3: {Products: l3.Products(), DefaultProduct: l3.DefaultProduct(), Fetcher: l3, Tilts: l3.Tilts},
	}
	renderers := map[string]pipeline.Renderer{pngRenderer.Name(): pngRenderer, geoRenderer.Name(): geoRenderer}
	pl := pipeline.New(ctx, cfg, version, sources, renderers, payloads, renderQueue, inst,
		pipeline.WithFallbackHook(func(source, site, reason string) {
			logger.WarnContext(ctx, "discovery fell back to the full search", "source", source, "site", site, "reason", reason)
		}),
		pipeline.WithOverlay(l3.StormTracks(), scan.OverlayStormTracks, scan.OverlayStormTrackHistory),
		pipeline.WithOverlay(probsevere.New(clientMRMS), scan.OverlayProbSevere))

	required := func(source string) bool { return slices.Contains(cfg.ReadyRequireSources, source) }
	monitor := readiness.New(cfg, version, renderQueue, []readiness.Check{
		readiness.SitesTable(),
		readiness.BasemapData(),
		readiness.SmokeRender(cfg, pngRenderer, geoRenderer),
		readiness.SmokeDecodeL2(required(scan.SourceL2)),
		readiness.S3("s3_l2", clientL2, required(scan.SourceL2)),
		readiness.S3("s3_l3", clientL3, required(scan.SourceL3)),
		// Only the ProbSevere overlay reads it: reported, never required.
		readiness.S3("s3_mrms", clientMRMS, false),
	},
		readiness.WithReadyHook(func() { logger.InfoContext(ctx, "readiness bootstrap complete") }),
		readiness.WithFailureHook(func(name string, err error) {
			logger.WarnContext(ctx, "readiness check failed", append([]any{"check", name}, errAttrs(err)...)...)
		}))
	if err := inst.RegisterObservables(metrics.Observables{
		Checks:        monitor.Samples,
		Queue:         renderQueue,
		Cache:         payloads,
		LabelsDropped: pngRenderer.LabelsDropped,
		PublishedAge:  pl.PublishedAges,
	}); err != nil {
		return serveParams{}, fmt.Errorf("observables: %w", err)
	}

	api := server.New(pl, monitor.Handler(), inst, version, server.WithHandlerDeadline(handlerDeadline), server.WithAccessHook(accessLog(logger)))
	admin := http.NewServeMux()
	admin.Handle("GET /metrics", metricsHandler)

	background := []func(context.Context) error{monitor.Run}
	if len(cfg.PrewarmTargets) > 0 {
		products := make(map[string]string, len(sources))
		for name, src := range sources {
			products[name] = src.DefaultProduct
		}
		rec := prewarmRecorder{metrics: inst, log: logger, ctx: ctx}
		background = append(background, func(ctx context.Context) error {
			return prewarm.Run(ctx, pl, cfg.PrewarmTargets, products, cfg.PrewarmInterval, cfg.PrewarmMinRerender, rec, time.Now)
		})
	}
	return serveParams{
		API:             api,
		Admin:           admin,
		HandlerDeadline: handlerDeadline,
		Drain:           monitor.SetDraining,
		Sleep:           time.Sleep,
		DrainWait:       cfg.ShutdownDrain,
		ShutdownTimeout: cfg.ShutdownTimeout,
		Background:      background,
	}, nil
}

// errAttrs are the log attributes of err: the error text, plus the S3 code
// and status when an S3 response is in its chain (scan.Error.Err carries it).
func errAttrs(err error) []any {
	attrs := append([]any{"error", err}, s3Attrs(err)...)
	if se, ok := errors.AsType[*scan.Error](err); ok {
		attrs = appendStrings(attrs, "code", string(se.Code))
	}
	return attrs
}

// s3Attrs are the S3 code and status when an S3 response is in err's chain;
// the code is left out when the response carried none.
func s3Attrs(err error) []any {
	if re, ok := errors.AsType[*s3.ResponseError](err); ok {
		return append(appendStrings(nil, "s3_code", re.Code), "s3_status", re.Status)
	}
	return nil
}

// prewarmRecorder counts the poller's attempts and logs its errors under the
// service root context.
type prewarmRecorder struct {
	metrics *metrics.Instruments
	log     *slog.Logger
	ctx     context.Context //nolint:containedctx // the Recorder interface carries no context; this is the service root
}

func (r prewarmRecorder) Prewarm(site, source, format, outcome string) {
	r.metrics.Prewarm(site, source, format, outcome)
}

func (r prewarmRecorder) Error(t config.Target, err error) {
	r.log.WarnContext(r.ctx, "prewarm failed", append([]any{"site", t.Site.Code, "source", t.Source, "format", t.Format}, errAttrs(err)...)...)
}
