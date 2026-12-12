package level2

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jacaudi/radar/internal/nexrad/archive2"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// downloadWorkers is how many chunks Download fetches at once.
const downloadWorkers = 32

// bucket is what Source needs of the chunks bucket; *s3.Client provides it.
type bucket interface {
	Lister
	Get(ctx context.Context, key string) ([]byte, error)
}

// Source is the Level II source: discovery, download and decode of volumes
// from the real-time chunks bucket, and of past volumes from the archive
// bucket when one is configured.
type Source struct {
	b       bucket
	archive bucket           // the archive bucket; nil when not configured
	now     func() time.Time // the freshness guard's clock
}

// Option configures a Source.
type Option func(*Source)

// WithArchive reads past volumes from a, the Level II archive bucket. A nil a
// leaves the archive unset.
func WithArchive(a *s3.Client) Option {
	return func(s *Source) {
		if a != nil {
			s.archive = a
		}
	}
}

// New returns the Level II source reading from c.
func New(c *s3.Client, opts ...Option) *Source { return newSource(c, opts...) }

func newSource(b bucket, opts ...Option) *Source {
	s := &Source{b: b, now: time.Now}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Name is the source's identifier in refs and metadata.
func (*Source) Name() string { return sourceName }

// Products lists the products the source serves.
func (*Source) Products() []string { return []string{productL2} }

// DefaultProduct is the product served when a request names none.
func (*Source) DefaultProduct() string { return productL2 }

func checkProduct(product string) error {
	if product != productL2 {
		return &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("product %q is not a Level II product", product)}
	}
	return nil
}

// Latest returns the newest volume of site, or nil when it has none.
func (s *Source) Latest(ctx context.Context, site sites.Site, product string) (*scan.Ref, error) {
	if err := checkProduct(product); err != nil {
		return nil, err
	}
	return Latest(ctx, s.b, site, s.now())
}

// History returns the n newest volumes of site, oldest first.
func (s *Source) History(ctx context.Context, site sites.Site, product string, n int) ([]scan.Ref, error) {
	if err := checkProduct(product); err != nil {
		return nil, err
	}
	if n < 1 {
		return nil, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("limit must be >= 1, got %d", n)}
	}
	return History(ctx, s.b, site, n, s.now())
}

// Download fetches the volume of ref. An archive ref is one object of the
// archive bucket. Otherwise it fetches every chunk, at most downloadWorkers at
// once, and joins them in locator order: the chunk number is zero-padded, so
// key order is chunk order.
func (s *Source) Download(ctx context.Context, ref scan.Ref) ([]byte, error) {
	if ref.Archive {
		if s.archive == nil || len(ref.Locator) != 1 {
			return nil, &scan.Error{Code: scan.Internal, Detail: "object download failed"}
		}
		return s.archive.Get(ctx, ref.Locator[0])
	}
	parts := make([][]byte, len(ref.Locator))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(downloadWorkers)
	for i, key := range ref.Locator {
		g.Go(func() error {
			data, err := s.b.Get(gctx, key)
			parts[i] = data
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return bytes.Join(parts, nil), nil
}

// Decode turns a downloaded volume into the sweep to render. ElevationDeg is
// the sweep's fixed angle and ScanTime its first radial, not the volume start.
// REF is rays×gates, NaN-padded; RHO is set when the selected sweep carries it.
// An archive ref is complete when the file ends its volume. The sweep is at
// ref.Tilt, the lowest when it is 0 (archive2.DecodeTilt).
func (s *Source) Decode(ctx context.Context, raw []byte, ref scan.Ref) (*scan.DecodedScan, error) {
	sel, err := archive2.DecodeTilt(ctx, raw, max(ref.Tilt, 1))
	if err != nil {
		return nil, err
	}
	rays := sel.Radials
	first := firstWith(rays, func(r archive2.Radial) *archive2.Moment { return r.REF })
	if first == nil {
		return nil, &scan.Error{Code: scan.DecodeFailed, Detail: "Level II sweep has no reflectivity"}
	}
	gates, err := sweepGates(rays)
	if err != nil {
		return nil, err
	}
	out := &scan.DecodedScan{
		Site:             ref.Site,
		Source:           sourceName,
		Product:          ref.Product,
		RequestedProduct: ref.RequestedProduct,
		ScanTime:         sel.Start.UTC(),
		UploadedAt:       ref.UploadedAt,
		ElevationDeg:     sel.FixedAngle,
		Tilt:             sel.Tilt,
		VCP:              sel.VCP,
		Complete:         ref.Complete,
		RadarLat:         sel.Lat,
		RadarLon:         sel.Lon,
		Azimuth:          make([]float64, len(rays)),
		Elevation:        make([]float64, len(rays)),
		FirstGateM:       first.FirstGateM,
		GateSpacingM:     first.GateSpacingM,
		NGates:           gates,
		REF:              flatten(rays, gates, func(r archive2.Radial) *archive2.Moment { return r.REF }),
	}
	for i, r := range rays {
		out.Azimuth[i], out.Elevation[i] = r.Azimuth, r.Elevation
	}
	if firstWith(rays, func(r archive2.Radial) *archive2.Moment { return r.RHO }) != nil {
		out.RHO = flatten(rays, gates, func(r archive2.Radial) *archive2.Moment { return r.RHO })
	}
	if ref.Archive {
		ok, err := archive2.EndsVolume(ctx, raw)
		if err != nil && ctx.Err() != nil {
			// A cancelled render must not mark the volume incomplete.
			return nil, fmt.Errorf("ends volume: %w", ctx.Err())
		}
		out.Complete = ok && err == nil
	}
	return out, nil
}

// maxSweepCells caps the padded rays×gates rectangle one sweep may lay out
// (16 Mi cells, 64 MiB per float32 field). A real super-resolution sweep is
// about 720×1832, 1.3 M cells; the cap leaves an order of magnitude above it.
const maxSweepCells = 16 << 20

// sweepGates is the widest REF gate count in the sweep, and refuses a sweep
// whose padded rectangle exceeds maxSweepCells, so the allocation is bounded
// by the rectangle and not only by the gates the radials carry.
func sweepGates(rays []archive2.Radial) (int, error) {
	gates := 0
	for _, r := range rays {
		if r.REF != nil {
			gates = max(gates, r.REF.Gates)
		}
	}
	if gates > 0 && len(rays) > maxSweepCells/gates {
		return 0, &scan.Error{Code: scan.DecodeFailed, Detail: "Level II sweep is too large to render"}
	}
	return gates, nil
}

func firstWith(rays []archive2.Radial, pick func(archive2.Radial) *archive2.Moment) *archive2.Moment {
	for _, r := range rays {
		if m := pick(r); m != nil {
			return m
		}
	}
	return nil
}

// flatten lays one moment of every radial out rays×gates, row-major, NaN
// where a radial has no such moment or fewer gates.
func flatten(rays []archive2.Radial, gates int, pick func(archive2.Radial) *archive2.Moment) []float32 {
	out := make([]float32, len(rays)*gates)
	nan := float32(math.NaN())
	for i, r := range rays {
		row := out[i*gates : (i+1)*gates]
		n := 0
		if m := pick(r); m != nil {
			n = copy(row, m.Values[:min(m.Gates, len(m.Values))])
		}
		for j := n; j < gates; j++ {
			row[j] = nan
		}
	}
	return out
}
