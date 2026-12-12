// Package catalog is the catalogue of the products served beyond base
// reflectivity (issue #48): their wire names, units, colour scales, colour-bar
// ticks and GeoJSON band levels. Reflectivity is not in it: it keeps the
// NWSRef table and the deployment's configured dBZ scale, so its output does
// not change.
//
// The colour scales are this project's own. Their scale points follow
// published NWS and ROC values, cited per product below; no colour table is
// copied from another source.
package catalog

import (
	"image/color"
	"math"
	"slices"
)

// The wire names of the catalogue's products: values of the product query
// parameter, the same on both sources.
const (
	Velocity                 = "velocity"
	CorrelationCoefficient   = "correlation_coefficient"
	DifferentialReflectivity = "differential_reflectivity"
)

// knotsPerMetrePerSecond converts m/s to knots: 1 kt is 1852 m per hour.
const knotsPerMetrePerSecond = 3600.0 / 1852.0

// Stop is one point of a colour scale: the colour drawn at Value.
type Stop struct {
	Value float64
	Color color.RGBA
}

// Spec describes one product.
type Spec struct {
	// Name is the wire name.
	Name string
	// Title names the product in the PNG footer, after the elevation.
	Title string
	// Unit is the unit of the served values, in GeoJSON band properties.
	Unit string
	// BarLabel is printed at the colour bar's right end.
	BarLabel string
	// Ticks are the labelled values on the colour bar, inside the scale.
	Ticks []float64
	// Levels are the GeoJSON isoband boundaries, ascending; the outer two
	// reach past the scale to the product's extremes, so every value falls in
	// a band.
	Levels []float64

	// stops are the colour scale, ascending by value. The colour bar gives
	// every interval between two stops the same width.
	stops []Stop
	// factor converts a source value to Unit; 1 when they agree.
	factor float32
}

func rgb(r, g, b uint8) color.RGBA { return color.RGBA{R: r, G: g, B: b, A: 255} }

// catalogue lists the products.
//
// Sources for the scale points:
//
//   - Velocity: ROC, ICD 2620003 (Product Specification) section 2 annotates
//     mean radial velocity in knots; ICD 2620001 section 3 gives code 154's
//     extremes as -247 to +245 kt. The scale spans -100 to +100 kt, linear,
//     with negative (towards the radar) in greens and positive (away) in
//     reds, the NWS convention (NOAA JetStream, "Radar Images: Velocity").
//   - Correlation coefficient: ICD 2620003 section 49 gives the range 0.2 to
//     1.05. The intervals end at the NWS interpretation thresholds: below 0.80
//     non-meteorological, 0.80 to 0.97 mixed or non-uniform precipitation,
//     above 0.97 uniform precipitation (NOAA JetStream, "Dual Polarization");
//     0.85 for a tornado debris signature and 0.90 to 0.95 for hail (NWS
//     Corpus Christi, "Dual-Pol Reference Guide").
//   - Differential reflectivity: ICD 2620003 section 48 gives the range -7.9
//     to +7.9 dB; the scale spans -4 to +8 dB. Its points are where the NWS
//     guidance separates targets: below 0 for a three-body scatter spike, about
//     0 for hail and tornado debris, 4 to 6 for pure heavy rain (NWS Corpus
//     Christi, "Dual-Pol Reference Guide"); 0.2 to 0.5 for snow and above 1
//     for rain (NWS Louisville, "What is Dual-Polarization Radar").
//
// The display ranges (velocity -100 to +100 kt, correlation coefficient 0.2
// to 1.05, differential reflectivity -4 to +8 dB) were set by the owner on
// 2026-12-12 (issue #48).
//
//nolint:gochecknoglobals // an immutable product table; a pure var expression (go-standards §5.4)
var catalogue = []Spec{
	{
		Name: Velocity, Title: "base velocity", Unit: "kt", BarLabel: "kt",
		stops: []Stop{
			{-100, rgb(0xb4, 0xff, 0xf0)}, {-80, rgb(0x00, 0xf0, 0xf0)}, {-60, rgb(0x00, 0xd2, 0x4b)}, {-40, rgb(0x00, 0xa0, 0x00)},
			{-20, rgb(0x00, 0x64, 0x00)}, {0, rgb(0x80, 0x80, 0x80)}, {20, rgb(0x78, 0x00, 0x00)}, {40, rgb(0xb4, 0x00, 0x00)},
			{60, rgb(0xf0, 0x3c, 0x3c)}, {80, rgb(0xff, 0x96, 0x32)}, {100, rgb(0xff, 0xe6, 0x78)},
		},
		Ticks:  []float64{-80, -60, -40, -20, 0, 20, 40, 60, 80},
		Levels: []float64{-250, -100, -90, -80, -70, -60, -50, -40, -30, -20, -10, 0, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 250},
		factor: knotsPerMetrePerSecond,
	},
	{
		Name: CorrelationCoefficient, Title: "correlation coefficient", Unit: "unitless", BarLabel: "CC",
		stops: []Stop{
			{0.20, rgb(0x14, 0x14, 0x64)}, {0.45, rgb(0x3c, 0x3c, 0xb4)}, {0.60, rgb(0x5a, 0x8c, 0xdc)}, {0.70, rgb(0x50, 0xc8, 0xc8)},
			{0.80, rgb(0x3c, 0xb4, 0x3c)}, {0.85, rgb(0xa0, 0xd2, 0x28)}, {0.90, rgb(0xf0, 0xdc, 0x28)}, {0.93, rgb(0xf0, 0xa0, 0x1e)},
			{0.95, rgb(0xe6, 0x64, 0x14)}, {0.97, rgb(0xd2, 0x28, 0x28)}, {0.98, rgb(0xb4, 0x14, 0x4b)}, {0.99, rgb(0x8c, 0x1e, 0x78)},
			{1.00, rgb(0xdc, 0xb4, 0xdc)}, {1.05, rgb(0xf5, 0xf0, 0xf5)},
		},
		Ticks:  []float64{0.45, 0.6, 0.7, 0.8, 0.85, 0.9, 0.93, 0.95, 0.97, 0.98, 0.99, 1},
		Levels: []float64{0, 0.45, 0.60, 0.70, 0.80, 0.85, 0.90, 0.93, 0.95, 0.97, 0.98, 0.99, 1.00, 1.1},
		factor: 1,
	},
	{
		Name: DifferentialReflectivity, Title: "differential reflectivity", Unit: "dB", BarLabel: "dB",
		stops: []Stop{
			{-4, rgb(0x28, 0x28, 0x28)}, {-2, rgb(0x6e, 0x6e, 0x6e)}, {-0.5, rgb(0xb4, 0xb4, 0xb4)}, {0, rgb(0x1e, 0x1e, 0x96)},
			{0.5, rgb(0x28, 0x64, 0xdc)}, {1, rgb(0x28, 0xb4, 0xdc)}, {1.5, rgb(0x32, 0xc8, 0x5a)}, {2, rgb(0xb4, 0xdc, 0x32)},
			{2.5, rgb(0xf0, 0xdc, 0x28)}, {3, rgb(0xf0, 0xa0, 0x1e)}, {4, rgb(0xdc, 0x3c, 0x14)}, {5, rgb(0xb4, 0x1e, 0x50)},
			{6, rgb(0xdc, 0x78, 0xc8)}, {8, rgb(0xfa, 0xfa, 0xfa)},
		},
		Ticks:  []float64{-2, -0.5, 0, 0.5, 1, 1.5, 2, 2.5, 3, 4, 5, 6},
		Levels: []float64{-64, -4, -2, -0.5, 0, 0.5, 1, 1.5, 2, 2.5, 3, 4, 5, 6, 64},
		factor: 1,
	},
}

