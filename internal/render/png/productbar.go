package png

import (
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"

	"github.com/fogleman/gg"
	"golang.org/x/image/font"

	"github.com/jacaudi/radar/internal/catalog"
)

// tickGapPt is the least space between two tick labels of a product's bar.
const tickGapPt = 4.0

// drawProductBar draws a catalogue product's scale where drawColorbar draws
// reflectivity's, in the same geometry: every interval between two of the
// scale's stops takes the same width, so a scale stretched near a value (the
// correlation coefficient near 1) is stretched on the bar too. The ticks are
// the product's, and a tick is left out when its label would run into the
// previous one, past the bar's left end, or into the unit at the right end.
func (r *Renderer) drawProductBar(dc *gg.Context, img *image.RGBA, l layout, px func(float64) float64, lineW float64, spec catalog.Spec) {
	dpi := float64(r.style.DPI)
	top := float64(l.barTop) + colorbarGapIn*dpi
	y0 := int(math.RoundToEven(top))
	y1 := int(math.RoundToEven(top + colorbarBarIn*dpi))
	x0, x1 := l.ax.Min.X, l.ax.Max.X
	width := float64(x1 - x0)

	for y := y0; y < y1; y++ {
		off := img.PixOffset(x0, y)
		for x := x0; x < x1; x++ {
			c := spec.Color(spec.ValueAt((float64(x-x0) + 0.5) / width))
			img.Pix[off], img.Pix[off+1], img.Pix[off+2], img.Pix[off+3] = c.R, c.G, c.B, 255
			off += 4
		}
	}
	strokeRect(dc, float64(x0), float64(y0), float64(x1), float64(y1), lineW)

	small := newFace(r.fonts.regular, tickLabelPt, dpi)
	bold := newFace(r.fonts.bold, unitPt, dpi)
	baseline := math.Ceil(float64(y1) + px(tickLenPt+tickPadPt) + lineAscent*px(tickLabelPt))
	unitLeft := float64(x1) - measure(bold, spec.BarLabel)
	dc.SetFontFace(small)
	for _, t := range productTicks(spec, small, float64(x0), width, unitLeft, px(tickGapPt)) {
		w := px(outlinePt)
		dc.SetColor(color.Black)
		dc.DrawRectangle(math.Floor(t.x)+0.5-w/2, float64(y1)+0.5, w, px(tickLenPt))
		dc.Fill()
		dc.DrawString(t.label, t.x-measure(small, t.label)/2, baseline)
	}
	dc.SetFontFace(bold)
	dc.DrawString(spec.BarLabel, unitLeft, math.Ceil(float64(y1)+px(unitDropPt)+lineAscent*px(unitPt)))
}

// placedTick is a tick at x with its label.
type placedTick struct {
	x     float64
	label string
}

// productTicks places spec's ticks on a bar starting at x0, width pixels wide,
// whose unit starts at unitLeft, keeping only ticks whose label clears the
// bar's left end, the previous kept label and the unit by gap.
func productTicks(spec catalog.Spec, face font.Face, x0, width, unitLeft, gap float64) []placedTick {
	var out []placedTick
	right := x0 - gap // the right end of the last kept label
	for _, v := range spec.Ticks {
		x := x0 + spec.Position(v)*width
		label := tickLabel(v)
		half := measure(face, label) / 2
		if x-half < right+gap || x+half > unitLeft-gap {
			continue
		}
		out = append(out, placedTick{x, label})
		right = x + half
	}
	return out
}

// tickLabel writes v with the fewest digits that read back as v, and
// matplotlib's minus sign, as the reflectivity bar does.
func tickLabel(v float64) string {
	return strings.Replace(strconv.FormatFloat(v, 'f', -1, 64), "-", "−", 1)
}
