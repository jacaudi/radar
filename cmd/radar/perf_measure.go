package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/jacaudi/radar/internal/clutter"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/render/geojson"
	"github.com/jacaudi/radar/internal/render/png"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/source/level2"
	"github.com/jacaudi/radar/internal/source/level3"
)

const defaultRuns = 10

// renderer is the Render call of a format's renderer plus the pipeline's two
// questions of it.
type renderer interface {
	AcceptsMinDBZ() bool
	Render(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error)
}

// pair is one source × format combination with everything its stages need.
type pair struct {
	name string // "l2-png"
	src  scanSource
	pin  pinnedScan
	rend renderer
	cfg  config.Config
}

func newPerfMeasureCmd(lookup func(string) (string, bool)) *cobra.Command {
	var (
		runs int
		dir  string
	)
	cmd := &cobra.Command{
		Use:   "measure",
		Short: "Time the four cache-miss stages of every source × format pair, as benchmark lines",
		Long: `Time discovery (live), download (live), decode and render of the pinned scans for
the four source × format pairs, and print one benchmark line per stage and run.
tools/reference/perf_python.py prints the same lines for the Python service.`,
		Example: "  radar perf measure --runs 10",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runs < 1 {
				return usageError(fmt.Sprintf("--runs must be at least 1, got %d", runs))
			}
			return runMeasure(cmd.Context(), lookup, dir, runs, cmd.OutOrStdout())
		},
	}
	addDirFlag(cmd, &dir)
	cmd.Flags().IntVar(&runs, "runs", defaultRuns, "timed repetitions of every stage")
	return cmd
}

func runMeasure(ctx context.Context, lookup func(string) (string, bool), dir string, runs int, w io.Writer) error {
	cfg, err := loadConfig(lookup, runtime.GOMAXPROCS(0))
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	pairs, err := buildPairs(cfg, dir)
	if err != nil {
		return err
	}
	// One untimed pass per pair first: a long-lived service pays first-use
	// costs once, and so does the Python side.
	for i := range pairs {
		p := &pairs[i]
		if err := p.renderOnce(ctx); err != nil {
			return fmt.Errorf("warm-up %s: %w", p.name, err)
		}
	}
	if _, err := fmt.Fprintf(w, "goos: %s\ngoarch: %s\n", runtime.GOOS, runtime.GOARCH); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	for range runs {
		for i := range pairs {
			p := &pairs[i]
			if err := p.measure(ctx, w); err != nil {
				return fmt.Errorf("%s: %w", p.name, err)
			}
		}
	}
	return nil
}

func buildPairs(cfg config.Config, dir string) ([]pair, error) {
	l2pin, l3pin, err := loadPinned(dir)
	if err != nil {
		return nil, err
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
	l2 := level2.New(s3.New(cfg.S3BucketL2, cfg.AWSRegion))
	l3 := level3.New(s3.New(cfg.S3BucketL3, cfg.AWSRegion))
	var out []pair
	for _, s := range []*struct {
		name string
		src  scanSource
		pin  pinnedScan
	}{{scan.SourceL2, l2, l2pin}, {scan.SourceL3, l3, l3pin}} {
		for _, f := range []struct {
			name string
			rend renderer
		}{{scan.FormatPNG, pngRend}, {scan.FormatGeoJSON, geoRend}} {
			out = append(out, pair{name: s.name + "-" + f.name, src: s.src, pin: s.pin, rend: f.rend, cfg: cfg})
		}
	}
	return out, nil
}

// measure times the four stages once and prints a benchmark line for each.
func (p *pair) measure(ctx context.Context, w io.Writer) error {
	site, product := p.pin.Ref.Site, p.pin.Ref.RequestedProduct
	stages := []struct {
		name string
		fn   func() error
	}{
		{"discovery", func() error {
			ref, err := p.src.Latest(ctx, site, product)
			if err == nil && ref == nil {
				err = errors.New("no scan found")
			}
			return err
		}},
		{"download", func() error { _, err := p.src.Download(ctx, p.pin.Ref); return err }},
		{"decode", func() error { _, err := p.src.Decode(ctx, p.pin.Raw, p.pin.Ref); return err }},
	}
	for _, s := range stages {
		if err := p.timed(w, s.name, s.fn); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	// The render stage starts from a freshly decoded sweep: the range clip
	// edits it in place.
	d, err := p.src.Decode(ctx, p.pin.Raw, p.pin.Ref)
	if err != nil {
		return fmt.Errorf("decode for render: %w", err)
	}
	if err := p.timed(w, "render", func() error { return p.render(ctx, d) }); err != nil {
		return fmt.Errorf("render: %w", err)
	}
	return nil
}

func (p *pair) timed(w io.Writer, stage string, fn func() error) error {
	start := time.Now()
	if err := fn(); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "BenchmarkMiss/%s/%s 1 %d ns/op\n", p.name, stage, time.Since(start).Nanoseconds()); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

// renderOnce is decode then render, untimed.
func (p *pair) renderOnce(ctx context.Context) error {
	d, err := p.src.Decode(ctx, p.pin.Raw, p.pin.Ref)
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return p.render(ctx, d)
}

// render is the pipeline's renderWork after decode: range clip, clutter mask,
// the floors handed to the renderer, render.
func (p *pair) render(ctx context.Context, d *scan.DecodedScan) error {
	render.ClipToRange(d, p.cfg.RangeLimitKM)
	minDBZ := p.cfg.Style.ClutterMinDBZ
	if p.rend.AcceptsMinDBZ() {
		minDBZ = p.cfg.GeoJSONMinDBZ
	}
	excluded, err := clutter.Mask(ctx, d, minDBZ, p.cfg.Style.ClutterMinRhoHV, p.cfg.Style.DespeckleSize, p.cfg.Style.ClutterFilter)
	if err != nil {
		return fmt.Errorf("mask: %w", err)
	}
	opts := scan.DefaultRenderOptions()
	opts.Floors = &scan.MaskFloors{MinDBZ: minDBZ, MinRHO: p.cfg.Style.ClutterMinRhoHV}
	if _, _, err := p.rend.Render(ctx, d, excluded, opts); err != nil {
		return fmt.Errorf("render: %w", err)
	}
	return nil
}
