package png

import (
	"math"
	"slices"

	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
)

// kindStorm is a storm cell's current-position marker and its ID label.
const kindStorm = "storm"

// The storm-track overlay's look (issue #49, owner 2026-12-12): the
// forecast track (storm_tracks) a solid line with a dot at each 15-minute
// position, the past track (storm_track_history) a dashed line with a cross
// at each past position, the current position an open circle and the storm
// ID beside it. Every line is black on a white casing, so it reads over the
// reflectivity colours and over the land fill alike.
const (
	trackPt       = 1.0 // the track lines
	trackCasingPt = 2.6 // the white line under them
	dotPt         = 3.0 // a forecast position's dot, diameter
	crossPt       = 5.0 // a past position's cross, width
	stormRingPt   = 7.0 // the current position's circle, diameter
	stormEdgePt   = 1.2 // its edge, and a cross's strokes
	dashOnPt      = 3.0 // the past track's dash
	dashOffPt     = 2.0 // and its gap
	stormLabelPt  = 7.0 // the storm ID, bold
)

// The track limit's auto rule (owner, issue #49): at most autoCells cells at
// the default map size, scaled by map area and never below minAutoCells, none
// within autoSpacingPx of a stronger kept cell.
const (
	autoCells     = 12
	minAutoCells  = 3
	autoSpacingPx = 50.0
)

// stormTracks draws the cells of st that limit keeps: the tracks st asks
// for, then each cell's current position, and sets st.Shown to how many it
// drew. It returns, for each drawn cell whose current position is on the
// map, the spot its ID label is placed around; each such cell's circle is a
// marker labels keep clear of. A nil st or one with no cells draws nothing.
func (a *annotator) stormTracks(st *scan.StormTracks, limit scan.TrackLimit) []spot {
	if st == nil || len(st.Cells) == 0 {
		return nil
	}
	cells := a.keepCells(st.Cells, limit)
	st.Shown = len(cells)
	// Whatever is drawn after the tracks gets the context as it was.
	a.dc.Push()
	defer a.dc.Pop()
	a.dc.SetLineCapRound()
	a.dc.SetLineJoinRound()
	// Lines first, so no line crosses a marker.
	for _, c := range cells {
		if st.History && len(c.Past) > 0 {
			a.trackLine(append([][2]float64{c.Current}, c.Past...), true)
		}
		if st.Forecast && len(c.Forecast) > 0 {
			a.trackLine(append([][2]float64{c.Current}, c.Forecast...), false)
		}
	}
	var spots []spot
	for _, c := range cells {
		if st.History {
			a.trackMarks(c.Past, a.cross)
		}
		if st.Forecast {
			a.trackMarks(c.Forecast, a.dot)
		}
		if s, ok := a.stormCircle(c); ok {
			spots = append(spots, s)
		}
	}
	return spots
}

// keepCells is the cells limit keeps, strongest first: every cell for all;
// else only cells whose current position is on the map, the n strongest for
// an explicit n, and for auto the strongest, at most autoCap, none within
// autoSpacingPx of a stronger kept one.
func (a *annotator) keepCells(cells []scan.StormCell, limit scan.TrackLimit) []scan.StormCell {
	if limit.All {
		return cells
	}
	capN, spacing := limit.N, 0.0
	if capN == 0 {
		capN, spacing = a.autoCap(), autoSpacingPx
	}
	var kept []scan.StormCell
	var at []spot
	for _, i := range render.StrongestFirst(cells) {
		if len(kept) == capN {
			break
		}
		c := cells[i]
		s, on := a.v.onMap(c.Current[0], c.Current[1], c.ID)
		if !on || slices.ContainsFunc(at, func(k spot) bool { return math.Hypot(s.x-k.x, s.y-k.y) < spacing }) {
			continue
		}
		kept, at = append(kept, c), append(at, s)
	}
	return kept
}

// autoCap is auto's cell cap for this map: autoCells at the default request's
// map, scaled by map area, never below minAutoCells.
func (a *annotator) autoCap() int {
	l, err := newLayout(scan.DefaultRenderOptions(), a.style)
	if err != nil {
		return autoCells
	}
	scale := float64(a.v.w*a.v.h) / float64(l.ax.Dx()*l.ax.Dy())
	return max(minAutoCells, int(math.Round(autoCells*scale)))
}

// trackLine strokes a track through pts, black on a white casing, dashed or
// solid.
func (a *annotator) trackLine(pts [][2]float64, dashed bool) {
	dc, ppt := a.dc, a.ppt
	dc.SetRGB(1, 1, 1)
	dc.SetLineWidth(trackCasingPt * ppt)
	tracePath(dc, a.v, pts)
	dc.Stroke()
	dc.SetRGB(0, 0, 0)
	dc.SetLineWidth(trackPt * ppt)
	if dashed {
		dc.SetDash(dashOnPt*ppt, dashOffPt*ppt)
	}
	tracePath(dc, a.v, pts)
	dc.Stroke()
	dc.SetDash()
}

// trackMarks draws mark at each of pts the projection places.
func (a *annotator) trackMarks(pts [][2]float64, mark func(x, y float64)) {
	for _, pt := range pts {
		if x, y, ok := a.v.project(pt[0], pt[1]); ok {
			mark(x, y)
		}
	}
}

// dot is a forecast position's mark.
func (a *annotator) dot(x, y float64) {
	a.dc.SetRGB(0, 0, 0)
	a.dc.DrawCircle(x, y, dotPt/2*a.ppt)
	a.dc.Fill()
}

// cross is a past position's mark.
func (a *annotator) cross(x, y float64) {
	h := crossPt / 2 * a.ppt
	a.dc.SetRGB(0, 0, 0)
	a.dc.SetLineWidth(stormEdgePt * a.ppt)
	a.dc.DrawLine(x-h, y, x+h, y)
	a.dc.DrawLine(x, y-h, x, y+h)
	a.dc.Stroke()
}

// stormCircle draws c's current position and, when it is on the map, records
// its circle as a marker and returns the spot its label goes around.
func (a *annotator) stormCircle(c scan.StormCell) (spot, bool) {
	x, y, ok := a.v.project(c.Current[0], c.Current[1])
	if !ok {
		return spot{}, false
	}
	dc, ppt := a.dc, a.ppt
	dc.DrawCircle(x, y, stormRingPt/2*ppt)
	dc.SetRGB(1, 1, 1)
	dc.FillPreserve()
	dc.SetRGB(0, 0, 0)
	dc.SetLineWidth(stormEdgePt * ppt)
	dc.Stroke()
	s, on := a.v.onMap(c.Current[0], c.Current[1], c.ID)
	if !on {
		return spot{}, false
	}
	r := (stormRingPt/2 + stormEdgePt/2) * ppt
	a.addMarker(kindStorm, x-r, y-r, x+r, y+r)
	return s, true
}

// stormLabel is the label spec of a storm cell's ID around its circle.
func (a *annotator) stormLabel(s spot) labelSpec {
	spec := a.faces.newSpec(kindStorm, s.name, true, stormLabelPt, cityHaloPt)
	ringR := (stormRingPt/2 + stormEdgePt/2) * a.ppt
	spec.cands = ringCandidates(s.x, s.y, spec.w, spec.h, ringR+labelGapPx, dirNE)
	return spec
}
