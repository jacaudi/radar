package png

import (
	"math"
	"slices"

	"github.com/fogleman/gg"
	"golang.org/x/image/font"
)

// What a placed label or a marker is, for the report a render keeps.
const (
	kindCity  = "city"
	kindPeak  = "peak"
	kindRadar = "radar"
	kindScale = "scale"
	kindNorth = "north"
)

// rect is an axis-aligned box in map pixels, y down.
type rect struct{ x0, y0, x1, y1 float64 }

// overlaps reports whether r and o share area; boxes that only touch do not.
func (r rect) overlaps(o rect) bool {
	return r.x0 < o.x1 && o.x0 < r.x1 && r.y0 < o.y1 && o.y0 < r.y1
}

func (r rect) inflate(d float64) rect { return rect{r.x0 - d, r.y0 - d, r.x1 + d, r.y1 + d} }

// within reports whether r lies inside o.
func (r rect) within(o rect) bool {
	return r.x0 >= o.x0 && r.y0 >= o.y0 && r.x1 <= o.x1 && r.y1 <= o.y1
}

// dir is where a label sits relative to its point.
type dir int

const (
	dirNE dir = iota
	dirE
	dirNW
	dirW
	dirSE
	dirSW
	dirN
	dirS
	dirCount
)

func (d dir) String() string {
	switch d {
	case dirNE:
		return "NE"
	case dirE:
		return "E"
	case dirNW:
		return "NW"
	case dirW:
		return "W"
	case dirSE:
		return "SE"
	case dirSW:
		return "SW"
	case dirN:
		return "N"
	case dirS:
		return "S"
	case dirCount:
		return "count"
	}
	return "unknown"
}

// labelPadPx is the clear space kept between a label's halo and its
// neighbours when placing.
const labelPadPx = 1.0

// ringCandidates are the eight top-left corners a w×h text box can take
// around the point (px, py), gap pixels clear of it, first one first and the
// rest in the order up-right, right, up-left, left, down-right, down-left, up,
// down. Pixel offsets, so the look does not change with the zoom; Python's
// default was a fixed 0.04° / 0.02° shift (basemap.py:208-209, 270-271).
func ringCandidates(px, py, w, h, gap float64, first dir) [][2]float64 {
	at := func(d dir) [2]float64 {
		switch d {
		case dirNE:
			return [2]float64{px + gap, py - h - gap/2}
		case dirE:
			return [2]float64{px + gap, py - h/2}
		case dirNW:
			return [2]float64{px - gap - w, py - h - gap/2}
		case dirW:
			return [2]float64{px - gap - w, py - h/2}
		case dirSE:
			return [2]float64{px + gap, py + gap/2}
		case dirSW:
			return [2]float64{px - gap - w, py + gap/2}
		case dirN:
			return [2]float64{px - w/2, py - h - gap}
		case dirS, dirCount:
			return [2]float64{px - w/2, py + gap}
		}
		return [2]float64{px, py}
	}
	out := make([][2]float64, 0, dirCount)
	out = append(out, at(first))
	for d := range dirCount {
		if d != first {
			out = append(out, at(d))
		}
	}
	return out
}

// labelSpec is one label to place: its text, size, the halo drawn around it
// and the top-left corners it may take, preferred first.
type labelSpec struct {
	kind, text string
	face       font.Face
	size       float64 // font size in pixels, for the baseline
	w, h       float64 // the text's own box
	halo       float64 // radius of the white halo, pixels
	cands      [][2]float64
}

// placedLabel is a label with the corner it was given.
type placedLabel struct {
	spec      labelSpec
	kind      string
	text      string
	at        [2]float64 // top-left of the text box
	box       rect       // the text box plus its halo
	atDefault bool       // the label took its first candidate
}

// placer places labels greedily: each takes its first candidate that lies
// inside the map and clear of every obstacle and every label placed before it.
// With deconfliction off every label takes its first candidate and nothing is
// checked.
type placer struct {
	bounds     rect
	obstacles  []rect
	placed     []placedLabel
	deconflict bool
}

func newPlacer(bounds rect, obstacles []rect, deconflict bool) *placer {
	return &placer{bounds: bounds, obstacles: slices.Clone(obstacles), deconflict: deconflict}
}

func (p *placer) free(box rect) bool {
	if !box.within(p.bounds) {
		return false
	}
	padded := box.inflate(labelPadPx)
	if slices.ContainsFunc(p.obstacles, padded.overlaps) {
		return false
	}
	for i := range p.placed {
		if padded.overlaps(p.placed[i].box) {
			return false
		}
	}
	return true
}

// place gives s a position, or reports false when no candidate is free.
func (p *placer) place(s labelSpec) (placedLabel, bool) {
	for i, c := range s.cands {
		box := rect{c[0], c[1], c[0] + s.w, c[1] + s.h}.inflate(s.halo)
		if p.deconflict && !p.free(box) {
			continue
		}
		lb := placedLabel{spec: s, kind: s.kind, text: s.text, at: c, box: box, atDefault: i == 0}
		p.placed = append(p.placed, lb)
		return lb, true
	}
	return placedLabel{}, false
}

// haloSteps is how many times a label's text is stamped in white around its
// position to make the halo; matplotlib's withStroke strokes the glyph
// outlines instead, which gg cannot do.
const haloSteps = 16

// draw paints the label: a white halo, then the text in black (every label of
// basemap.py and furniture.py is black).
func (lb placedLabel) draw(dc *gg.Context) {
	s := lb.spec
	baseline := lb.at[1] + lineAscent*s.size
	dc.SetFontFace(s.face)
	dc.SetRGB(1, 1, 1)
	for k := range haloSteps {
		a := 2 * math.Pi * float64(k) / haloSteps
		dc.DrawString(s.text, lb.at[0]+s.halo*math.Cos(a), baseline+s.halo*math.Sin(a))
	}
	dc.SetRGB(0, 0, 0)
	dc.DrawString(s.text, lb.at[0], baseline)
}

// faceKey identifies a face within one render.
type faceKey struct {
	bold bool
	pt   float64
}

// faceCache creates each face a render needs once; a font.Face is not safe
// for concurrent use, so a cache belongs to one render.
type faceCache struct {
	fonts *fontSet
	dpi   float64
	m     map[faceKey]font.Face
}

func newFaceCache(fonts *fontSet, dpi float64) *faceCache {
	return &faceCache{fonts: fonts, dpi: dpi, m: map[faceKey]font.Face{}}
}

//nolint:ireturn // newFace returns the interface; callers need font.Face
func (c *faceCache) get(bold bool, pt float64) font.Face {
	k := faceKey{bold, pt}
	f, ok := c.m[k]
	if !ok {
		ttf := c.fonts.regular
		if bold {
			ttf = c.fonts.bold
		}
		f = newFace(ttf, pt, c.dpi)
		c.m[k] = f
	}
	return f
}

// newSpec measures text at pt points and returns a spec with no candidates yet.
func (c *faceCache) newSpec(kind, text string, bold bool, pt, haloPt float64) labelSpec {
	face := c.get(bold, pt)
	size := pt * c.dpi / pointsPerInch
	return labelSpec{
		kind: kind, text: text, face: face, size: size,
		w: measure(face, text), h: (lineAscent + lineDescent) * size,
		halo: haloPt / 2 * c.dpi / pointsPerInch,
	}
}
