package png

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync/atomic"

	"github.com/fogleman/gg"

	"github.com/jacaudi/radar/internal/basemap"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/scan"
)

// landColor and waterColor are the map's fills (basemap.py:25-26).
func landColor() color.RGBA  { return color.RGBA{R: 0xf5, G: 0xf0, B: 0xe6, A: 255} }
func waterColor() color.RGBA { return color.RGBA{R: 0xcf, G: 0xe6, B: 0xf3, A: 255} }

// maxPixel bounds a projected coordinate before it reaches the rasteriser,
// whose 26.6 fixed-point coordinates overflow near 3.3e7 pixels. A vertex that
// far outside the image only matters to the direction of the edges leaving it.
const maxPixel = 1e7

// Renderer draws decoded sweeps as PNG maps. It is immutable after New and
// safe for concurrent use.
type Renderer struct {
	style   config.Style
	version string
	fonts   *fontSet
	data    *basemap.Data
	noCull  bool // test hook: draw every polygon, whether or not it can reach the view

	// dropped counts the labels no render found room for; atomic, so
	// concurrent renders may add to it.
	dropped atomic.Int64
}

// New returns a Renderer for a deployment-wide style; version is the service
// version printed in the footer. It loads the embedded fonts and basemap
// layers, so a build that cannot decode them fails here rather than per
// request.
func New(style config.Style, version string) (*Renderer, error) {
	switch {
	case style.DPI <= 0:
		return nil, fmt.Errorf("png: dpi must be positive, got %d", style.DPI)
	case style.BorderPX < 0:
		return nil, fmt.Errorf("png: border must not be negative, got %d", style.BorderPX)
	case !(style.VMax > style.VMin):
		return nil, fmt.Errorf("png: vmax %v must exceed vmin %v", style.VMax, style.VMin)
	}
	fonts, err := loadFonts()
	if err != nil {
		return nil, err
	}
	data, err := basemap.Load()
	if err != nil {
		return nil, fmt.Errorf("png: basemap: %w", err)
	}
	return &Renderer{style: style, version: version, fonts: fonts, data: data}, nil
}

// Name is the renderer's format name.
func (*Renderer) Name() string { return scan.FormatPNG }

// MediaType is the Content-Type of the payload.
func (*Renderer) MediaType() string { return "image/png" }

// AcceptsViewOptions reports whether width, height, range and centre apply: they do.
func (*Renderer) AcceptsViewOptions() bool { return true }

// AcceptsMinDBZ reports whether min_dbz applies: it does not, the PNG's floor
// is the deployment-wide clutter threshold (png.py:280-283).
func (*Renderer) AcceptsMinDBZ() bool { return false }

// Render draws d and returns the PNG bytes and the lon/lat extent of the
// finite gates, [min lon, min lat, max lon, max lat], or nil when there are
// none. excluded is the clutter mask, rays×gates, true meaning not drawn; nil
// excludes nothing. The extent is taken before the mask (png.py:299-320).
func (r *Renderer) Render(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error) {
	img, bbox, err := r.draw(ctx, d, excluded, opts)
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	buf.Grow(img.Bounds().Dx() * img.Bounds().Dy() / 4)
	if err := png.Encode(&buf, img); err != nil {
		return nil, nil, fmt.Errorf("png: encode: %w", err)
	}
	return buf.Bytes(), bbox, nil
}

// draw builds the whole figure and discards the report of what was placed.
func (r *Renderer) draw(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) (*image.RGBA, []float64, error) {
	img, bbox, _, err := r.drawReport(ctx, d, excluded, opts)
	return img, bbox, err
}

