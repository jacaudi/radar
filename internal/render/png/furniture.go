package png

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"

	"github.com/fogleman/gg"
	"golang.org/x/image/font"

	"github.com/jacaudi/radar/internal/catalog"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
)

// Strip and colour-bar geometry, in inches and points as furniture.py has it,
// so the room text needs follows the dpi and nothing else.
const (
	colorbarStripIn = 0.50 // furniture.py:28
	colorbarGapIn   = 0.02 // furniture.py:29: from the strip's top to the bar
	colorbarBarIn   = 0.26 // furniture.py:30
	colorbarUnitIn  = 0.45 // furniture.py:32: the unit owns this much of the bar's right end
	colorbarStep    = 10   // furniture.py:33
	footerStripIn   = 0.88 // furniture.py:38
	titleStripIn    = 0.30 // furniture.py:42: the footer's line above the map when the footer is off
	lineMarginIn    = 0.10 // furniture.py:270: clear space at each end of the scan's line

	footerPt    = 12.0 // furniture.py:257
	tickLabelPt = 9.0  // furniture.py:78
	unitPt      = 9.0  // furniture.py:92-93, bold
	tickLenPt   = 3.0  // furniture.py:78
	tickPadPt   = 2.0  // furniture.py:78
	unitDropPt  = 5.0  // furniture.py:89: the tick length plus the pad, rounded as the Python does
	outlinePt   = 0.8  // furniture.py:80 and matplotlib's default axes.linewidth

	// DejaVu Sans' "l" rises 1556 and "p" falls 426 of 2048 units per em;
	// matplotlib sizes a text line from "lp" (text.py _get_layout), so these
	// fix where a line's baseline sits when its box is centred or top-aligned.
	lineAscent  = 1556.0 / 2048
	lineDescent = 426.0 / 2048

	pointsPerInch = 72.0
)

// stripHeights are the pixel heights of the title, colour-bar and footer
// strips (png.py:51-62). Python's round() is half-to-even.
func stripHeights(style config.Style) (title, bar, footer int) {
	px := func(inches float64) int { return int(math.RoundToEven(inches * float64(style.DPI))) }
	if !style.ShowFooter {
		title = px(titleStripIn)
	}
	if style.ShowColorbar {
		bar = px(colorbarStripIn)
	}
	if style.ShowFooter {
		footer = px(footerStripIn)
	}
	return title, bar, footer
}

// colorbarTicks is every tenth dBZ on the scale, short of the bar's right end:
// a tick whose label would land in the last colorbarUnitIn of the bar is left
// out, because that is where the unit is drawn (furniture.py:45-57).
func colorbarTicks(vmin, vmax, barWidthIn float64) []int {
	lo := int(math.Ceil(vmin/colorbarStep)) * colorbarStep
	hi := int(math.Floor(vmax/colorbarStep)) * colorbarStep
	last := vmax - (vmax-vmin)*colorbarUnitIn/barWidthIn
	var ticks []int
	for t := lo; t <= hi; t += colorbarStep {
		if float64(t) <= last {
			ticks = append(ticks, t)
		}
	}
	return ticks
}

// scanLines is the scan's line, longest first, each form dropping one more
// field; every form keeps the site and the scan time (furniture.py:273-290).
func scanLines(d *scan.DecodedScan, serviceVersion string) []string {
	site := d.Site.Code
	when := d.ScanTime.UTC().Format("2006-01-02 15:04 UTC")
	elevation := fmt.Sprintf("%.1f°", d.ElevationDeg)
	// The served tilt beside its angle (issue #47); a scan that does not
	// know its tilt (0) claims none.
	if d.Tilt > 0 {
		elevation += fmt.Sprintf(" (tilt %d)", d.Tilt)
	}
	title := "base reflectivity"
	if spec, ok := catalog.Lookup(d.RequestedProduct); ok {
		title = spec.Title
	}
	// "v" belongs before a version number only: not before "development", and
	// not before a git tag that already carries its own.
	version := serviceVersion
	if serviceVersion != "" && serviceVersion[0] >= '0' && serviceVersion[0] <= '9' {
		version = "v" + serviceVersion
	}
	return []string{
		fmt.Sprintf("%s  •  %s %s  •  %s  •  radar %s", site, elevation, title, when, version),
		fmt.Sprintf("%s  •  %s %s  •  %s", site, elevation, title, when),
		fmt.Sprintf("%s  •  %s  •  %s", site, elevation, when),
		fmt.Sprintf("%s  •  %s", site, when),
		fmt.Sprintf("%s  %s", site, d.ScanTime.UTC().Format("15:04 UTC")),
	}
}

