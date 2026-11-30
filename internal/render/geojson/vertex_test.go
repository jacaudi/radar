package geojson

import (
	"math"
	"testing"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/scan"
)

// place is the position of an antenna-space point by the book: the beam
// model's ground offsets, then the geodesic from the radar.
func place(d *scan.DecodedScan, rangeM, azDeg, elDeg float64) (lon, lat float64) {
	x, y := geo.AntennaToXY(rangeM, azDeg, elDeg)
	lat, lon = geo.Direct(d.RadarLat, d.RadarLon, azDeg*math.Pi/180, math.Hypot(x, y))
	return lon, lat
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestVertexMapping(t *testing.T) {
	d := synth(4, 6, func(r, g int) float32 { return 30 })
	d.Azimuth = []float64{0, 90, 180, 270}
	d.Elevation = []float64{0.5, 1.5, 2.5, 3.5}
	for _, tc := range []struct {
		name     string
		wrap     bool
		x, y     float64
		wantAz   float64
		wantEl   float64
		wantGate float64 // range in gates from the first gate
	}{
		{"gate_centre", false, 2, 1, 90, 1.5, 2},
		{"between_gates_is_linear_in_range", false, 2.5, 1, 90, 1.5, 2.5},
		{"between_rays_is_linear_in_azimuth", false, 1, 0.25, 22.5, 0.5, 1},
		{"nearest_ray_elevation_low", false, 1, 1.4, 90 + 0.4*90, 1.5, 1},
		{"nearest_ray_elevation_high", false, 1, 1.6, 90 + 0.6*90, 2.5, 1},
		{"without_wrap_the_last_ray_is_the_end", false, 1, 3, 270, 3.5, 1},
		{"with_wrap_between_last_and_first_goes_through_north", true, 1, 3.4, 306, 3.5, 1},
		{"with_wrap_unrolled_forward", true, 1, 7.4, 306, 3.5, 1},
		{"with_wrap_unrolled_backward", true, 1, -0.6, 306, 3.5, 1},
		{"with_wrap_two_turns", true, 1, 9, 90, 1.5, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newVertexMapper(d, 1, 4, tc.wrap)
			lon, lat := m.lonLat(tc.x, tc.y)
			wantLon, wantLat := place(d, d.FirstGateM+tc.wantGate*d.GateSpacingM, tc.wantAz, tc.wantEl)
			if !near(lon, wantLon) || !near(lat, wantLat) {
				t.Errorf("got (%.9f, %.9f), want (%.9f, %.9f)", lon, lat, wantLon, wantLat)
			}
		})
	}
}

func TestVertexAzimuthTakesTheShortestArcAcrossNorth(t *testing.T) {
	d := synth(2, 4, func(r, g int) float32 { return 30 })
	d.Azimuth = []float64{358, 2}
	m := newVertexMapper(d, 1, 2, false)
	lon, lat := m.lonLat(1, 0.5)
	wantLon, wantLat := place(d, d.FirstGateM+d.GateSpacingM, 0, 0.5)
	if !near(lon, wantLon) || !near(lat, wantLat) {
		t.Errorf("got (%.9f, %.9f), want due north (%.9f, %.9f)", lon, lat, wantLon, wantLat)
	}
	if lon != d.RadarLon {
		t.Errorf("due north must keep the radar's longitude, got %v want %v", lon, d.RadarLon)
	}
}

func TestVertexMappingWithDecimation(t *testing.T) {
	// 5 rays at 0, 10, 20, 30, 40 degrees, stride 2: decimated rays are
	// 0, 20, 40 (3 of them). Decimated y = 1 is original ray 2; with wrap the
	// last decimated segment [2, 3) runs from original ray 4 to ray 0, one
	// ray, not two.
	d := synth(5, 9, func(r, g int) float32 { return 30 })
	d.Azimuth = []float64{0, 10, 20, 30, 40}
	d.Elevation = []float64{0.5, 0.5, 0.5, 0.5, 0.5}
	for _, tc := range []struct {
		name   string
		wrap   bool
		x, y   float64
		wantAz float64
		gate   float64
	}{
		{"decimated_ray_one_is_ray_two", false, 2, 1, 20, 4},
		{"half_a_decimated_ray_is_one_ray", false, 1, 0.5, 10, 2},
		// The segment from ray 4 (40 deg) to ray 0 is one ray wide: its midpoint,
		// the shortest-arc interpolation of 40 and 0, is 20 degrees.
		{"wrap_last_segment_is_one_ray_wide", true, 1, 2.5, 20, 2},
		{"wrap_next_turn", true, 1, 5.5, 20, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newVertexMapper(d, 2, 3, tc.wrap)
			lon, lat := m.lonLat(tc.x, tc.y)
			wantLon, wantLat := place(d, d.FirstGateM+tc.gate*d.GateSpacingM, tc.wantAz, 0.5)
			if !near(lon, wantLon) || !near(lat, wantLat) {
				t.Errorf("got (%.9f, %.9f), want (%.9f, %.9f)", lon, lat, wantLon, wantLat)
			}
		})
	}
}

func TestRound5(t *testing.T) {
	for in, want := range map[float64]float64{-97.635674: -97.63567, 35.323556: 35.32356, 0.000004: 0, 1.000005: 1.00001} {
		if got := round5(in); got != want {
			t.Errorf("round5(%v) = %v, want %v", in, got, want)
		}
	}
}