// drawReport builds the whole figure. Draw order (design §6.7, owner decision
// 8): water, land, lakes, radar, counties, states, coastline, borders, lake
// outlines, roads, city dots, peaks, radar marker, scale bar, north arrow,
// storm tracks (an overlay, issue #49), labels, frame, colour bar, footer.
// The map is drawn on its own image, so nothing needs clipping and the text
// comes after no clip is set (gg composites the whole canvas through a clip
// mask on every DrawString); it is then placed in the figure. The report lists what the annotations placed.
func (r *Renderer) drawReport(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) (*image.RGBA, []float64, *report, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("png: %w", err)
	}
	l, err := newLayout(opts, r.style)
	if err != nil {
		return nil, nil, nil, err
	}
	rays, gates := d.NRays(), d.NGates
	if gates < 0 || len(d.REF) != rays*gates || (len(d.Elevation) != 0 && len(d.Elevation) != rays) {
		return nil, nil, nil, fmt.Errorf("png: sweep has %d rays, %d gates, %d REF values, %d elevations", rays, gates, len(d.REF), len(d.Elevation))
	}
	if len(excluded) != 0 && len(excluded) != len(d.REF) {
		return nil, nil, nil, fmt.Errorf("png: clutter mask has %d gates, sweep has %d", len(excluded), len(d.REF))
	}
	centerLat, centerLon := d.RadarLat, d.RadarLon
	if opts.CenterLat != nil {
		centerLat = *opts.CenterLat
	}
	if opts.CenterLon != nil {
		centerLon = *opts.CenterLon
	}
	v := newView(l, opts, centerLat, centerLon)

	mapImg := image.NewRGBA(image.Rect(0, 0, v.w, v.h))
	dc := gg.NewContextForRGBA(mapImg)
	dc.SetColor(waterColor())
	dc.Clear()
	r.drawFills(dc, v)
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("png: %w", err)
	}
	if err := paintRadar(ctx, mapImg, v, d, excluded, r.style); err != nil {
		return nil, nil, nil, err
	}
	// Lines and annotations go over the radar (owner decision 8).
	r.drawLines(dc, v)
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("png: %w", err)
	}
	rep := r.annotate(dc, v, d, centerLat, centerLon, opts.Overlays, opts.TrackLimit)

	img := image.NewRGBA(image.Rect(0, 0, l.width, l.height))
	fillWhite(img)
	blit(img, mapImg, l.ax.Min)
	fig := gg.NewContextForRGBA(img)
	r.drawFurniture(fig, img, l, d)
	return img, dataBBox(d), rep, nil
}

// fillWhite paints img opaque white.
func fillWhite(img *image.RGBA) {
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
}

// blit copies src into dst with src's top-left corner at at.
func blit(dst, src *image.RGBA, at image.Point) {
	w := src.Bounds().Dx() * 4
	for y := range src.Bounds().Dy() {
		copy(dst.Pix[dst.PixOffset(at.X, at.Y+y):], src.Pix[y*src.Stride:y*src.Stride+w])
	}
}

// layout is the figure's pixel geometry (png.py:51-62, 88-116).
type layout struct {
	width, height      int
	title, bar, footer int             // strip heights
	barTop             int             // first row of the colour-bar strip
	ax                 image.Rectangle // the map's axes box, inset by the border
}

// newLayout lays out a figure of opts.Width and opts.Height for the map plus
// the strips the style switches on; opts.Height is the map's.
func newLayout(opts scan.RenderOptions, style config.Style) (layout, error) {
	if opts.Width <= 0 || opts.Height <= 0 {
		return layout{}, fmt.Errorf("png: size %dx%d must be positive", opts.Width, opts.Height)
	}
	if !(opts.RangeKM > 0) || math.IsInf(opts.RangeKM, 0) {
		return layout{}, fmt.Errorf("png: range %v km must be positive", opts.RangeKM)
	}
	b := style.BorderPX
	if opts.Width-2*b <= 0 || opts.Height-2*b <= 0 {
		return layout{}, fmt.Errorf("png: a %d px border leaves no map in %dx%d", b, opts.Width, opts.Height)
	}
	title, bar, footer := stripHeights(style)
	return layout{
		width: opts.Width, height: title + opts.Height + bar + footer,
		title: title, bar: bar, footer: footer,
		barTop: title + opts.Height,
		ax:     image.Rect(b, title+b, opts.Width-b, title+opts.Height-b),
	}, nil
}

// view is the map's Lambert Conformal Conic window: the projected box
// ±rx × ±ry metres around the centre fills the axes box exactly (png.py:135-164).
type view struct {
	lcc    geo.LCC
	w, h   int     // axes size in pixels
	rx, ry float64 // half extents, metres
}

func newView(l layout, opts scan.RenderOptions, centerLat, centerLon float64) view {
	w, h := l.ax.Dx(), l.ax.Dy()
	rx := opts.RangeKM * 1000
	return view{lcc: geo.NewLCC(centerLat, centerLon), w: w, h: h, rx: rx, ry: rx * float64(h) / float64(w)}
}

// projToPixel maps projected metres to continuous axes-local pixel
// coordinates, y down; a pixel's centre is at i+0.5.
func (v view) projToPixel(x, y float64) (px, py float64) {
	return (x + v.rx) / (2 * v.rx) * float64(v.w), (v.ry - y) / (2 * v.ry) * float64(v.h)
}