// Lookup returns the product named name, case-sensitively; ok is false for a
// reflectivity product and for any name not in the catalogue.
func Lookup(name string) (Spec, bool) {
	i := slices.IndexFunc(catalogue, func(s Spec) bool { return s.Name == name })
	if i < 0 {
		return Spec{}, false
	}
	return catalogue[i], true
}

// FromSource converts a decoded value (m/s for velocity) to Unit. NaN stays
// NaN.
func (s Spec) FromSource(v float32) float32 { return v * s.factor }

// Position is where v sits along the colour bar, 0 at the first stop and 1 at
// the last, each interval between stops taking the same width; values outside
// the scale clamp to its ends.
func (s Spec) Position(v float64) float64 {
	i, f := s.interval(v)
	return (float64(i) + f) / float64(len(s.stops)-1)
}

// ValueAt is the inverse of Position on [0, 1].
func (s Spec) ValueAt(pos float64) float64 {
	x := min(max(pos, 0), 1) * float64(len(s.stops)-1)
	i := min(int(x), len(s.stops)-2)
	a, b := s.stops[i].Value, s.stops[i+1].Value
	return a + (b-a)*(x-float64(i))
}

// Color is the colour of v: linear in RGB between the two stops around it,
// the end colours beyond the scale, and transparent for NaN.
func (s Spec) Color(v float64) color.RGBA {
	if math.IsNaN(v) {
		return color.RGBA{}
	}
	i, f := s.interval(v)
	a, b := s.stops[i].Color, s.stops[i+1].Color
	lerp := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*f)) }
	return color.RGBA{R: lerp(a.R, b.R), G: lerp(a.G, b.G), B: lerp(a.B, b.B), A: 255}
}

// interval returns the index i of the interval [stops[i], stops[i+1]] holding
// v and v's fraction f across it, clamped to the scale.
func (s Spec) interval(v float64) (int, float64) {
	last := len(s.stops) - 1
	switch {
	case v <= s.stops[0].Value:
		return 0, 0
	case v >= s.stops[last].Value:
		return last - 1, 1
	}
	i, _ := slices.BinarySearchFunc(s.stops, v, func(st Stop, v float64) int {
		switch {
		case st.Value < v:
			return -1
		case st.Value > v:
			return 1
		}
		return 0
	})
	// stops[i] is the first stop >= v, and i >= 1 because v > stops[0].
	if s.stops[i].Value == v {
		if i == last {
			return last - 1, 1
		}
		return i, 0
	}
	a, b := s.stops[i-1].Value, s.stops[i].Value
	return i - 1, (v - a) / (b - a)
}