// fitLine returns the first of lines no wider than room pixels, or the last
// when none fits (furniture.py:263-266).
func fitLine(face font.Face, lines []string, room float64) string {
	for _, s := range lines {
		if measure(face, s) <= room {
			return s
		}
	}
	return lines[len(lines)-1]
}

// drawFurniture draws the map frame, the colour bar and the scan's line.
func (r *Renderer) drawFurniture(dc *gg.Context, img *image.RGBA, l layout, d *scan.DecodedScan) {
	dpi := float64(r.style.DPI)
	px := func(pt float64) float64 { return pt * dpi / pointsPerInch }
	lineW := px(outlinePt)

	// The frame: matplotlib snaps a spine to pixel centres, so its stroke sits
	// on the pixel the axes edge falls in.
	strokeRect(dc, float64(l.ax.Min.X), float64(l.ax.Min.Y), float64(l.ax.Max.X), float64(l.ax.Max.Y), lineW)

	if r.style.ShowColorbar {
		if spec, ok := catalog.Lookup(d.RequestedProduct); ok {
			r.drawProductBar(dc, img, l, px, lineW, spec)
		} else {
			r.drawColorbar(dc, img, l, px, lineW)
		}
	}

	face := newFace(r.fonts.regular, footerPt, dpi)
	room := float64(l.width) - 2*lineMarginIn*dpi
	line := fitLine(face, scanLines(d, r.version), room)
	// Strip centre: the footer's, or the title's above the map (png.py:118-124).
	centre := float64(l.title) / 2
	if r.style.ShowFooter {
		centre = float64(l.height) - float64(l.footer)/2
	}
	size := px(footerPt)
	baseline := math.Ceil(centre + (lineAscent-lineDescent)*size/2)
	dc.SetFontFace(face)
	dc.SetColor(color.RGBA{R: 0x33, G: 0x33, B: 0x33, A: 255}) // "#333", furniture.py:258
	dc.DrawString(line, float64(l.width)/2-measure(face, line)/2, baseline)
}

// Scale bar and north arrow (furniture.py:99-231), positions as fractions of
// the map, sizes in points.
const (
	scaleBarKM     = 20.0 // furniture.py:99
	scaleBarPt     = 2.0  // furniture.py:123 linewidth
	scaleBarInset  = 0.05 // furniture.py:115, 117: from the right and bottom edges
	scaleLabelRise = 0.01 // furniture.py:129: the label's bottom above the bar, of the map's height

	arrowX        = 0.95 // furniture.py:208-209, 222
	arrowTail     = 0.91 // furniture.py:209, from the map's bottom
	arrowHead     = 0.96 // furniture.py:208
	arrowLetterY  = 0.97 // furniture.py:223
	arrowShaftPt  = 2.0  // furniture.py:215 width
	arrowHeadWPt  = 8.0  // furniture.py:216
	arrowHeadLPt  = 8.0  // furniture.py:217
	arrowLetterPt = 12.0 // furniture.py:228, bold
)

// scaleBarEnds returns the bar's ends in map pixels, x0 < x1 at row y, with
// the right end 5% in from the map's right edge and the bar 5% up from its
// bottom. The bar is km of true ground distance (a geodesic between its ends),
// not Python's 111 km per degree: the pixel length is corrected for the
// projection's scale at the bar, which is not 1 away from the standard
// parallels.
func scaleBarEnds(v view, km float64) (x0, x1, y float64) {
	x1 = (1 - scaleBarInset) * float64(v.w)
	y = (1 - scaleBarInset) * float64(v.h)
	metresPerPx := 2 * v.rx / float64(v.w)
	length := km * 1000 // projected metres; corrected below
	at := func(px float64) (lon, lat float64, ok bool) {
		return v.lcc.Inverse(px*metresPerPx-v.rx, v.ry-y*2*v.ry/float64(v.h))
	}
	lon1, lat1, ok1 := at(x1)
	for range 3 {
		lon0, lat0, ok0 := at(x1 - length/metresPerPx)
		if !ok0 || !ok1 {
			break
		}
		_, s := geo.Inverse(lat1, lon1, lat0, lon0)
		if s <= 0 {
			break
		}
		length *= km * 1000 / s
	}
	return x1 - length/metresPerPx, x1, y
}