// pixelToProj maps the centre of pixel (i, j) to projected metres.
func (v view) pixelToProj(i, j int) (x, y float64) {
	return (float64(i)+0.5)/float64(v.w)*2*v.rx - v.rx, v.ry - (float64(j)+0.5)/float64(v.h)*2*v.ry
}

// lonLat unprojects the centre of pixel (i, j); ok is false where the
// projection is undefined.
func (v view) lonLat(i, j int) (lon, lat float64, ok bool) {
	x, y := v.pixelToProj(i, j)
	return v.lcc.Inverse(x, y)
}

// project maps lon/lat to axes-local pixels, clamped for the rasteriser.
func (v view) project(lon, lat float64) (px, py float64, ok bool) {
	x, y := v.lcc.Forward(lon, lat)
	px, py = v.projToPixel(x, y)
	if math.IsNaN(px) || math.IsNaN(py) {
		return 0, 0, false
	}
	return max(-maxPixel, min(maxPixel, px)), max(-maxPixel, min(maxPixel, py)), true
}

// window is a lon/lat box that contains the whole view, used to skip
// polygons that cannot reach it.
type window struct{ minLon, minLat, maxLon, maxLat float64 }

// windowSamples is how many points per side of the view are unprojected to
// find its lon/lat extent; the sides curve gently, so the extent between
// samples is within the margin below.
const (
	windowSamples = 48
	windowMargin  = 0.25 // degrees
)

// bounds returns the lon/lat box of the view, widened by a margin, and
// false when the view cannot be bounded (a pole or the antimeridian inside it,
// or points the projection leaves undefined): then nothing is skipped.
func (v view) bounds() (window, bool) {
	w := window{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	sample := func(i, j int) bool {
		lon, lat, ok := v.lonLat(i, j)
		if !ok || math.Abs(lat) > 85 {
			return false
		}
		w.minLon, w.maxLon = min(w.minLon, lon), max(w.maxLon, lon)
		w.minLat, w.maxLat = min(w.minLat, lat), max(w.maxLat, lat)
		return true
	}
	for k := 0; k <= windowSamples; k++ {
		i, j := k*(v.w-1)/windowSamples, k*(v.h-1)/windowSamples
		if !sample(i, 0) || !sample(i, v.h-1) || !sample(0, j) || !sample(v.w-1, j) {
			return window{}, false
		}
	}
	if w.maxLon-w.minLon > 90 {
		return window{}, false // wrapped across the antimeridian
	}
	w.minLon, w.maxLon = w.minLon-windowMargin, w.maxLon+windowMargin
	w.minLat, w.maxLat = w.minLat-windowMargin, w.maxLat+windowMargin
	return w, true
}

// misses reports whether polygon p lies wholly outside the window.
func (w window) misses(p basemap.Polygon) bool { return w.missesPoints(p...) }

// missesPoints reports whether the lon/lat box of the given point runs lies
// wholly outside the window.
func (w window) missesPoints(rings ...[][2]float64) bool {
	minLon, minLat, maxLon, maxLat := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, ring := range rings {
		for _, pt := range ring {
			minLon, maxLon = min(minLon, pt[0]), max(maxLon, pt[0])
			minLat, maxLat = min(minLat, pt[1]), max(maxLat, pt[1])
		}
	}
	return maxLon < w.minLon || minLon > w.maxLon || maxLat < w.minLat || minLat > w.maxLat
}

// drawFills draws land and, when the style has lakes, both lake layers in
// water colour (basemap.py:34-56, png.py:166-195). Fills are antialiased, as
// Agg draws them; a view outside the basemap's coverage simply has none.
func (r *Renderer) drawFills(dc *gg.Context, v view) {
	win, bounded := v.bounds()
	fill := func(polys []basemap.Polygon, c color.RGBA) {
		dc.SetColor(c)
		dc.SetFillRuleEvenOdd()
		for _, p := range polys {
			if bounded && !r.noCull && win.misses(p) {
				continue
			}
			var any bool
			for _, ring := range p {
				for k, pt := range ring {
					px, py, ok := v.project(pt[0], pt[1])
					if !ok {
						continue
					}
					if k == 0 {
						dc.MoveTo(px, py)
					} else {
						dc.LineTo(px, py)
					}
					any = true
				}
				dc.ClosePath()
			}
			if any {
				dc.Fill()
			} else {
				dc.ClearPath()
			}
		}
	}
	fill(r.data.Land, landColor())
	if r.style.ShowLakes {
		water := waterColor()
		fill(r.data.Lakes, water)
		fill(r.data.LakesNA, water)
	}
}
