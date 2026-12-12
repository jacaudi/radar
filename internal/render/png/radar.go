package png

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"math"
	"runtime"

	"golang.org/x/sync/errgroup"

	"github.com/jacaudi/radar/internal/catalog"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
)

// azBins is the azimuth table's size: one bin per 0.01 degree.
const (
	azBins   = 36000
	azBinDeg = 360.0 / azBins
)

// noRay marks a bin no ray covers.
const noRay = -1

// azimuthTable maps each 0.01-degree azimuth bin to the ray that covers its
// centre, or noRay. Rays cover the arc between their gate edges
// (geo.AzimuthEdges), so a gate is drawn at its true angular size and a
// partial sweep leaves every other bin empty: a bin never snaps to the nearest
// ray. Where rays overlap the later one wins, as the later quadrilateral does
// in pcolormesh. A ray whose edges run anticlockwise covers the shorter arc
// between them.
func azimuthTable(azimuth []float64) []int16 {
	table := make([]int16, azBins)
	for i := range table {
		table[i] = noRay
	}
	if len(azimuth) < 2 || len(azimuth) > math.MaxInt16 {
		return table // a single ray has no width to cover
	}
	edges := geo.AzimuthEdges(azimuth)
	for ray := range azimuth {
		start := edges[ray]
		span := math.Mod(edges[ray+1]-start+720, 360)
		if span > 180 {
			start, span = edges[ray+1], 360-span
		}
		if math.IsNaN(start) || math.IsNaN(span) || span == 0 {
			continue
		}
		first := math.Ceil(start/azBinDeg - 0.5) // the first bin whose centre is at or past start
		for k := first; (k+0.5)*azBinDeg < start+span; k++ {
			table[((int(k)%azBins)+azBins)%azBins] = int16(ray)
		}
	}
	return table
}

// upperBound is the index of the first edge above x: the gate containing x is
// the one before it.
func upperBound(edges []float64, x float64) int {
	lo, hi := 0, len(edges)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if edges[mid] > x {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// paintRadar draws the sweep into dst, the map image, one pixel at a time:
// the pixel's centre is unprojected through the view, located from the radar
// by the geodesic inverse, converted from ground distance to slant range with
// its ray's elevation, and looked up by ray (azimuth table) and gate (range
// edges). Pixels with no ray, no gate, no value or a masked gate are left
// alone. There is no antialiasing. The radar is drawn wherever the projection
// is defined, inside the basemap's coverage or not.
func paintRadar(ctx context.Context, dst *image.RGBA, v view, d *scan.DecodedScan, excluded []bool, style config.Style) error {
	rays, gates := d.NRays(), d.NGates
	if rays < 2 || gates < 2 {
		return nil
	}
	table := azimuthTable(d.Azimuth)
	centres := make([]float64, gates)
	for g := range centres {
		centres[g] = d.FirstGateM + float64(g)*d.GateSpacingM
	}
	edges := geo.RangeEdges(centres)
	elevation := d.Elevation
	if len(elevation) == 0 {
		elevation = make([]float64, rays)
		for i := range elevation {
			elevation[i] = d.ElevationDeg
		}
	}
	lo, hi := edges[0], edges[len(edges)-1]

	colorOf := func(v float64) color.RGBA { return render.ColorFor(v, style.VMin, style.VMax) }
	if spec, ok := catalog.Lookup(d.RequestedProduct); ok {
		colorOf = spec.Color
	}
	p := painter{
		dst: dst, v: v, d: d, excluded: excluded, colorOf: colorOf,
		table: table, edges: edges, elevation: elevation, lo: lo, hi: hi,
	}
	// Rows are independent and each writes its own part of dst, so they
	// interleave across workers: a cache-miss render is one request's latency,
	// and an idle pod has the cores for it.
	workers := min(runtime.GOMAXPROCS(0), v.h)
	var g errgroup.Group
	for w := range workers {
		g.Go(func() error {
			for j := w; j < v.h; j += workers {
				if err := ctx.Err(); err != nil {
					return fmt.Errorf("png: %w", err)
				}
				p.row(j)
			}
			return nil
		})
	}
	return g.Wait()
}

// painter holds what every row of the radar layer reads; it is never written
// after construction, so rows may run concurrently.
type painter struct {
	dst       *image.RGBA
	v         view
	d         *scan.DecodedScan
	excluded  []bool
	colorOf   func(float64) color.RGBA // the product's colour scale
	table     []int16
	edges     []float64
	elevation []float64
	lo, hi    float64 // the range the gate edges span
}

// row paints pixel row j.
func (p *painter) row(j int) {
	gates := p.d.NGates
	out := p.dst.Pix[j*p.dst.Stride : j*p.dst.Stride+p.v.w*4]
	for i := range p.v.w {
		lon, lat, ok := p.v.lonLat(i, j)
		if !ok {
			continue
		}
		azRad, ground := geo.Inverse(p.d.RadarLat, p.d.RadarLon, lat, lon)
		deg := azRad * (180 / math.Pi)
		if deg < 0 {
			deg += 360
		}
		ray := p.table[min(int(deg/azBinDeg), azBins-1)]
		if ray == noRay {
			continue
		}
		slant := geo.SlantRange(ground, p.elevation[ray])
		if !(slant >= p.lo && slant < p.hi) {
			continue
		}
		idx := int(ray)*gates + upperBound(p.edges, slant) - 1
		val := float64(p.d.REF[idx])
		if math.IsNaN(val) || math.IsInf(val, 0) || (len(p.excluded) > idx && p.excluded[idx]) {
			continue
		}
		c := p.colorOf(val)
		o := out[i*4 : i*4+4 : i*4+4]
		o[0], o[1], o[2], o[3] = c.R, c.G, c.B, 255
	}
}

// bboxStride is how many gates apart a ray is sampled for the extent, beyond
// its first and last finite gate.
const bboxStride = 32

// dataBBox is the lon/lat extent [min lon, min lat, max lon, max lat] of the
// finite gates, nil when there are none (png.py:299-320). A gate's position
// is the geodesic from the radar at its beam-model ground distance and
// azimuth, as Py-ART's azimuthal equidistant inverse gives it. Along a ray
// longitude is monotonic and latitude nearly so, so the extent comes from each
// ray's first and last finite gate plus every bboxStride-th gate between: the
// only gates that can matter in between are those past a geodesic's turning
// point, which the stride bounds to about a metre.
func dataBBox(d *scan.DecodedScan) []float64 {
	rays, gates := d.NRays(), d.NGates
	box := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	at := func(ray, gate int) {
		el := d.ElevationDeg
		if len(d.Elevation) == rays {
			el = d.Elevation[ray]
		}
		x, y := geo.AntennaToXY(d.FirstGateM+float64(gate)*d.GateSpacingM, d.Azimuth[ray], el)
		lat, lon := geo.Direct(d.RadarLat, d.RadarLon, d.Azimuth[ray]*math.Pi/180, math.Hypot(x, y))
		lon = math.Remainder(lon, 360)
		if math.IsNaN(lat) || math.IsNaN(lon) {
			return
		}
		box[0], box[1] = min(box[0], lon), min(box[1], lat)
		box[2], box[3] = max(box[2], lon), max(box[3], lat)
	}
	finite := func(ray, gate int) bool {
		v := float64(d.REF[ray*gates+gate])
		return !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	for ray := range rays {
		first, last := -1, -1
		for g := range gates {
			if finite(ray, g) {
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
			if finite(ray, g) {
				at(ray, g)
			}
		}
	}
	if math.IsInf(box[0], 0) {
		return nil
	}
	return box[:]
}
