package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/jacaudi/radar/internal/cache"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/metrics"
	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/prewarm"
	"github.com/jacaudi/radar/internal/queue"
	"github.com/jacaudi/radar/internal/render/geojson"
	"github.com/jacaudi/radar/internal/render/png"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/source/level2"
	"github.com/jacaudi/radar/internal/source/level3"
)

const (
	defaultMinutes = 10
	defaultTargets = "KATX:l2:png,TLX:l3:geojson"
)

func newPerfTurnoverCmd(lookup func(string) (string, bool)) *cobra.Command {
	var (
		minutes int
		targets string
	)
	cmd := &cobra.Command{
		Use:   "turnover",
		Short: "Run the pre-render poller against live storage and print the cache's size, entries and evictions per minute",
		Long: `Run the service's pipeline and pre-render poller in process against live
storage, and print the payload cache's bytes, entries and evictions once a
minute, plus how many renders the poller published.`,
		Example: "  radar perf turnover --minutes 10 --targets KATX:l2:png,TLX:l3:geojson",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if minutes < 1 {
				return usageError(fmt.Sprintf("--minutes must be at least 1, got %d", minutes))
			}
			return runTurnover(cmd.Context(), lookup, minutes, targets, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().IntVar(&minutes, "minutes", defaultMinutes, "how long to run")
	cmd.Flags().StringVar(&targets, "targets", defaultTargets, "pre-render targets, as PREWARM_TARGETS")
	return cmd
}

// outcomes counts the poller's published renders and reports its errors.
type outcomes struct {
	mu        sync.Mutex
	published int
	errLog    io.Writer
}

func (o *outcomes) Prewarm(_, _, _, outcome string) {
	if outcome != "published" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.published++
}

func (o *outcomes) Error(t config.Target, err error) {
	// Best effort: a failed diagnostic line must not stop the poller.
	_, _ = fmt.Fprintf(o.errLog, "prewarm %s:%s:%s failed: %v\n", t.Site.Code, t.Source, t.Format, err) //nolint:errcheck // diagnostics only
}

func (o *outcomes) snapshot() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.published
}

// rig is the in-process service the turnover run drives.
type rig struct {
	cfg      config.Config
	pl       *pipeline.Pipeline
	cache    *cache.Cache
	products map[string]string
}

func buildRig(ctx context.Context, lookup func(string) (string, bool), targets string, errw io.Writer) (*rig, error) {
	withTargets := func(key string) (string, bool) {
		if key == "PREWARM_TARGETS" {
			return targets, true
		}
		return lookup(key)
	}
	cfg, err := loadConfig(withTargets, runtime.GOMAXPROCS(0))
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	inst, _, err := metrics.New()
	if err != nil {
		return nil, fmt.Errorf("metrics: %w", err)
	}
	payloads, err := cache.New(int64(cfg.CacheMaxBytes), cfg.CacheMaxEntries)
	if err != nil {
		return nil, fmt.Errorf("cache: %w", err)
	}
	q, err := queue.New(cfg.RenderWorkers, cfg.RenderQueueDepth, cfg.RenderQueueTimeout)
	if err != nil {
		return nil, fmt.Errorf("render queue: %w", err)
	}
	pngRend, err := png.New(cfg.Style, version)
	if err != nil {
		return nil, fmt.Errorf("png renderer: %w", err)
	}
	levels := make([]float64, 0, len(cfg.DBZLevelValues()))
	for _, v := range cfg.DBZLevelValues() {
		levels = append(levels, float64(v))
	}
	geoRend := geojson.New(levels, cfg.GeoJSONDecimate, cfg.Style.VMin, cfg.Style.VMax)
	l2, l3 := level2.New(s3.New(cfg.S3BucketL2, cfg.AWSRegion)), level3.New(s3.New(cfg.S3BucketL3, cfg.AWSRegion))
	sources := map[string]pipeline.Source{
		scan.SourceL2: {Products: l2.Products(), DefaultProduct: l2.DefaultProduct(), Fetcher: l2},
		scan.SourceL3: {Products: l3.Products(), DefaultProduct: l3.DefaultProduct(), Fetcher: l3, Tilts: l3.Tilts},
	}
	logger := slog.New(slog.NewTextHandler(errw, nil))
	pl := pipeline.New(ctx, cfg, version, sources,
		map[string]pipeline.Renderer{pngRend.Name(): pngRend, geoRend.Name(): geoRend}, payloads, q, inst,
		pipeline.WithFallbackHook(func(source, site, reason string) {
			logger.WarnContext(ctx, "discovery fell back", "source", source, "site", site, "reason", reason)
		}))
	products := map[string]string{scan.SourceL2: l2.DefaultProduct(), scan.SourceL3: l3.DefaultProduct()}
	return &rig{cfg: cfg, pl: pl, cache: payloads, products: products}, nil
}

func runTurnover(ctx context.Context, lookup func(string) (string, bool), minutes int, targets string, w, errw io.Writer) error {
	r, err := buildRig(ctx, lookup, targets, errw)
	if err != nil {
		return err
	}
	cfg, pl, payloads, products := r.cfg, r.pl, r.cache, r.products
	rec := &outcomes{errLog: errw}

	runCtx, stop := context.WithTimeout(ctx, time.Duration(minutes)*time.Minute)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- prewarm.Run(runCtx, pl, cfg.PrewarmTargets, products, cfg.PrewarmInterval, cfg.PrewarmMinRerender, rec, time.Now)
	}()

	if _, err := fmt.Fprintf(w, "targets %s; cache limit %d bytes, %d entries; poll %s\n", targets, cfg.CacheMaxBytes, cfg.CacheMaxEntries, cfg.PrewarmInterval); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	report := func(minute int) error {
		line := fmt.Sprintf("minute %2d: cache_bytes=%d entries=%d evictions=%d published=%d\n",
			minute, payloads.Bytes(), payloads.Len(), payloads.Evictions(), rec.snapshot())
		if _, err := io.WriteString(w, line); err != nil {
			return fmt.Errorf("write: %w", err)
		}
		return nil
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	minute := 1
	for {
		select {
		case <-tick.C:
			if err := report(minute); err != nil {
				return err
			}
			minute++
		case err := <-done:
			// The deadline and the last tick fall together; do not lose the line.
			if minute <= minutes && err == nil {
				return report(minute)
			}
			return err
		}
	}
}
