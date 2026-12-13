package png

import (
	"image/color"
	"math"
	"strings"

	"github.com/fogleman/gg"

	"github.com/jacaudi/radar/internal/basemap"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/scan"
)

// Line colours and widths. Widths are points, as matplotlib takes them, and
// scale with the dpi.
func lakeOutlineColor() color.RGBA { return color.RGBA{R: 0x4a, G: 0x6d, B: 0xa7, A: 255} } // basemap.py:27
func countyColor() color.RGBA      { return color.RGBA{R: 0xd0, G: 0xd0, B: 0xd0, A: 255} } // basemap.py:28
func interstateColor() color.RGBA  { return color.RGBA{R: 0xb0, G: 0x4a, B: 0x3a, A: 255} } // basemap.py:30
func secondaryColor() color.RGBA   { return color.RGBA{R: 0x88, G: 0x88, B: 0x88, A: 255} } // basemap.py:31
func grayColor() color.RGBA        { return color.RGBA{R: 0x80, G: 0x80, B: 0x80, A: 255} } // matplotlib "gray" (#808080), png.py:175, 200
func blackColor() color.RGBA       { return color.RGBA{A: 255} }                            // "black", png.py:178

const (
	countyPt     = 0.3 // basemap.py:84
	statePt      = 0.5 // png.py:175
	coastPt      = 0.5 // png.py:178
	borderPt     = 0.5 // png.py:200
	lakeLinePt   = 0.4 // png.py:192, basemap.py:171
	secondaryPt  = 0.5 // basemap.py:223
	interstatePt = 0.9 // basemap.py:235

	// densifyDeg is the lon/lat step lines are subdivided to before they are
	// projected, so a long segment curves as the projection does (design §6.7.2).
	densifyDeg = 0.05
)

// Marker geometry, points (matplotlib's markersize is the marker's diameter
// or width; the edge stroke adds half its width on each side).
const (
	cityDotPt    = 2.5  // basemap.py:295 markersize
	defaultMewPt = 1.0  // matplotlib's lines.markeredgewidth: a marker without one set, as the city dot and the site's dot
	peakPt       = 7.0  // basemap.py:133 markersize
	peakEdgePt   = 0.7  // basemap.py:136 markeredgewidth
	ringPt       = 10.0 // furniture.py:159 markersize
	ringEdgePt   = 1.2  // furniture.py:162 markeredgewidth
	siteDotPt    = 3.0  // furniture.py:171 markersize

	cityLabelPt  = 7.0 // basemap.py:304 fontsize
	peakLabelPt  = 7.0 // basemap.py:144 fontsize, bold (basemap.py:145)
	siteLabelPt  = 8.0 // furniture.py:182 fontsize, bold
	scaleLabelPt = 7.0 // furniture.py:131 fontsize
	cityHaloPt   = 2.0 // basemap.py:150, 309; furniture.py:139: withStroke linewidth
	siteHaloPt   = 2.5 // furniture.py:191 Stroke linewidth
	labelGapPx   = 4.0 // clear space between a marker and its label: its halo (up to 1.8 px) and the placement pad (ours; Python shifted 0.04 deg / 0.02 deg)
)

func peakFill() color.RGBA { return color.RGBA{R: 0x5a, G: 0x3a, B: 0x26, A: 255} } // basemap.py:134

type peak struct {
	lat, lon float64
	name     string
}

// peaksFor is the curated summit list of a station, keyed on its 4-letter
// ICAO identifier (basemap.py:_PEAKS_BY_STATION); the 3-letter code finds
// nothing.
func peaksFor(icao string) []peak {
	if strings.EqualFold(icao, "KATX") {
		return []peak{
			{48.7768, -121.8145, "Mt Baker"},
			{48.1118, -121.1149, "Glacier Peak"},
			{46.8523, -121.7603, "Mt Rainier"},
			{47.8013, -123.7108, "Mt Olympus"},
		}
	}
	return nil
}

// LabelsDropped is how many labels no renderer call so far found room for.
// It is safe for concurrent use.
func (r *Renderer) LabelsDropped() int64 { return r.dropped.Load() }

