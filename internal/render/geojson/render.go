package geojson

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/jacaudi/radar/internal/catalog"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
)

const (
	// bboxStride is how many gates apart a ray is sampled for the extent,
	// beyond its first and last valid gate (the PNG renderer's rule).
	bboxStride = 32
	// ctxEvery is how many polygons are written between context checks.
	ctxEvery = 512
)

// Renderer draws isobands of the served product as a GeoJSON
// FeatureCollection (geojson.py): reflectivity on the configured dBZ levels,
// a catalog product on its own levels and colours. It is
// immutable after New and safe for concurrent use.
type Renderer struct {
	levels     []float64
	decimate   int
	vmin, vmax float64
}

// New returns a Renderer that contours at levels (ascending dBZ; band i is
// levels[i] to levels[i+1]), after keeping every decimate-th ray and gate, and
// colours each band on the scale [vmin, vmax].
func New(levels []float64, decimate int, vmin, vmax float64) *Renderer {
	return &Renderer{levels: slices.Clone(levels), decimate: max(decimate, 1), vmin: vmin, vmax: vmax}
}

// Name is the renderer's format name.
func (*Renderer) Name() string { return scan.FormatGeoJSON }

// MediaType is the Content-Type of the payload.
func (*Renderer) MediaType() string { return "application/geo+json" }

// AcceptsViewOptions reports whether width, height, range and centre apply: they do not.
func (*Renderer) AcceptsViewOptions() bool { return false }

// AcceptsMinDBZ reports whether min_dbz applies: it does, as the data floor.
func (*Renderer) AcceptsMinDBZ() bool { return true }

// embeddedMetadata is the metadata member: a strict subset of scan.Metadata,
// in the order of geojson.py _embedded_metadata. The renderer cannot know the
// data age or the service version.
type embeddedMetadata struct {
	Site     string         `json:"site"`
	ICAO     string         `json:"icao"`
	Source   string         `json:"source"`
	Product  string         `json:"product"`
	ScanTime scan.Timestamp `json:"scan_time"`
	BBox     []float64      `json:"bbox"`
}

func newEmbeddedMetadata(d *scan.DecodedScan, bbox []float64) embeddedMetadata {
	return embeddedMetadata{
		Site: d.Site.Code, ICAO: d.Site.ICAO, Source: d.Source, Product: d.Product,
		ScanTime: scan.Timestamp(d.ScanTime), BBox: bbox,
	}
}

// contourGrid is what Isobands is fed.
type contourGrid struct {
	vals     []float32
	ex       []bool
	nr, ng   int
	wrap     bool
	hasValid bool // a gate of the grid is finite and not excluded
}

// contourInput is the decimated grid to contour. A gate the dBZ floor alone
// excluded takes part with its real value (floorKept); decimation keeps rays
// and gates 0, n, 2n, ... of both, as geojson.py's [::n, ::n].
func (r *Renderer) contourInput(d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) contourGrid {
	if len(excluded) == 0 {
		excluded = make([]bool, len(d.REF))
	}
	var first float64
	if len(r.levels) > 0 {
		first = r.levels[0]
	}
	mask := floorKept(d, excluded, opts.Floors, first)
	rays, gates, n := d.NRays(), d.NGates, r.decimate
	g := contourGrid{nr: (rays + n - 1) / n, ng: (gates + n - 1) / n}
	g.wrap = d.Spans360() && g.nr >= minWrapRays
	if n == 1 {
		g.vals, g.ex = d.REF, mask
	} else {
		g.vals, g.ex = make([]float32, g.nr*g.ng), make([]bool, g.nr*g.ng)
	}
	for y := range g.nr {
		for x := range g.ng {
			src := y*n*gates + x*n
			if n > 1 {
				g.vals[y*g.ng+x], g.ex[y*g.ng+x] = d.REF[src], mask[src]
			}
			if v := float64(d.REF[src]); !excluded[src] && !math.IsNaN(v) && !math.IsInf(v, 0) {
				g.hasValid = true
			}
		}
	}
	return g
}

