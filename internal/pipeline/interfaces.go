package pipeline

import (
	"context"

	"github.com/jacaudi/radar"
	"github.com/jacaudi/radar/internal/scan"
)

// Source names and defaults: the wire contract of the source query parameter.
const (
	SourceL2      = "l2"
	SourceL3      = "l3"
	DefaultSource = SourceL2
	// DefaultFormat is the format a request that names none is served in.
	DefaultFormat = "png"
)

// SourceNames lists the valid source names, in the order error details print
// them.
func SourceNames() []string { return []string{SourceL2, SourceL3} }

// Fetcher finds, downloads and decodes scans of one source. The Level II and
// Level III sources satisfy it.
type Fetcher interface {
	Latest(ctx context.Context, site radar.Site, product string) (*scan.Ref, error)
	Download(ctx context.Context, ref scan.Ref) ([]byte, error)
	Decode(ctx context.Context, raw []byte, ref scan.Ref) (*scan.DecodedScan, error)
}

// Source is one configured source: the products it serves, the one used when
// a request names none, and its Fetcher.
type Source struct {
	Products       []string
	DefaultProduct string
	Fetcher        Fetcher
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
