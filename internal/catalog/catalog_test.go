package catalog

import (
	"image/color"
	"math"
	"slices"
	"testing"
)

// names are the catalogue's wire names.
var names = []string{"velocity", "correlation_coefficient", "differential_reflectivity"}

func TestNamesAreTheWireVocabulary(t *testing.T) {
	if len(catalogue) != len(names) {
		t.Fatalf("%d products, want %d", len(catalogue), len(names))
	}
	for _, n := range names {
		s, ok := Lookup(n)
		if !ok || s.Name != n {
			t.Errorf("Lookup(%q) = %+v, %v", n, s, ok)
		}
	}
}

// Reflectivity keeps its own path (NWSRef and the configured dBZ scale), so
// none of today's names resolve to a catalogue entry.
func TestReflectivityIsNotInTheCatalogue(t *testing.T) {
	for _, n := range []string{"", "base_reflectivity", "N0B", "N0Q", "N0G", "Velocity"} {
		if s, ok := Lookup(n); ok {
			t.Errorf("Lookup(%q) = %+v, want no entry", n, s)
		}
	}
}

func TestUnitsAndRanges(t *testing.T) {
	for _, tc := range []struct {
		name, unit string
		lo, hi     float64
	}{
		{Velocity, "kt", -100, 100},
		{CorrelationCoefficient, "unitless", 0.2, 1.05},
		{DifferentialReflectivity, "dB", -4, 8},
	} {
		s, _ := Lookup(tc.name)
		if s.Unit != tc.unit {
			t.Errorf("%s unit %q, want %q", tc.name, s.Unit, tc.unit)
		}
		if lo, hi := s.stops[0].Value, s.stops[len(s.stops)-1].Value; lo != tc.lo || hi != tc.hi {
			t.Errorf("%s scale %v..%v, want %v..%v", tc.name, lo, hi, tc.lo, tc.hi)
		}
	}
}

func TestEveryStopIsHitExactlyAndEndsClamp(t *testing.T) {
	for _, n := range names {
		s, _ := Lookup(n)
		for i, st := range s.stops {
			if got := s.Color(st.Value); got != st.Color {
				t.Errorf("%s: Color(%v) = %v, want stop colour %v", n, st.Value, got, st.Color)
			}
			if got, want := s.Position(st.Value), float64(i)/float64(len(s.stops)-1); math.Abs(got-want) > 1e-12 {
				t.Errorf("%s: Position(%v) = %v, want %v", n, st.Value, got, want)
			}
		}
		first, last := s.stops[0], s.stops[len(s.stops)-1]
		if s.Color(first.Value-1000) != first.Color || s.Color(last.Value+1000) != last.Color {
			t.Errorf("%s: values past the ends do not clamp to the end colours", n)
		}
		if s.Color(math.NaN()) != (color.RGBA{}) {
			t.Errorf("%s: NaN is not transparent", n)
		}
	}
}

func TestColourInterpolatesWithinAnInterval(t *testing.T) {
	s, _ := Lookup(Velocity)
	a, b := s.stops[4], s.stops[5] // -20 kt and 0 kt
	got := s.Color((a.Value + b.Value) / 2)
	mid := func(x, y uint8) uint8 { return uint8((int(x) + int(y) + 1) / 2) }
	if want := (color.RGBA{R: mid(a.Color.R, b.Color.R), G: mid(a.Color.G, b.Color.G), B: mid(a.Color.B, b.Color.B), A: 255}); got != want {
		t.Errorf("midpoint colour %v, want %v", got, want)
	}
}

// The correlation coefficient bar gives each interval the same width, so the
// 0.95-1.00 part, where rain, snow and hail differ, takes a quarter of the bar
// and not 6% of it.
func TestCorrelationCoefficientIsStretchedNearOne(t *testing.T) {
	s, _ := Lookup(CorrelationCoefficient)
	if w := s.Position(1.00) - s.Position(0.95); w < 0.2 {
		t.Errorf("0.95-1.00 spans %.2f of the bar, want at least 0.2", w)
	}
	for _, v := range []float64{0.2, 0.47, 0.8, 0.955, 0.991, 1.05} {
		if got := s.ValueAt(s.Position(v)); math.Abs(got-v) > 1e-9 {
			t.Errorf("ValueAt(Position(%v)) = %v", v, got)
		}
	}
}

func TestVelocityIsLinearAndConvertsMetresPerSecondToKnots(t *testing.T) {
	s, _ := Lookup(Velocity)
	for _, v := range []float64{-100, -37.5, 0, 12, 100} {
		if got, want := s.Position(v), (v+100)/200; math.Abs(got-want) > 1e-12 {
			t.Errorf("Position(%v) = %v, want %v", v, got, want)
		}
	}
	// 1 kt is 1852 m per 3600 s exactly.
	if got := s.FromSource(float32(1852.0 / 3600.0)); math.Abs(float64(got)-1) > 1e-6 {
		t.Errorf("FromSource(1 kt in m/s) = %v kt", got)
	}
	nan := float32(math.NaN())
	if got := s.FromSource(nan); !math.IsNaN(float64(got)) {
		t.Errorf("FromSource(NaN) = %v", got)
	}
	for _, n := range []string{CorrelationCoefficient, DifferentialReflectivity} {
		o, _ := Lookup(n)
		if got := o.FromSource(0.97); got != 0.97 {
			t.Errorf("%s FromSource(0.97) = %v, want unchanged", n, got)
		}
	}
}

func TestTicksAreInsideTheScaleAndLevelsCoverTheData(t *testing.T) {
	// The extremes each product can carry: ICD 2620001 (velocity -247..245 kt,
	// correlation coefficient 0.2083..1.0517) and the Level II ZDR seen in the
	// KIND fixture (-13..20 dB).
	extremes := map[string][2]float64{
		Velocity:                 {-247, 245},
		CorrelationCoefficient:   {0.2083, 1.0517},
		DifferentialReflectivity: {-13, 20},
	}
	for _, n := range names {
		s, _ := Lookup(n)
		lo, hi := s.stops[0].Value, s.stops[len(s.stops)-1].Value
		for _, tk := range s.Ticks {
			if tk <= lo || tk >= hi {
				t.Errorf("%s tick %v not strictly inside %v..%v", n, tk, lo, hi)
			}
		}
		if !slices.IsSorted(s.Levels) || len(slices.Compact(slices.Clone(s.Levels))) != len(s.Levels) {
			t.Errorf("%s levels not strictly ascending: %v", n, s.Levels)
		}
		if e := extremes[n]; s.Levels[0] > e[0] || s.Levels[len(s.Levels)-1] < e[1] {
			t.Errorf("%s levels %v..%v leave out data %v", n, s.Levels[0], s.Levels[len(s.Levels)-1], e)
		}
	}
}