// Render contours d. excluded is the pipeline's clutter mask (rays×gates,
// true meaning not drawn; nil excludes nothing) and opts.Floors the floors it
// was built with. It returns the payload and the bbox of the data, or a nil
// bbox with an empty FeatureCollection for a sweep with no usable gate.
func (r *Renderer) Render(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error) {
	if err := checkScan(d, excluded); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("geojson: %w", err)
	}
	// The bbox is of the undecimated gates, so GEOJSON_DECIMATE cannot make it
	// mean something other than the PNG's.
	bbox := validBBox(d, excluded)
	if bbox == nil {
		return emptyResult(d, opts.Overlays.StormTracks)
	}
	levels, props := r.levels, r.appendProperties
	if spec, ok := catalog.Lookup(d.RequestedProduct); ok {
		levels = spec.Levels
		props = func(buf []byte, lower, upper float64) []byte { return appendProductProperties(buf, spec, lower, upper) }
	}
	// A catalogue product's mask comes without floors, so the floor rule in
	// contourInput, the only reader of the dBZ levels there, leaves it as is.
	g := r.contourInput(d, excluded, opts)
	if !g.hasValid {
		// Decimation, not clear air, emptied the contouring set: still not a
		// failure, and the bbox stays nil as the rest of the empty contract.
		return emptyResult(d, opts.Overlays.StormTracks)
	}
	bands, err := Isobands(ctx, g.vals, g.nr, g.ng, g.ex, levels, g.wrap)
	if err != nil {
		return nil, nil, fmt.Errorf("geojson: contour: %w", err)
	}
	payload, err := r.collection(ctx, d, g, bands, bbox, props, opts.Overlays.StormTracks)
	if err != nil {
		return nil, nil, err
	}
	return payload, bbox, nil
}

func emptyResult(d *scan.DecodedScan, st *scan.StormTracks) ([]byte, []float64, error) {
	payload, err := emptyCollection(d, st)
	return payload, nil, err
}

func checkScan(d *scan.DecodedScan, excluded []bool) error {
	rays := d.NRays()
	switch {
	case d.NGates < 0 || len(d.REF) != rays*d.NGates:
		return fmt.Errorf("geojson: REF has %d values, want %d rays x %d gates", len(d.REF), rays, d.NGates)
	case len(excluded) != 0 && len(excluded) != len(d.REF):
		return fmt.Errorf("geojson: mask has %d gates, want %d", len(excluded), len(d.REF))
	case d.RHO != nil && len(d.RHO) != len(d.REF):
		return fmt.Errorf("geojson: RHO has %d values, want %d", len(d.RHO), len(d.REF))
	case len(d.Elevation) != 0 && len(d.Elevation) != rays:
		return fmt.Errorf("geojson: %d elevations for %d rays", len(d.Elevation), rays)
	}
	return nil
}

// validBBox is the lon/lat extent [min lon, min lat, max lon, max lat] of the
// gates that are finite and not excluded, nil when there are none. Along a ray
// longitude is monotonic and latitude nearly so, so the extent comes from each
// ray's first and last such gate plus every bboxStride-th between, as the PNG
// renderer's extent does: the only gates that can matter in between are those
// past a geodesic's turning point, which the stride bounds to about a metre.
func validBBox(d *scan.DecodedScan, excluded []bool) []float64 {
	rays, gates := d.NRays(), d.NGates
	box := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	at := func(ray, gate int) {
		el := d.ElevationDeg
		if len(d.Elevation) == rays {
			el = d.Elevation[ray]
		}
		lon, lat := position(d, d.FirstGateM+float64(gate)*d.GateSpacingM, d.Azimuth[ray], el)
		if math.IsNaN(lat) || math.IsNaN(lon) {
			return
		}
		box[0], box[1] = min(box[0], lon), min(box[1], lat)
		box[2], box[3] = max(box[2], lon), max(box[3], lat)
	}
	valid := func(ray, gate int) bool {
		i := ray*gates + gate
		v := float64(d.REF[i])
		return !math.IsNaN(v) && !math.IsInf(v, 0) && (len(excluded) == 0 || !excluded[i])
	}
	for ray := range rays {
		first, last := -1, -1
		for g := range gates {
			if valid(ray, g) {
				if first < 0 {
					first = g
				}
				last = g
			}
		}
		if first < 0 {
			continue
		}
		at(ray, first)
		at(ray, last)
		for g := first + bboxStride - first%bboxStride; g < last; g += bboxStride {
			if valid(ray, g) {
				at(ray, g)
			}
		}
	}
	if math.IsInf(box[0], 1) {
		return nil
	}
	return box[:]
}

// marshalMetadata encodes the metadata member. It fails only for a bbox with a
// NaN or infinite coordinate, which no gate position is.
func marshalMetadata(d *scan.DecodedScan, bbox []float64) ([]byte, error) {
	b, err := json.Marshal(newEmbeddedMetadata(d, bbox))
	if err != nil {
		return nil, fmt.Errorf("geojson: encode metadata: %w", err)
	}
	return b, nil
}

func emptyCollection(d *scan.DecodedScan, st *scan.StormTracks) ([]byte, error) {
	md, err := marshalMetadata(d, nil)
	if err != nil {
		return nil, err
	}
	b := append([]byte(`{"type":"FeatureCollection","features":[`), appendStormTracks(nil, false, st)...)
	b = append(b, `],"metadata":`...)
	b = append(b, md...)
	return append(b, '}'), nil
}

