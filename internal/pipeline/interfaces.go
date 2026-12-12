package pipeline

import (
	"context"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// Source names and defaults: the wire contract of the source query parameter.
const (
	DefaultSource = scan.SourceL2
	// DefaultFormat is the format a request that names none is served in.
	DefaultFormat = scan.FormatPNG
)

// SourceNames lists the valid source names, in the order error details print
// them.
func SourceNames() []string { return []string{scan.SourceL2, scan.SourceL3} }

// Fetcher finds, downloads and decodes scans of one source. The Level II and
// Level III sources satisfy it.
type Fetcher interface {
	Latest(ctx context.Context, site sites.Site, product string) (*scan.Ref, error)
	Download(ctx context.Context, ref scan.Ref) ([]byte, error)
	Decode(ctx context.Context, raw []byte, ref scan.Ref) (*scan.DecodedScan, error)
	// History returns the n newest scans of site, oldest first; the require
	// ladder's rung 3 (design §4.4).
	History(ctx context.Context, site sites.Site, product string, n int) ([]scan.Ref, error)
	// NewestIn returns the newest scan of site whose ScanTime lies in [from, to],
	// or nil when there is none. A from after to is nil, nil, without listing.
	// The ref is Superseded when the listing held a later scan of the site.
	NewestIn(ctx context.Context, site sites.Site, product string, from, to time.Time) (*scan.Ref, error)
}

// Source is one configured source: the products it serves, the one used when
// a request names none, and its Fetcher.
type Source struct {
	Products       []string
	DefaultProduct string
	Fetcher        Fetcher
	// Tilts, when set, is the source's tilt catalogue: the product keys of a
	// product's tilts, tilt 1 first. A tilted request is served the key of
	// its tilt as its product. Unset, the tilt is found in the decoded
	// volume (issue #47).
	Tilts func(product string) []string
}

// Renderer turns a masked scan into a payload. excluded has one entry per
// gate of d.REF. The returned bbox is nil when the format has none.
type Renderer interface {
	Name() string
	MediaType() string
	AcceptsViewOptions() bool
	AcceptsMinDBZ() bool
	Render(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error)
}
