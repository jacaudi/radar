package scan

import (
	"time"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/sites"
)

// StaleAfter is the stale threshold: a radar that has started nothing for
// StaleAfter is not producing data; Level II discovery's freshness guard and
// at= both use it.
const StaleAfter = 20 * time.Minute

// Site is a radar site; see sites.Site.
type Site = sites.Site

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
	// Archive: Locator names objects in the source's archive bucket.
	Archive bool
	// Superseded: the listing this ref came from held a later volume of the
	// site. Only NewestIn sets it (issue #51).
	Superseded bool
	// Tilt is the tilt the request selected, 1 the lowest; 0 is the lowest
	// as served without a tilt. The pipeline sets it; Decode reads it
	// (issue #47).
	Tilt int
}

// DecodedScan is one sweep plus the metadata the response envelope needs.
// REF is rays×gates row-major with NaN for no data: the served product's
// values, dBZ for reflectivity, or a catalogue product's own unit
// (internal/catalog) when RequestedProduct names one. RHO is non-nil exactly when
// the selected sweep carries a RHO moment in any of its radials (rays×gates,
// NaN where a radial has none or a gate lies beyond its RHO gates) and nil
// when no radial of the selected sweep has RHO, as for every Level III
// product, and for every Level II product but reflectivity (only the
// reflectivity clutter mask reads it). The rule is per selected sweep, not per volume: the decoder stops
// after the lowest cuts (ledger Task 12 ruling).
type DecodedScan struct {
	Site             Site
	Source           string
	Product          string
	RequestedProduct string
	ScanTime         time.Time
	UploadedAt       time.Time
	ElevationDeg     float64
	Tilt             int // the served sweep's 1-based index among the scan pattern's distinct angles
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

// MaskFloors are the two floors clutter.Mask applied to build the excluded
// mask a renderer receives. They let a renderer tell a gate excluded only by
// the dBZ floor (it has a real value, below the floor) from one excluded as
// invalid, for low RHO or as speckle.
type MaskFloors struct {
	MinDBZ float64 // REF strictly below this is excluded
	MinRHO float64 // RHO below this, or NaN, is excluded when the sweep carries RHO
}

// RenderOptions are the per-request render options. The view fields are the
// PNG's; Floors is set by the pipeline for every renderer and read by the
// GeoJSON one.
type RenderOptions struct {
	Width, Height        int
	RangeKM              float64
	CenterLat, CenterLon *float64
	View                 string
	// Floors are the floors the excluded mask was built with. Nil means they
	// are unknown, and a renderer must treat every excluded gate as having no
	// data.
	Floors *MaskFloors
	// Overlays are drawn over the radar; the zero value draws none. The
	// pipeline sets them from the request's overlay names (issue #49).
	Overlays Overlays
	// TrackLimit is how many storm cells the storm-track overlay draws.
	TrackLimit TrackLimit
	// ProbMin is the lowest ProbSevere an object of the ProbSevere overlay
	// needs to be drawn (issue #50).
	ProbMin ProbMin
}

// DefaultRenderOptions returns the render defaults carried over from DRAS.
func DefaultRenderOptions() RenderOptions {
	return RenderOptions{Width: 1000, Height: 1100, RangeKM: 150.0}
}
