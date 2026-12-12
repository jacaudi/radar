package archive2

import (
	"errors"
	"math"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

// momentStats are the count, extremes and float64 sum of a moment's valid
// gates over one sweep.
type momentStats struct {
	valid           int
	vmin, vmax, sum float64
}

func statsOf(radials []Radial, f Field) momentStats {
	s := momentStats{vmin: math.Inf(1), vmax: math.Inf(-1)}
	for _, r := range radials {
		m := f.Of(r)
		if m == nil {
			continue
		}
		for _, v := range m.Values {
			if math.IsNaN(float64(v)) {
				continue
			}
			s.valid++
			s.vmin, s.vmax = min(s.vmin, float64(v)), max(s.vmax, float64(v))
			s.sum += float64(v)
		}
	}
	return s
}

// TestDecodeTiltFieldMatchesPyART reads the KIND storm volume (VCP 212: a
// surveillance cut, then a Doppler cut, at 0.48 deg) for each field #48 adds.
// Velocity is in the Doppler cut, sweep 1; the dual-pol moments are in the
// surveillance cut, sweep 0. The figures are Py-ART's read_nexrad_archive of
// the same file (testdata/fixtures/PROVENANCE.md, l2_storm.bin).
func TestDecodeTiltFieldMatchesPyART(t *testing.T) {
	raw := readFixture(t, "l2_storm.bin")
	for _, tc := range []struct {
		name  string
		field Field
		sweep int
		want  momentStats
	}{
		{"velocity", FieldVEL, 1, momentStats{425700, -24, 24, -431258.5}},
		{"differential reflectivity", FieldZDR, 0, momentStats{508059, -13, 20, 386305.59375}},
		{"correlation coefficient", FieldRHO, 0, momentStats{508059, 0.2083333283662796, 1.0516666173934937, 491585.96128214896}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeTiltField(t.Context(), raw, 1, tc.field)
			if err != nil {
				t.Fatal(err)
			}
			if got.SweepIndex != tc.sweep || math.Abs(got.FixedAngle-0.4833984375) > 1e-9 {
				t.Errorf("sweep %d at %v deg, want sweep %d at 0.4834", got.SweepIndex, got.FixedAngle, tc.sweep)
			}
			s := statsOf(got.Radials, tc.field)
			if math.Abs(s.sum-tc.want.sum) <= 1e-6*math.Abs(tc.want.sum) {
				s.sum = tc.want.sum
			}
			if s != tc.want {
				t.Errorf("stats %+v, want %+v", s, tc.want)
			}
		})
	}
}

// With SAILS the lowest tilt repeats; velocity comes from the last Doppler
// cut, as reflectivity comes from the last surveillance cut (KATX: sweeps 0
// and 6 surveillance, 1 and 7 Doppler).
func TestDecodeTiltFieldTakesTheLastCutCarryingIt(t *testing.T) {
	raw := readFixture(t, "KATX_test.ar2v.gz")
	for _, tc := range []struct {
		field Field
		want  int
	}{{FieldVEL, 7}, {FieldZDR, 6}, {FieldRHO, 6}} {
		got, err := DecodeTiltField(t.Context(), raw, 1, tc.field)
		if err != nil {
			t.Fatal(err)
		}
		if got.SweepIndex != tc.want {
			t.Errorf("field %v: sweep %d, want %d", tc.field, got.SweepIndex, tc.want)
		}
	}
}

// A volume whose lowest cuts so far carry no velocity (the Doppler cut has not
// started) has no velocity scan yet: no_recent_scan, not a decode failure.
func TestDecodeTiltFieldWithoutTheFieldIsNoRecentScan(t *testing.T) {
	_, err := DecodeTiltField(t.Context(), readFixture(t, "smoke_l2.bin"), 1, FieldVEL)
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.NoRecentScan || !errors.Is(err, scan.ErrTiltNotScanned) {
		t.Fatalf("err = %v, want no_recent_scan wrapping ErrTiltNotScanned", err)
	}
}

func TestSelectFieldSweepRules(t *testing.T) {
	v := &Volume{
		FixedAngles: []float64{0.5, 0.5, 0.9},
		Sweeps: []Sweep{
			synth(1, []float32{10}, nil),
			synth(2, []float32{10}, []float32{nan}), // velocity present but all NaN
			synth(3, []float32{10}, []float32{5}),   // above the lowest tilt
		},
	}
	if _, err := selectFieldSweep(v, 1, FieldVEL); err == nil {
		t.Error("an all-NaN cut and a higher tilt were taken as the lowest velocity cut")
	}
	v.Sweeps[1] = synth(2, []float32{10}, []float32{3})
	if i, err := selectFieldSweep(v, 1, FieldVEL); err != nil || i != 1 {
		t.Errorf("selected %d, %v; want 1", i, err)
	}
}

// The dual-pol fields come from the surveillance cut even when a later
// Doppler cut at the same tilt carries them too: the surveillance cut has the
// long unambiguous range. Only with no surveillance cut carrying the field is
// a Doppler cut taken.
func TestSelectFieldSweepPrefersTheSurveillanceCutForDualPol(t *testing.T) {
	withZDR := func(s Sweep, zdr float32) Sweep {
		s.Radials[0].ZDR = &Moment{Gates: 1, Values: []float32{zdr}}
		return s
	}
	v := &Volume{
		FixedAngles: []float64{0.5, 0.5},
		Sweeps: []Sweep{
			withZDR(synth(1, []float32{10}, nil), 1),          // surveillance
			withZDR(synth(2, []float32{10}, []float32{3}), 2), // Doppler, also with ZDR
		},
	}
	if i, err := selectFieldSweep(v, 1, FieldZDR); err != nil || i != 0 {
		t.Errorf("ZDR from sweep %d, %v; want the surveillance cut 0", i, err)
	}
	if i, err := selectFieldSweep(v, 1, FieldVEL); err != nil || i != 1 {
		t.Errorf("VEL from sweep %d, %v; want the Doppler cut 1", i, err)
	}
	v.Sweeps[0].Radials[0].ZDR = nil
	if i, err := selectFieldSweep(v, 1, FieldZDR); err != nil || i != 1 {
		t.Errorf("ZDR with no surveillance cut carrying it: sweep %d, %v; want 1", i, err)
	}
}

// Above the lowest tilt the field chooser works per tilt: KIND's VCP 212 has
// a surveillance and a Doppler cut at 0.88° too (sweeps 2 and 3), so tilt 2
// velocity is sweep 3 and tilt 2 differential reflectivity sweep 2.
func TestDecodeTiltFieldAtTiltTwo(t *testing.T) {
	raw := readFixture(t, "l2_storm.bin")
	for _, tc := range []struct {
		field Field
		sweep int
	}{{FieldVEL, 3}, {FieldZDR, 2}, {FieldRHO, 2}} {
		got, err := DecodeTiltField(t.Context(), raw, 2, tc.field)
		if err != nil {
			t.Fatal(err)
		}
		if got.SweepIndex != tc.sweep || got.Tilt != 2 || math.Abs(got.FixedAngle-0.87890625) > 1e-6 {
			t.Errorf("%v: sweep %d tilt %d at %v°, want sweep %d tilt 2 at 0.879°", tc.field, got.SweepIndex, got.Tilt, got.FixedAngle, tc.sweep)
		}
		if statsOf(got.Radials, tc.field).valid == 0 {
			t.Errorf("%v: no valid gates", tc.field)
		}
	}
}
