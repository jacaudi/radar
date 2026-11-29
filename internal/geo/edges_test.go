package geo

import "testing"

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
		{"narrow_sector_across_north", append(steps(10, 358, 0.5), steps(10, 0, 0.5)...), false},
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