// densify subdivides every segment of pts so no step exceeds densifyDeg in
// longitude or latitude; the original vertices are kept.
func densify(pts [][2]float64) [][2]float64 {
	if len(pts) < 2 {
		return pts
	}
	out := make([][2]float64, 0, len(pts))
	out = append(out, pts[0])
	for i := 1; i < len(pts); i++ {
		a, b := pts[i-1], pts[i]
		n := int(math.Ceil(max(math.Abs(b[0]-a[0]), math.Abs(b[1]-a[1])) / densifyDeg))
		for k := 1; k < n; k++ {
			t := float64(k) / float64(n)
			out = append(out, [2]float64{a[0] + (b[0]-a[0])*t, a[1] + (b[1]-a[1])*t})
		}
		out = append(out, b)
	}
	return out
}

// tracePath adds pts to dc's path as one subpath, projected; a point the
// projection leaves undefined breaks the subpath.
func tracePath(dc *gg.Context, v view, pts [][2]float64) {
	started := false
	for _, pt := range pts {
		px, py, ok := v.project(pt[0], pt[1])
		switch {
		case !ok:
			started = false
		case !started:
			dc.MoveTo(px, py)
			started = true
		default:
			dc.LineTo(px, py)
		}
	}
}

// drawLines strokes the basemap's line layers over the radar, in design
// §6.7's order: counties, states, coastline, borders, lake outlines, roads.
// Each layer is one path and one stroke.
func (r *Renderer) drawLines(dc *gg.Context, v view) {
	win, bounded := v.bounds()
	ppt := float64(r.style.DPI) / pointsPerInch
	dc.SetLineCapRound()
	dc.SetLineJoinRound()

	layer := func(c color.RGBA, pt float64, each func(add func(pts [][2]float64))) {
		dc.SetColor(c)
		dc.SetLineWidth(pt * ppt)
		each(func(pts [][2]float64) {
			if bounded && !r.noCull && win.missesPoints(pts) {
				return
			}
			tracePath(dc, v, densify(pts))
		})
		dc.Stroke()
	}
	lines := func(ls []basemap.Line) func(func([][2]float64)) {
		return func(add func([][2]float64)) {
			for _, l := range ls {
				add(l)
			}
		}
	}

	if r.style.ShowCounties {
		layer(countyColor(), countyPt, lines(r.data.Counties))
	}
	layer(grayColor(), statePt, lines(r.data.States))
	layer(blackColor(), coastPt, lines(r.data.Coastline))
	if r.style.ShowBorders {
		layer(grayColor(), borderPt, lines(r.data.Borders))
	}
	if r.style.ShowLakes {
		// Outlines are stroked from the fill polygons. A ring clipped at a
		// coverage-box edge carries a zero-width bridge along that edge, which
		// the stroke draws; one lake in the data has it (Brokopondo, lat 5),
		// beyond reach of any site's view.
		layer(lakeOutlineColor(), lakeLinePt, func(add func([][2]float64)) {
			for _, polys := range [][]basemap.Polygon{r.data.Lakes, r.data.LakesNA} {
				for _, p := range polys {
					for _, ring := range p {
						add(ring)
					}
				}
			}
		})
	}
	if r.style.ShowRoads {
		layer(secondaryColor(), secondaryPt, lines(r.data.Secondary))
		layer(interstateColor(), interstatePt, lines(r.data.Interstates)) // after the secondaries, so interstates win at crossings
	}
}

// marker is something drawn that labels must keep clear of.
type marker struct {
	kind string
	box  rect
}

// report is what a render drew on top of the radar: the markers, the labels
// it placed and how many it dropped. Tests read it; callers only see the
// renderer's LabelsDropped counter.
type report struct {
	markers []marker
	labels  []placedLabel
	dropped int
}

// spot is a point on the map, in pixels, with the name its label carries.
type spot struct {
	x, y float64
	name string
}

// annotator draws one render's markers, furniture and labels onto the map.
type annotator struct {
	dc    *gg.Context
	v     view
	style config.Style
	faces *faceCache
	ppt   float64 // pixels per point
	rep   *report
}

