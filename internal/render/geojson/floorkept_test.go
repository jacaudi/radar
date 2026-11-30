package geojson

import (
	"math"
	"slices"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

func TestFloorKeptRule(t *testing.T) {
	nan := float32(math.NaN())
	floors := &scan.MaskFloors{MinDBZ: 20, MinRHO: 0.85}
	for _, tc := range []struct {
		name   string
		floors *scan.MaskFloors
		first  float64
		ref    float32
		rho    float32 // ignored when noRHO
		noRHO  bool
		excl   bool
		want   bool // excluded in the result
	}{
		{name: "below_floor_good_rho_is_data", floors: floors, first: 20, ref: 12, rho: 0.95, excl: true, want: false},
		{name: "below_floor_without_rho_is_data", floors: floors, first: 20, ref: 12, noRHO: true, excl: true, want: false},
		{name: "invalid_stays_excluded", floors: floors, first: 20, ref: nan, rho: 0.95, excl: true, want: true},
		{name: "below_floor_low_rho_stays_excluded", floors: floors, first: 20, ref: 12, rho: 0.5, excl: true, want: true},
		{name: "below_floor_rho_at_floor_is_data", floors: floors, first: 20, ref: 12, rho: 0.85, excl: true, want: false},
		{name: "below_floor_nan_rho_stays_excluded", floors: floors, first: 20, ref: 12, rho: nan, excl: true, want: true},
		{name: "speckle_at_or_above_floor_stays_excluded", floors: floors, first: 20, ref: 20, rho: 0.95, excl: true, want: true},
		{name: "speckle_well_above_floor_stays_excluded", floors: floors, first: 20, ref: 40, rho: 0.95, excl: true, want: true},
		{name: "infinite_stays_excluded", floors: floors, first: 20, ref: float32(math.Inf(-1)), rho: 0.95, excl: true, want: true},
		{name: "kept_gate_untouched", floors: floors, first: 20, ref: 30, rho: 0.95, excl: false, want: false},
		{name: "nil_floors_is_off", floors: nil, first: 20, ref: 12, rho: 0.95, excl: true, want: true},
		{name: "floor_below_first_level_is_data", floors: &scan.MaskFloors{MinDBZ: 10, MinRHO: 0.85}, first: 20, ref: 5, rho: 0.95, excl: true, want: false},
		{name: "floor_above_first_level_is_off", floors: &scan.MaskFloors{MinDBZ: 25, MinRHO: 0.85}, first: 20, ref: 22, rho: 0.95, excl: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &scan.DecodedScan{Azimuth: []float64{0}, NGates: 1, REF: []float32{tc.ref}}
			if !tc.noRHO {
				d.RHO = []float32{tc.rho}
			}
			in := []bool{tc.excl}
			got := floorKept(d, in, tc.floors, tc.first)
			if got[0] != tc.want {
				t.Errorf("excluded = %v, want %v", got[0], tc.want)
			}
			if in[0] != tc.excl {
				t.Error("the input mask was modified")
			}
		})
	}
}

func TestFloorKeptNilMaskIsNoGatesExcluded(t *testing.T) {
	d := &scan.DecodedScan{Azimuth: []float64{0, 1}, NGates: 2, REF: []float32{1, 2, 3, 4}}
	got := floorKept(d, nil, &scan.MaskFloors{MinDBZ: 20, MinRHO: 0.85}, 20)
	if want := make([]bool, 4); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
