package png

import (
	"github.com/jacaudi/radar/internal/scan"
)

// kindStorm is a storm cell's current-position marker and its ID label.
const kindStorm = "storm"

// The storm-track overlay's look (issue #49): the past track a solid line
// with a dot at each past position, the current position an open circle, the
// forecast track a dashed line with a cross at each 15-minute position, and
// the storm ID beside the circle. Every line is black on a white casing, so
// it reads over the reflectivity colours and over the land fill alike.
const (
	trackPt       = 1.0 // the track lines
	trackCasingPt = 2.6 // the white line under them
	pastDotPt     = 3.0 // a past position's dot, diameter
	stormRingPt   = 7.0 // the current position's circle, diameter
	stormEdgePt   = 1.2 // its edge
	forecastPt    = 5.0 // a forecast position's cross, width
	dashOnPt      = 3.0 // the forecast line's dash
	dashOffPt     = 2.0 // and its gap
	stormLabelPt  = 7.0 // the storm ID, bold
)

// stormTracks draws st's cells over the map and returns, for each cell whose
// current position is on the map, the spot its ID label is placed around.
// Each such cell's circle is a marker labels keep clear of. A nil st or one
// with no cells draws nothing.
func (a *annotator) stormTracks(st *scan.StormTracks) []spot {
	if st == nil || len(st.Cells) == 0 {
		return nil
	}
	dc, ppt := a.dc, a.ppt
	// Whatever is drawn after the tracks gets the context as it was.
	dc.Push()
	defer dc.Pop()
	dc.SetLineCapRound()
	dc.SetLineJoinRound()
	// Lines first, casing under ink, so no line crosses a marker.
	line := func(pts [][2]float64, dashed bool) {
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
	for _, c := range st.Cells {
		if len(c.Past) > 0 {
			line(append([][2]float64{c.Current}, c.Past...), false)
		}
		if len(c.Forecast) > 0 {
			line(append([][2]float64{c.Current}, c.Forecast...), true)
		}
	}
	var spots []spot
	ringR := (stormRingPt/2 + stormEdgePt/2) * ppt
	for _, c := range st.Cells {
		for _, pt := range c.Past {
			x, y, ok := a.v.project(pt[0], pt[1])
			if !ok {
				continue
			}
			dc.SetRGB(0, 0, 0)
			dc.DrawCircle(x, y, pastDotPt/2*ppt)
			dc.Fill()
		}
		for _, pt := range c.Forecast {
			x, y, ok := a.v.project(pt[0], pt[1])
			if !ok {
				continue
			}
			h := forecastPt / 2 * ppt
			dc.SetRGB(0, 0, 0)
			dc.SetLineWidth(stormEdgePt * ppt)
			dc.DrawLine(x-h, y, x+h, y)
			dc.DrawLine(x, y-h, x, y+h)
			dc.Stroke()
		}
		x, y, ok := a.v.project(c.Current[0], c.Current[1])
		if !ok {
			continue
		}
		dc.DrawCircle(x, y, stormRingPt/2*ppt)
		dc.SetRGB(1, 1, 1)
		dc.FillPreserve()
		dc.SetRGB(0, 0, 0)
		dc.SetLineWidth(stormEdgePt * ppt)
		dc.Stroke()
		if s, on := a.v.onMap(c.Current[0], c.Current[1], c.ID); on {
			a.addMarker(kindStorm, x-ringR, y-ringR, x+ringR, y+ringR)
			spots = append(spots, s)
		}
	}
	return spots
}

// stormLabel is the label spec of a storm cell's ID around its circle.
func (a *annotator) stormLabel(s spot) labelSpec {
	spec := a.faces.newSpec(kindStorm, s.name, true, stormLabelPt, cityHaloPt)
	ringR := (stormRingPt/2 + stormEdgePt/2) * a.ppt
	spec.cands = ringCandidates(s.x, s.y, spec.w, spec.h, ringR+labelGapPx, dirNE)
	return spec
}
