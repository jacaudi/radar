package png

import (
	"cmp"
	"image/color"
	"math"
	"slices"
	"strconv"

	"github.com/jacaudi/radar/internal/scan"
)

// kindProbSevere is a ProbSevere object's probability label.
const kindProbSevere = "prob_severe"

// The ProbSevere overlay's look (owner, issue #50, 2026-12-12): each object
// drawn is outlined in its ProbSevere colour over a dark edge, never filled,
// so the reflectivity under it reads as it is, and labelled with its
// ProbSevere as a bare number.
const (
	probLinePt  = 1.8 // the coloured outline
	probEdgePt  = 3.0 // the dark edge under it
	probLabelPt = 7.0 // the probability, bold, as the storm IDs are
)

func probEdge() color.RGBA { return color.RGBA{R: 0x1a, G: 0x1a, B: 0x1a, A: 255} }

// probAnchor is one point of the ProbSevere ramp.
type probAnchor struct {
	p int
	c color.RGBA
}

// probRamp is our own ramp in the colour order of the AWIPS ProbSevere
// display, whose colour bar the CIMSS ProbSevere Quick Guide shows
// (https://cimss.ssec.wisc.edu/probsevere/wp-content/uploads/sites/29/2025/11/ProbSevere_QuickGuide.pdf):
// grey at 0, violet by 10, blue by 25, light blue by 40, pale at 50, pink
// at 60 and magenta from 70. The values are ours; the dark edge keeps the
// pale middle readable on the light land fill. Between anchors the colour
// is interpolated linearly.
func probRamp() []probAnchor {
	return []probAnchor{
		{0, color.RGBA{0x70, 0x70, 0x70, 0xff}},
		{10, color.RGBA{0x8c, 0x3c, 0xf0, 0xff}},
		{25, color.RGBA{0x2f, 0x4f, 0xe0, 0xff}},
		{40, color.RGBA{0x8f, 0xc4, 0xf5, 0xff}},
		{50, color.RGBA{0xd4, 0xd4, 0xf2, 0xff}},
		{60, color.RGBA{0xdc, 0x8c, 0xf2, 0xff}},
		{70, color.RGBA{0xe8, 0x40, 0xf0, 0xff}},
		{100, color.RGBA{0xe0, 0x20, 0xe0, 0xff}},
	}
}

// probColor is the colour of a ProbSevere of p percent, clamped to 0-100.
func probColor(p int) color.RGBA {
	ramp := probRamp()
	p = min(max(p, 0), 100)
	for i := 1; i < len(ramp); i++ {
		lo, hi := ramp[i-1], ramp[i]
		if p > hi.p {
			continue
		}
		f := float64(p-lo.p) / float64(hi.p-lo.p)
		mix := func(a, b uint8) uint8 { return uint8(math.Round(float64(a) + f*(float64(b)-float64(a)))) }
		return color.RGBA{mix(lo.c.R, hi.c.R), mix(lo.c.G, hi.c.G), mix(lo.c.B, hi.c.B), 0xff}
	}
	return ramp[len(ramp)-1].c
}

// probSevere draws the objects of ps that meet the map at or above the
// threshold, lowest ProbSevere first so the highest is on top, and sets
// ps.InView and ps.Shown. It returns the drawn objects' labels, highest
// ProbSevere first, so the label placer keeps the most severe when space is
// short. A nil ps draws nothing.
func (a *annotator) probSevere(ps *scan.ProbSevere, threshold int) []labelSpec {
	if ps == nil {
		return nil
	}
	type shown struct {
		o   *scan.ProbSevereObject
		top spot // the outline's highest point on the map, where its label goes
	}
	var drawn []shown
	ps.InView = 0
	for i := range ps.Objects {
		o := &ps.Objects[i]
		top, in := a.probTop(o.Ring)
		if !in {
			continue
		}
		ps.InView++
		if o.Severe >= threshold {
			drawn = append(drawn, shown{o, top})
		}
	}
	ps.Shown = len(drawn)
	if len(drawn) == 0 {
		return nil
	}
	slices.SortStableFunc(drawn, func(x, y shown) int { return cmp.Compare(x.o.Severe, y.o.Severe) })
	dc, ppt := a.dc, a.ppt
	dc.Push()
	defer dc.Pop()
	dc.SetLineCapRound()
	dc.SetLineJoinRound()
	for _, s := range drawn {
		tracePath(dc, a.v, s.o.Ring)
		dc.SetColor(probEdge())
		dc.SetLineWidth(probEdgePt * ppt)
		dc.StrokePreserve()
		dc.SetColor(probColor(s.o.Severe))
		dc.SetLineWidth(probLinePt * ppt)
		dc.Stroke()
	}
	specs := make([]labelSpec, 0, len(drawn))
	for _, s := range slices.Backward(drawn) {
		if s.top.y > float64(a.v.h) { // the outline meets the map, its vertices do not
			continue
		}
		spec := a.faces.newSpec(kindProbSevere, strconv.Itoa(s.o.Severe), true, probLabelPt, cityHaloPt)
		spec.cands = ringCandidates(s.top.x, s.top.y, spec.w, spec.h, probEdgePt/2*ppt+labelGapPx, dirN)
		specs = append(specs, spec)
	}
	return specs
}

// probTop reports whether a ring meets the map, by its projected bounding
// box, and returns its highest vertex on the map; when no vertex is on the
// map (an outline around or across the whole map), the spot's y is past
// the map's bottom.
func (a *annotator) probTop(ring [][2]float64) (spot, bool) {
	w, h := float64(a.v.w), float64(a.v.h)
	box := rect{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	top := spot{y: math.Inf(1)}
	for _, pt := range ring {
		x, y, ok := a.v.project(pt[0], pt[1])
		if !ok {
			continue
		}
		box = rect{min(box.x0, x), min(box.y0, y), max(box.x1, x), max(box.y1, y)}
		if x >= 0 && x <= w && y >= 0 && y <= h && y < top.y {
			top = spot{x: x, y: y}
		}
	}
	return top, box.x0 <= w && box.x1 >= 0 && box.y0 <= h && box.y1 >= 0
}