// annotate draws, over the lines, the city dots, peaks, radar marker, scale
// bar, north arrow, the overlays in ov (issue #49) and labels (design §6.7's
// order) and returns what it drew.
// The cities and peaks are those inside Python's lon/lat window
// (png.py:135-164) that also fall inside the map.
func (r *Renderer) annotate(dc *gg.Context, v view, d *scan.DecodedScan, centerLat, centerLon float64, opts scan.RenderOptions) *report {
	dpi := float64(r.style.DPI)
	a := &annotator{dc: dc, v: v, style: r.style, faces: newFaceCache(r.fonts, dpi), ppt: dpi / pointsPerInch, rep: &report{}}
	cities, peaks := r.selectSpots(v, d, centerLat, centerLon)

	// Markers, in z-order: city dots, peaks, the radar's ring and dot.
	cityR := (cityDotPt + defaultMewPt) / 2 * a.ppt
	peakR := (peakPt/2 + peakEdgePt/2) * a.ppt
	ringR := (ringPt/2 + ringEdgePt/2) * a.ppt
	for _, c := range cities {
		a.cityDot(c, cityR)
	}
	for _, p := range peaks {
		a.peakMarker(p, peakR)
	}
	site, hasSite := a.siteMarker(d, ringR)
	scaleLabel, hasScale := a.scaleBar()
	a.northArrow()
	// Overlays over the basemap's markers: the ProbSevere outlines, then
	// the storm tracks, thinner, on top of them.
	probs := a.probSevere(opts.Overlays.ProbSevere, opts.ProbMin.PNG())
	storms := a.stormTracks(opts.Overlays.StormTracks, opts.TrackLimit)

	// Labels, in placement order: radar marker, scale bar, storm IDs,
	// ProbSevere probabilities, peaks, cities. The overlays' labels go before
	// the basemap's names: a caller asked for them.
	obstacles := make([]rect, 0, len(a.rep.markers))
	for _, m := range a.rep.markers {
		obstacles = append(obstacles, m.box)
	}
	p := newPlacer(rect{0, 0, float64(v.w), float64(v.h)}, obstacles, r.style.DeconflictLabels)
	try := func(spec labelSpec) {
		if lb, ok := p.place(spec); ok {
			lb.draw(dc)
		} else {
			a.rep.dropped++
		}
	}
	if hasSite {
		spec := a.faces.newSpec(kindRadar, d.Site.Code, true, siteLabelPt, siteHaloPt)
		spec.cands = ringCandidates(site.x, site.y, spec.w, spec.h, ringR+labelGapPx, dirE)
		try(spec)
	}
	if hasScale {
		try(scaleLabel)
	}
	for _, s := range storms {
		try(a.stormLabel(s))
	}
	for _, spec := range probs {
		try(spec)
	}
	for _, pk := range peaks {
		spec := a.faces.newSpec(kindPeak, pk.name, true, peakLabelPt, cityHaloPt)
		spec.cands = ringCandidates(pk.x, pk.y, spec.w, spec.h, peakR+labelGapPx, dirNE)
		try(spec)
	}
	for _, c := range cities {
		spec := a.faces.newSpec(kindCity, c.name, false, cityLabelPt, cityHaloPt)
		spec.cands = ringCandidates(c.x, c.y, spec.w, spec.h, cityR+labelGapPx, dirNE)
		try(spec)
	}
	a.rep.labels = p.placed
	if a.rep.dropped > 0 {
		r.dropped.Add(int64(a.rep.dropped))
	}
	return a.rep
}

// selectSpots picks the cities (in Natural Earth record order) and peaks to
// mark: those the style asks for, inside Python's lon/lat window and inside
// the map.
func (r *Renderer) selectSpots(v view, d *scan.DecodedScan, centerLat, centerLon float64) (cities, peaks []spot) {
	west, east, south, north := lonLatWindow(v, centerLat, centerLon)
	pick := func(lon, lat float64, name string) (spot, bool) {
		if lon < west || lon > east || lat < south || lat > north {
			return spot{}, false
		}
		return v.onMap(lon, lat, name)
	}
	if r.style.ShowCities {
		for _, p := range r.data.Places {
			if s, ok := pick(p.Lon, p.Lat, p.Name); ok && p.ScaleRank <= r.style.CitiesMaxScaleRank {
				cities = append(cities, s)
			}
		}
	}
	if r.style.ShowPeaks {
		for _, p := range peaksFor(d.Site.ICAO) {
			if s, ok := pick(p.lon, p.lat, p.name); ok {
				peaks = append(peaks, s)
			}
		}
	}
	return cities, peaks
}

// onMap projects lon/lat and reports false when the point is off the map.
func (v view) onMap(lon, lat float64, name string) (spot, bool) {
	x, y, ok := v.project(lon, lat)
	if !ok || x < 0 || x > float64(v.w) || y < 0 || y > float64(v.h) {
		return spot{}, false
	}
	return spot{x, y, name}, true
}