// drawNorthArrow draws the arrow and its "N" and returns the box both occupy
// and the letter as a label (no halo). The arrow is a Matplotlib "simple"
// annotate arrow: a shaft arrowShaftPt wide ending in a head, tip up.
func drawNorthArrow(dc *gg.Context, v view, faces *faceCache, ppt float64) (rect, placedLabel) {
	w, h := float64(v.w), float64(v.h)
	cx := arrowX * w
	tail, tip := (1-arrowTail)*h, (1-arrowHead)*h
	hw, hl, sw := arrowHeadWPt/2*ppt, arrowHeadLPt*ppt, arrowShaftPt/2*ppt
	base := min(tip+hl, tail)
	dc.NewSubPath()
	dc.MoveTo(cx-sw, tail)
	dc.LineTo(cx-sw, base)
	dc.LineTo(cx-hw, base)
	dc.LineTo(cx, tip)
	dc.LineTo(cx+hw, base)
	dc.LineTo(cx+sw, base)
	dc.LineTo(cx+sw, tail)
	dc.ClosePath()
	dc.SetColor(blackColor())
	dc.FillPreserve()
	dc.SetLineWidth(ppt) // the patch's default 1 pt outline
	dc.SetLineJoinRound()
	dc.Stroke()

	spec := faces.newSpec(kindNorth, "N", true, arrowLetterPt, 0)
	bottom := (1 - arrowLetterY) * h
	at := [2]float64{cx - spec.w/2, bottom - spec.h}
	letter := placedLabel{spec: spec, kind: kindNorth, text: "N", at: at,
		box: rect{at[0], at[1], at[0] + spec.w, at[1] + spec.h}, atDefault: true}
	return rect{min(cx-hw, letter.box.x0), min(tip, letter.box.y0), max(cx+hw, letter.box.x1), max(tail, letter.box.y1)}, letter
}

// strokeRect strokes the rectangle whose edges are the pixels x0..x1, y0..y1,
// each line centred in its pixel.
func strokeRect(dc *gg.Context, x0, y0, x1, y1, width float64) {
	dc.SetColor(color.Black)
	dc.SetLineWidth(width)
	dc.DrawRectangle(x0+0.5, y0+0.5, x1-x0, y1-y0)
	dc.Stroke()
}

// drawColorbar draws the reflectivity scale in its strip: the bar hangs from
// the strip's top (furniture.py:60-96), exactly as wide as the map frame.
func (r *Renderer) drawColorbar(dc *gg.Context, img *image.RGBA, l layout, px func(float64) float64, lineW float64) {
	dpi := float64(r.style.DPI)
	top := float64(l.barTop) + colorbarGapIn*dpi
	y0 := int(math.RoundToEven(top))
	y1 := int(math.RoundToEven(top + colorbarBarIn*dpi))
	x0, x1 := l.ax.Min.X, l.ax.Max.X

	// Each column carries the colour of the value under its centre.
	span := r.style.VMax - r.style.VMin
	for y := y0; y < y1; y++ {
		off := img.PixOffset(x0, y)
		for x := x0; x < x1; x++ {
			c := render.ColorFor(r.style.VMin+(float64(x-x0)+0.5)/float64(x1-x0)*span, r.style.VMin, r.style.VMax)
			img.Pix[off], img.Pix[off+1], img.Pix[off+2], img.Pix[off+3] = c.R, c.G, c.B, 255
			off += 4
		}
	}
	strokeRect(dc, float64(x0), float64(y0), float64(x1), float64(y1), lineW)

	// Ticks and their labels hang below the bar; the labels' tops sit a tick
	// length and a pad under it.
	small := newFace(r.fonts.regular, tickLabelPt, dpi)
	bold := newFace(r.fonts.bold, unitPt, dpi)
	labelTop := float64(y1) + px(tickLenPt+tickPadPt)
	baseline := math.Ceil(labelTop + lineAscent*px(tickLabelPt))
	barIn := float64(x1-x0) / dpi
	dc.SetFontFace(small)
	for _, t := range colorbarTicks(r.style.VMin, r.style.VMax, barIn) {
		x := float64(x0) + (float64(t)-r.style.VMin)/span*float64(x1-x0)
		w := px(outlinePt)
		dc.SetColor(color.Black)
		dc.DrawRectangle(math.Floor(x)+0.5-w/2, float64(y1)+0.5, w, px(tickLenPt))
		dc.Fill()
		label := strings.Replace(strconv.Itoa(t), "-", "−", 1) // matplotlib's minus sign
		dc.DrawString(label, x-measure(small, label)/2, baseline)
	}
	// The unit, flush with the bar's right end on the tick-label row.
	dc.SetFontFace(bold)
	dc.DrawString("dBZ", float64(x1)-measure(bold, "dBZ"), math.Ceil(float64(y1)+px(unitDropPt)+lineAscent*px(unitPt)))
}
