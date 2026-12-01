package geo

import (
	"math"
	"testing"
)

func steps(n int, start, step float64) []float64 {
	az := make([]float64, n)
	for i := range az {
		az[i] = start + float64(i)*step
	}
	return az
}

func TestSpans360(t *testing.T) {
	cases := []struct {
		name string
		az   []float64
		want bool
	}{
		{"720_rays_at_half_degree", steps(720, 0, 0.5), true},
		{"partial_sector_120_rays", steps(120, 153.2, 0.5), false},
		{"half_degree_to_355_5", steps(712, 0, 0.5), true},
		{"one_degree_to_355_is_not_full", steps(356, 0, 1), false},
		{"narrow_sector_near_north_passes_gap_and_span_checks_fails_sine", []float64{0, 1, 2, 358, 359, 360}, false},
		{"lower_half_only_passes_gap_and_span_checks_fails_other_sine", []float64{0, 200, 250, 300, 360}, false},
		{"sector_across_north_fails_gap_check", append(steps(10, 358, 0.5), steps(10, 0, 0.5)...), false},
		{"empty", nil, false},
		{"single_ray", []float64{10}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Spans360(tc.az); got != tc.want {
				t.Errorf("Spans360 = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAzimuthEdgesWrap(t *testing.T) {
	got := AzimuthEdges([]float64{359.5, 0.5})
	want := []float64{359, 0, 1}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		d := math.Mod(math.Abs(got[i]-want[i]), 360)
		if d > 180 {
			d = 360 - d
		}
		if d > 1e-9 {
			t.Errorf("edge %d = %v, want %v (mod 360)", i, got[i], want[i])
		}
	}
}

func TestRangeEdgesClampsAtZero(t *testing.T) {
	got := RangeEdges([]float64{1, 3, 5})
	want := []float64{0, 2, 4, 6}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("edge %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestElevationEdgesClamp(t *testing.T) {
	got := ElevationEdges([]float64{0.1, 0.5, 179.9, 180})
	for i, e := range got {
		if e < 0 || e > 180 {
			t.Errorf("edge %d = %v outside [0, 180]", i, e)
		}
	}
	if got[0] != 0 {
		t.Errorf("edge 0 = %v, want 0 (0.1 - 0.2 clamps)", got[0])
	}
}