func (a *annotator) addMarker(kind string, x0, y0, x1, y1 float64) {
	a.rep.markers = append(a.rep.markers, marker{kind, rect{x0, y0, x1, y1}})
}

// cityDot draws a filled dot of radius r (basemap.py:295).
func (a *annotator) cityDot(c spot, r float64) {
	a.dc.SetColor(blackColor())
	a.dc.DrawCircle(c.x, c.y, r)
	a.dc.Fill()
	a.addMarker(kindCity, c.x-r, c.y-r, c.x+r, c.y+r)
}

// peakMarker draws a brown triangle with a black edge (basemap.py:130-137);
// r is the half-size with the edge.
func (a *annotator) peakMarker(p spot, r float64) {
	s := peakPt / 2 * a.ppt
	a.dc.NewSubPath()
	a.dc.MoveTo(p.x, p.y-s)
	a.dc.LineTo(p.x-s, p.y+s)
	a.dc.LineTo(p.x+s, p.y+s)
	a.dc.ClosePath()
	a.dc.SetColor(peakFill())
	a.dc.FillPreserve()
	a.dc.SetColor(blackColor())
	a.dc.SetLineWidth(peakEdgePt * a.ppt)
	a.dc.SetLineJoinRound()
	a.dc.Stroke()
	a.addMarker(kindPeak, p.x-r, p.y-r, p.x+r, p.y+r)
}

// siteMarker draws the radar's ring and dot (furniture.py:149-178) and
// returns its position; false when the style switches it off or the site is
// off the map.
func (a *annotator) siteMarker(d *scan.DecodedScan, ringR float64) (spot, bool) {
	if !a.style.ShowRadarMarker {
		return spot{}, false
	}
	site, ok := a.v.onMap(d.RadarLon, d.RadarLat, d.Site.Code)
	if !ok {
		return spot{}, false
	}
	x, y := site.x, site.y
	a.dc.SetColor(blackColor())
	a.dc.SetLineWidth(ringEdgePt * a.ppt)
	a.dc.DrawCircle(x, y, ringPt/2*a.ppt)
	a.dc.Stroke()
	a.dc.DrawCircle(x, y, (siteDotPt+defaultMewPt)/2*a.ppt)
	a.dc.Fill()
	a.addMarker(kindRadar, x-ringR, y-ringR, x+ringR, y+ringR)
	return site, true
}

// scaleBar draws the bar and returns its label's spec, which has the one
// position Python gives it: centred above the bar.
func (a *annotator) scaleBar() (labelSpec, bool) {
	if !a.style.ShowScaleBar {
		return labelSpec{}, false
	}
	x0, x1, y := scaleBarEnds(a.v, scaleBarKM)
	half := scaleBarPt * a.ppt / 2
	a.dc.SetColor(blackColor())
	a.dc.SetLineWidth(scaleBarPt * a.ppt)
	a.dc.SetLineCapSquare()
	a.dc.DrawLine(x0, y, x1, y)
	a.dc.Stroke()
	a.addMarker(kindScale, x0-half, y-half, x1+half, y+half)
	spec := a.faces.newSpec(kindScale, "20 km", false, scaleLabelPt, cityHaloPt)
	top := y - scaleLabelRise*float64(a.v.h) - spec.h
	spec.cands = [][2]float64{{(x0+x1)/2 - spec.w/2, top}}
	return spec, true
}

// northArrow draws the arrow and its letter when the style asks for them.
func (a *annotator) northArrow() {
	if !a.style.ShowNorthArrow {
		return
	}
	box, letter := drawNorthArrow(a.dc, a.v, a.faces, a.ppt)
	a.rep.markers = append(a.rep.markers, marker{kindNorth, box})
	letter.draw(a.dc)
}

// lonLatWindow is Python's lon/lat extent of the view (png.py:135-164): the
// E–W half-width is range_km at 111 km per degree of latitude, widened by
// 1/cos(lat) in longitude, and the N–S half-height scales with the map's
// aspect. It selects the cities and peaks.
func lonLatWindow(v view, centerLat, centerLon float64) (west, east, south, north float64) {
	rangeKM := v.rx / 1000
	aspect := float64(v.h) / float64(v.w)
	dLon := rangeKM / (111.0 * max(math.Cos(centerLat*math.Pi/180), 1e-6))
	dLat := rangeKM / 111.0 * aspect
	return centerLon - dLon, centerLon + dLon, centerLat - dLat, centerLat + dLat
}
