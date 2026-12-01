package render

import (
	"fmt"
	"image/color"
	"math"
)

// ColorFor returns the NWSRef colour of v on the scale [vmin, vmax], the way
// matplotlib's Normalize followed by the 256-entry colormap does: the
// normalised value x maps to entry int(x*256), x below 0 to entry 0 and x of 1
// or more to entry 255. NaN is matplotlib's "bad" value, which NWSRef maps to
// transparent black; the Python service never colours NaN (it masks it before
// drawing), so this only keeps the function total.
func ColorFor(v, vmin, vmax float64) color.RGBA {
	i, ok := entryFor(v, vmin, vmax)
	if !ok {
		return color.RGBA{}
	}
	return nwsrefRGBA[i]
}

// BandFill is the "#rrggbb" fill of a contour band: the colour of its midpoint
// on the scale [vmin, vmax]. The table's channels are rounded, which is what
// both consumers do: to_hex for the GeoJSON fill, and Agg's uround(c*255) when
// pcolormesh draws float facecolors for the PNG.
func BandFill(lower, upper, vmin, vmax float64) string {
	c := ColorFor((lower+upper)/2, vmin, vmax)
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

// entryFor is Normalize.__call__ then Colormap.__call__: ok is false for NaN.
func entryFor(v, vmin, vmax float64) (int, bool) {
	x := (v - vmin) / (vmax - vmin) * float64(len(nwsrefRGBA))
	switch {
	case math.IsNaN(x):
		return 0, false
	case x < 0:
		return 0, true
	case x >= float64(len(nwsrefRGBA)):
		return len(nwsrefRGBA) - 1, true
	}
	return int(x), true
}
