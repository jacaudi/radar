package archive2

import (
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

// The KATX fixture is VCP 35 with a SAILS repeat: fourteen cuts at nine
// distinct angles. The repeat and the split surveillance/Doppler cuts below
// 1.8° do not count as tilts of their own.
func TestTiltAnglesKATX(t *testing.T) {
	got := tiltAngles(katx(t).FixedAngles)
	want := []float64{0.5, 0.9, 1.3, 1.8, 2.4, 3.1, 4.0, 5.1, 6.4}
	if len(got) != len(want) {
		t.Fatalf("tilts %v, want %d of them", got, len(want))
	}
	for i := range want {
		if math.Abs(got[i]-want[i]) > 0.05 {
			t.Errorf("tilt %d = %v, want about %v", i+1, got[i], want[i])
		}
	}
}

func TestTiltAnglesMergesWithinTolerance(t *testing.T) {
	got := tiltAngles([]float64{1.5, 0.5, 0.625, 1.5, 0.5, 360 - 0.2})
	want := []float64{-0.2, 0.5, 1.5}
	if len(got) != len(want) {
		t.Fatalf("tilts %v, want %v", got, want)
	}
	for i := range want {
		if math.Abs(got[i]-want[i]) > 1e-6 {
			t.Errorf("tilt %d = %v, want %v", i+1, got[i], want[i])
		}
	}
}

// Tilt 3 of VCP 35 is 1.3°, cut twice: the surveillance cut (sweep 4) is
// served, not the Doppler cut (sweep 5), as at the lowest tilt.
func TestDecodeTiltKATXServesTheSurveillanceCut(t *testing.T) {
	got, err := DecodeTilt(t.Context(), readFixture(t, "KATX_test.ar2v.gz"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if got.SweepIndex != 4 || got.Tilt != 3 {
		t.Fatalf("sweep %d tilt %d, want sweep 4 tilt 3", got.SweepIndex, got.Tilt)
	}
	if math.Abs(got.FixedAngle-1.318359375) > 1e-9 {
		t.Errorf("FixedAngle = %v, want 1.318359375, the fixture's Message 5 angle", got.FixedAngle)
	}
	for _, r := range got.Radials {
		if r.VEL != nil && strings.Contains(validString(r.VEL.Values), "x") {
			t.Fatal("the served sweep carries velocity: it is the Doppler cut")
		}
	}
}

// Above 1.8° each angle is cut once, with reflectivity and velocity together.
func TestDecodeTiltKATXSingleCut(t *testing.T) {
	got, err := DecodeTilt(t.Context(), readFixture(t, "KATX_test.ar2v.gz"), 6)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tilt != 6 || math.Abs(got.FixedAngle-3.1201171875) > 1e-9 || len(got.Radials) != 360 {
		t.Fatalf("tilt %d at %v with %d radials, want tilt 6 at 3.1201171875 with 360", got.Tilt, got.FixedAngle, len(got.Radials))
	}
}

func TestDecodeTiltOneIsDecodeLowest(t *testing.T) {
	raw := readFixture(t, "KATX_test.ar2v.gz")
	lowest, err := DecodeLowest(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeTilt(t.Context(), raw, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.SweepIndex != lowest.SweepIndex || got.FixedAngle != lowest.FixedAngle || got.Tilt != 1 || lowest.Tilt != 1 {
		t.Fatalf("tilt 1 = sweep %d tilt %d, lowest = sweep %d tilt %d", got.SweepIndex, got.Tilt, lowest.SweepIndex, lowest.Tilt)
	}
}

// A tilt the VCP does not have is no_recent_scan naming every tilt it has,
// and is not marked as merely not scanned yet.
func TestDecodeTiltBeyondTheVCP(t *testing.T) {
	_, err := DecodeTilt(t.Context(), readFixture(t, "KATX_test.ar2v.gz"), 10)
	se, ok := errors.AsType[*scan.Error](err)
	if !ok || se.Code != scan.NoRecentScan {
		t.Fatalf("error = %v, want no_recent_scan", err)
	}
	for _, want := range []string{"VCP 35 has no tilt 10", "1=0.5°", "3=1.3°", "9=6.4°"} {
		if !strings.Contains(se.Detail, want) {
			t.Errorf("detail %q lacks %q", se.Detail, want)
		}
	}
	if errors.Is(err, scan.ErrTiltNotScanned) {
		t.Error("a tilt outside the VCP is reported as not scanned yet")
	}
}

// A volume cut short before the tilt (still being written, or ended early by
// AVSET) is no_recent_scan wrapping ErrTiltNotScanned, listing the tilts it
// does carry.
func TestSelectTiltNotScanned(t *testing.T) {
	data := []float32{1, nan}
	v := &Volume{VCP: 35, FixedAngles: []float64{0.5, 0.5, 0.9, 0.9, 1.3}, Sweeps: []Sweep{synth(1, data, nil), synth(2, data, data), synth(3, data, nil)}}
	_, err := selectTilt(v, 3)
	se, ok := errors.AsType[*scan.Error](err)
	if !ok || se.Code != scan.NoRecentScan || !errors.Is(err, scan.ErrTiltNotScanned) {
		t.Fatalf("error = %v, want no_recent_scan wrapping ErrTiltNotScanned", err)
	}
	for _, want := range []string{"tilt 3 (1.3°)", "1=0.5° 2=0.9°"} {
		if !strings.Contains(se.Detail, want) {
			t.Errorf("detail %q lacks %q", se.Detail, want)
		}
	}
}

func TestDecodeTiltRejectsZero(t *testing.T) {
	_, err := DecodeTilt(t.Context(), readFixture(t, "KATX_test.ar2v.gz"), 0)
	if se, ok := errors.AsType[*scan.Error](err); !ok || se.Code != scan.Unsupported {
		t.Fatalf("error = %v, want unsupported", err)
	}
}

// The early stop holds for an upper tilt: tilt 2 reads fewer records than the
// whole volume, and tilt 2 fewer than tilt 6.
func TestDecodeTiltStopsAfterItsCuts(t *testing.T) {
	raw := readFixture(t, "KATX_test.ar2v.gz")
	count := func(tilt int) int64 {
		var n atomic.Int64
		if _, err := decodeTilt(t.Context(), raw, newBudget(defaultLimits()), decodeOptions{onRecord: func() { n.Add(1) }}, tilt); err != nil {
			t.Fatal(err)
		}
		return n.Load()
	}
	var all atomic.Int64
	if _, err := loadVolume(t.Context(), raw, newBudget(defaultLimits()), decodeOptions{onRecord: func() { all.Add(1) }}, 0); err != nil {
		t.Fatal(err)
	}
	two, six := count(2), count(6)
	if two >= six || six >= all.Load() {
		t.Fatalf("records read: tilt 2 %d, tilt 6 %d, whole volume %d", two, six, all.Load())
	}
}

// validString marks each valid gate "x", so a test can ask whether any is.
func validString(v []float32) string {
	var b strings.Builder
	for _, x := range v {
		if x == x {
			b.WriteByte('x')
		}
	}
	return b.String()
}

// A tilt past the VCP's count stops once the first radials are read, rather
// than decoding the whole volume to find it has no such tilt (review
// finding 6).
func TestDecodeTiltBeyondTheVCPStopsEarly(t *testing.T) {
	raw := readFixture(t, "KATX_test.ar2v.gz")
	var n, all atomic.Int64
	_, err := decodeTilt(t.Context(), raw, newBudget(defaultLimits()), decodeOptions{onRecord: func() { n.Add(1) }}, 10)
	if se, ok := errors.AsType[*scan.Error](err); !ok || se.Code != scan.NoRecentScan {
		t.Fatalf("error = %v, want no_recent_scan", err)
	}
	if _, err := loadVolume(t.Context(), raw, newBudget(defaultLimits()), decodeOptions{onRecord: func() { all.Add(1) }}, 0); err != nil {
		t.Fatal(err)
	}
	if n.Load()*4 > all.Load() {
		t.Errorf("tilt 10 read %d records of %d", n.Load(), all.Load())
	}
}