// collection writes the FeatureCollection, one MultiPolygon feature per band,
// in ascending band order, each with the properties props writes, then the
// storm-track overlay's features when st is set, then the metadata member.
func (r *Renderer) collection(ctx context.Context, d *scan.DecodedScan, g contourGrid, bands []Band, bbox []float64, props func(buf []byte, lower, upper float64) []byte, st *scan.StormTracks) ([]byte, error) {
	m := newVertexMapper(d, r.decimate, g.nr, g.wrap)
	buf := make([]byte, 0, 1<<20)
	buf = append(buf, `{"type":"FeatureCollection","features":[`...)
	written, count := 0, 0
	for _, b := range bands {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("geojson: %w", err)
		}
		start := len(buf)
		if written > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, `{"type":"Feature","geometry":{"type":"MultiPolygon","coordinates":[`...)
		polys := 0
		for _, p := range b.Polygons {
			count++
			if count%ctxEvery == 0 {
				if err := ctx.Err(); err != nil {
					return nil, fmt.Errorf("geojson: %w", err)
				}
			}
			outer := m.ring(p.Outer)
			if outer == nil {
				continue // no area on the map; its holes go with it
			}
			if polys > 0 {
				buf = append(buf, ',')
			}
			polys++
			buf = append(buf, '[')
			buf = appendRing(buf, outer)
			for _, h := range p.Holes {
				if hole := m.ring(h); hole != nil {
					buf = append(buf, ',')
					buf = appendRing(buf, hole)
				}
			}
			buf = append(buf, ']')
		}
		if polys == 0 {
			buf = buf[:start]
			continue
		}
		buf = append(buf, `]},"properties":`...)
		buf = props(buf, b.Lower, b.Upper)
		buf = append(buf, '}')
		written++
	}
	buf = appendStormTracks(buf, written > 0, st)
	md, err := marshalMetadata(d, bbox)
	if err != nil {
		return nil, err
	}
	buf = append(buf, `],"metadata":`...)
	buf = append(buf, md...)
	return append(buf, '}'), nil
}

func appendRing(buf []byte, ring [][2]float64) []byte {
	buf = append(buf, '[')
	for i, p := range ring {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, '[')
		buf = appendCoord(buf, p[0])
		buf = append(buf, ',')
		buf = appendCoord(buf, p[1])
		buf = append(buf, ']')
	}
	return append(buf, ']')
}

// appendCoord writes a coordinate with the fewest digits that read back as
// the same value, which for a value rounded to five decimals is those decimals.
func appendCoord(buf []byte, v float64) []byte {
	v = cmp.Or(v, 0) // -0 is zero, so this is +0: never "-0"
	return strconv.AppendFloat(buf, v, 'f', -1, 64)
}

// appendProperties writes a feature's properties in the order and formats of
// the Python service's (geojsoncontour's fields, then dbz_min and dbz_max).
func (r *Renderer) appendProperties(buf []byte, lower, upper float64) []byte {
	fill := render.BandFill(lower, upper, r.vmin, r.vmax)
	buf = append(buf, `{"stroke":"`...)
	buf = append(buf, fill...)
	buf = append(buf, `","stroke-width":1,"stroke-opacity":1,"fill":"`...)
	buf = append(buf, fill...)
	buf = append(buf, `","fill-opacity":0.9,"title":"`...)
	buf = fmt.Appendf(buf, "%.2f-%.2f ", lower, upper)
	buf = append(buf, `","dbz_min":`...)
	buf = strconv.AppendInt(buf, int64(math.RoundToEven(lower)), 10)
	buf = append(buf, `,"dbz_max":`...)
	buf = strconv.AppendInt(buf, int64(math.RoundToEven(upper)), 10)
	return append(buf, '}')
}

// appendProductProperties writes a band's properties for a product of the
// catalogue: the same styling members as reflectivity's, then the band's
// bounds in the product's unit (value_min, value_max) and the unit. The fill
// is the product's colour at the band's midpoint; the outer bands, which
// reach past the scale, take its end colours.
func appendProductProperties(buf []byte, spec catalog.Spec, lower, upper float64) []byte {
	c := spec.Color((lower + upper) / 2)
	fill := fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
	buf = append(buf, `{"stroke":"`...)
	buf = append(buf, fill...)
	buf = append(buf, `","stroke-width":1,"stroke-opacity":1,"fill":"`...)
	buf = append(buf, fill...)
	buf = append(buf, `","fill-opacity":0.9,"title":`...)
	buf = strconv.AppendQuote(buf, fmt.Sprintf("%s to %s %s", strconv.FormatFloat(lower, 'f', -1, 64), strconv.FormatFloat(upper, 'f', -1, 64), spec.Unit))
	buf = append(buf, `,"value_min":`...)
	buf = strconv.AppendFloat(buf, lower, 'f', -1, 64)
	buf = append(buf, `,"value_max":`...)
	buf = strconv.AppendFloat(buf, upper, 'f', -1, 64)
	buf = append(buf, `,"unit":`...)
	buf = strconv.AppendQuote(buf, spec.Unit)
	return append(buf, '}')
}
