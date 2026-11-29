package scan

import (
	"time"

	"github.com/jacaudi/radar"
	"github.com/jacaudi/radar/internal/geo"
)

// Site is a radar site; see radar.Site.
type Site = radar.Site

// Ref points at one scan in object storage, before it is downloaded.
// Identity names the scan snapshot (the volume start for Level II, the object
// key for Level III) and is what the cache key folds in. ScanTime is the
// volume start, deliberately distinct from DecodedScan.ScanTime (the selected
// sweep's time). Fallback is "", "rotation" or "stale", set by Level II
// discovery.
type Ref struct {
	Source           string
	Site             Site
	Product          string
	RequestedProduct string
	Identity         string
	ScanTime         time.Time
	UploadedAt       time.Time
	Complete         bool
	Locator          []string
	Fallback         string
}

// DecodedScan is one sweep plus the metadata the response envelope needs.
// REF is rays×gates row-major with NaN for no data. RHO is non-nil whenever
// the volume carries a RHO moment in any radial (rays×gates, NaN where the
// selected sweep's radial has none or a gate lies beyond its RHO gates) and
// nil only when no radial of the volume has RHO, as for every Level III
// product.
type DecodedScan struct {
	Site             Site
	Source           string
	Product          string
	RequestedProduct string
	ScanTime         time.Time
	UploadedAt       time.Time
	ElevationDeg     float64
	VCP              int
	Complete         bool
	RadarLat         float64
	RadarLon         float64
	Azimuth          []float64
	Elevation        []float64
	FirstGateM       float64
	GateSpacingM     float64
	NGates           int
	REF              []float32
	RHO              []float32
}

// NRays is the number of rays in the sweep.
func (d *DecodedScan) NRays() int { return len(d.Azimuth) }

// Spans360 reports whether the sweep covers a full circle.
func (d *DecodedScan) Spans360() bool { return geo.Spans360(d.Azimuth) }

// RenderOptions are the per-request PNG render options.
type RenderOptions struct {
	Width, Height        int
	RangeKM              float64
	CenterLat, CenterLon *float64
	View                 string
}

// DefaultRenderOptions returns the render defaults carried over from DRAS.
func DefaultRenderOptions() RenderOptions {
	return RenderOptions{Width: 1000, Height: 1100, RangeKM: 150.0}
}
