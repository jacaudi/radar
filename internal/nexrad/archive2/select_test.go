package archive2

import (
	"errors"
	"math"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/scan"
)

var nan = float32(math.NaN())

// synth builds a sweep of one radial at elevation number n whose REF and VEL
// have the given gate values (nil = the radial carries no such moment).
func synth(n int, ref, vel []float32) Sweep {
	var r Radial
	if len(ref) != 0 {
		r.REF = &Moment{Gates: len(ref), Values: ref}
	}
	if len(vel) != 0 {
		r.VEL = &Moment{Gates: len(vel), Values: vel}
	}
	return Sweep{ElevationNumber: n, Radials: []Radial{r}}
}

func TestSelectSweepKATX(t *testing.T) {
	// Measured on this fixture (VCP 35, 14 sweeps, as the Python test records):
	//   sweep 0  el=0.483  vel=0        surveillance
	//   sweep 1  el=0.483  vel>0        Doppler
	//   sweep 6  el=0.483  vel=0        surveillance (SAILS)
	//   sweep 7  el=0.483  vel>0        Doppler
	v := katx(t)
	got, err := selectSweep(v)
	if err != nil {
		t.Fatal(err)
	}
	if got != 6 {
		t.Fatalf("selected sweep %d, want 6 (the last surveillance cut, not the Doppler cut 7)", got)
	}
	if n := countValid(v.Sweeps[6], func(r Radial) *Moment { return r.VEL }); n != 0 {
		t.Errorf("selected sweep has %d velocity gates, want 0", n)
	}
	if n := countValid(v.Sweeps[7], func(r Radial) *Moment { return r.VEL }); n == 0 {
		t.Error("sweep 7 has no velocity gates; the fixture no longer exercises the Doppler case")
	}
	lowest := slices.Min(v.FixedAngles)
	if a := v.FixedAngles[v.Sweeps[got].ElevationNumber-1]; math.Abs(a-lowest) > 0.15 {
		t.Errorf("selected %v deg, lowest %v", a, lowest)
	}
}

// Py-ART returns sweeps in VCP order, not sorted by elevation; the fixture
// must exercise that, or the selection rule is untested against it.
func TestSweepsAreInVCPOrderNotSortedByElevation(t *testing.T) {
	if v := katx(t); slices.IsSorted(v.FixedAngles) {
		t.Fatalf("fixed angles %v are sorted; the fixture must exercise the unsorted case", v.FixedAngles)
	}
}

func TestNoVelocityVolumeHasNoSurveillanceCut(t *testing.T) {
	// Real volume with its velocity stripped: no sweep is a surveillance cut,
	// so the last candidate with reflectivity wins (sweep 7), where the
	// velocity rule gave sweep 6. It changes the volume, so it decodes its
	// own rather than the shared one.
	v := decodeFixture(t, readFixture(t, "KATX_test.ar2v.gz"))
	for i := range v.Sweeps {
		for j := range v.Sweeps[i].Radials {
			v.Sweeps[i].Radials[j].VEL = nil
		}
	}
	got, err := selectSweep(v)
	if err != nil {
		t.Fatal(err)
	}
	if got != 7 {
		t.Errorf("selected sweep %d, want 7", got)
	}
}

func TestSelectionRules(t *testing.T) {
	data := []float32{1, nan}
	none := []float32{nan, nan}
	for name, tc := range map[string]struct {
		sweeps []Sweep
		angles []float64
		want   int
	}{
		"last_surveillance_cut_wins": {
			[]Sweep{synth(1, data, none), synth(2, data, data), synth(3, data, none), synth(4, data, data)},
			[]float64{0.5, 0.5, 0.5, 0.5}, 2,
		},
		"surveillance_needs_reflectivity": {
			[]Sweep{synth(1, data, none), synth(2, none, none), synth(3, data, data)},
			[]float64{0.5, 0.5, 0.5}, 0,
		},
		"no_surveillance_takes_last_with_reflectivity": {
			[]Sweep{synth(1, data, data), synth(2, data, data), synth(3, none, data)},
			[]float64{0.5, 0.5, 0.5}, 1,
		},
		"no_reflectivity_takes_last_candidate": {
			[]Sweep{synth(1, none, data), synth(2, none, data)},
			[]float64{0.5, 0.5}, 1,
		},
		"higher_tilts_are_not_candidates": {
			[]Sweep{synth(1, data, none), synth(2, data, none)},
			[]float64{0.5, 1.5}, 0,
		},
		"within_tolerance_is_a_candidate": {
			[]Sweep{synth(1, data, none), synth(2, data, none), synth(3, data, none)},
			[]float64{0.5, 0.5, 0.625}, 2,
		},
		"unsorted_vcp_order": {
			[]Sweep{synth(1, data, none), synth(2, data, none), synth(3, data, none)},
			[]float64{1.5, 0.5, 1.5}, 1,
		},
		"no_velocity_anywhere_picks_last_with_reflectivity": {
			[]Sweep{synth(1, data, nil), synth(2, data, nil)},
			[]float64{0.5, 0.5}, 1,
		},
		"a_radial_without_reflectivity_has_none": {
			[]Sweep{synth(1, data, none), synth(2, nil, none)},
			[]float64{0.5, 0.5}, 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := selectSweep(&Volume{VCP: 1, FixedAngles: tc.angles, Sweeps: tc.sweeps})
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("selected %d, want %d", got, tc.want)
			}
		})
	}
}

func TestSelectNoSweepsIsDecodeFailed(t *testing.T) {
	_, err := selectSweep(&Volume{VCP: 1})
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.DecodeFailed {
		t.Fatalf("error = %v, want decode_failed", err)
	}
}

// A volume whose header carries no VCP is refused, not given VCP 0.
func TestVCPMissingIsDecodeFailed(t *testing.T) {
	raw := readFixture(t, "smoke_l2.bin")
	data, err := inflate(raw, newBudget(defaultLimits()))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := splitRecords(data)
	if err != nil {
		t.Fatal(err)
	}
	// Drop the metadata record: the radials remain, Message 5 does not.
	noMeta := slices.Clone(data[:volumeHeaderLen])
	for _, rec := range recs[1:] {
		noMeta = append(noMeta, byte(len(rec)>>24), byte(len(rec)>>16), byte(len(rec)>>8), byte(len(rec)))
		noMeta = append(noMeta, rec...)
	}
	_, err = DecodeLowest(t.Context(), noMeta)
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.DecodeFailed || se.Detail != "volume header carries no VCP" {
		t.Fatalf(`error = %v, want decode_failed "volume header carries no VCP"`, err)
	}
}

func TestDecodeLowestEqualsFullDecode(t *testing.T) {
	for _, name := range []string{"KATX_test.ar2v.gz", "l2_storm.bin", "l2_progress.bin", "smoke_l2.bin"} {
		t.Run(name, func(t *testing.T) {
			raw := readFixture(t, name)
			full := decoded(t, name)
			idx, err := selectSweep(full)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeLowest(t.Context(), raw)
			if err != nil {
				t.Fatal(err)
			}
			want := full.Sweeps[idx]
			type facts struct {
				index, vcp int
				lat, lon   float64
			}
			if g, w := (facts{got.SweepIndex, got.VCP, got.Lat, got.Lon}), (facts{idx, full.VCP, full.Lat, full.Lon}); g != w {
				t.Errorf("got %+v, want %+v", g, w)
			}
			if !got.Start.Equal(want.Radials[0].Time) {
				t.Errorf("Start = %v, want the sweep's first radial %v", got.Start, want.Radials[0].Time)
			}
			if len(got.Radials) != len(want.Radials) {
				t.Fatalf("%d radials, want %d", len(got.Radials), len(want.Radials))
			}
			for i := range got.Radials {
				g, w := got.Radials[i], want.Radials[i]
				if g.Azimuth != w.Azimuth || g.Elevation != w.Elevation || !g.Time.Equal(w.Time) {
					t.Errorf("radial %d differs: %+v vs %+v", i, g, w)
					continue
				}
				if (g.REF == nil) != (w.REF == nil) {
					t.Errorf("radial %d REF presence differs", i)
					continue
				}
				if g.REF != nil {
					equalBits(t, "REF", g.REF.Values, w.REF.Values)
				}
			}
		})
	}
}

func TestDecodeLowestKATXFacts(t *testing.T) {
	got, err := DecodeLowest(t.Context(), readFixture(t, "KATX_test.ar2v.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if got.SweepIndex != 6 || got.VCP != 35 || len(got.Radials) != 720 {
		t.Errorf("index %d vcp %d radials %d, want 6, 35, 720", got.SweepIndex, got.VCP, len(got.Radials))
	}
	if math.Abs(got.FixedAngle-0.4833984375) > 1e-9 {
		t.Errorf("FixedAngle = %v", got.FixedAngle)
	}
	// Python: the sweep's own time, 4m49s into the volume.
	if got.Start.Format("2006-01-02T15:04:05.000Z") != "2026-05-01T18:14:29.643Z" {
		t.Errorf("Start = %v", got.Start)
	}
}

func TestDecodePartialSweep(t *testing.T) {
	got, err := DecodeLowest(t.Context(), readFixture(t, "smoke_l2.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if got.SweepIndex != 0 || len(got.Radials) != 120 {
		t.Fatalf("index %d with %d radials, want 0 with 120", got.SweepIndex, len(got.Radials))
	}
	az := make([]float64, len(got.Radials))
	for i, r := range got.Radials {
		az[i] = r.Azimuth
	}
	if geo.Spans360(az) {
		t.Error("a 120-radial sector must not span 360")
	}
}

func TestEarlyStopReadsFewerRecords(t *testing.T) {
	raw := readFixture(t, "KATX_test.ar2v.gz")
	var all, early atomic.Int64
	b := newBudget(defaultLimits())
	if _, err := loadVolume(t.Context(), raw, b, decodeOptions{onRecord: func() { all.Add(1) }}, 0); err != nil {
		t.Fatal(err)
	}
	b = newBudget(defaultLimits())
	v, err := loadVolume(t.Context(), raw, b, decodeOptions{onRecord: func() { early.Add(1) }}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if early.Load() >= all.Load() {
		t.Fatalf("early stop read %d records, full decode %d", early.Load(), all.Load())
	}
	t.Logf("records: %d of %d", early.Load(), all.Load())
	if idx, err := selectSweep(v); err != nil || idx != 6 {
		t.Errorf("selection on the truncated volume = %d, %v; want 6", idx, err)
	}
}

// The inflated budget holds when records unpack concurrently: workers reserve
// before they read, so N of them cannot each read the whole remainder.
func TestBudgetHoldsUnderParallelUnpacking(t *testing.T) {
	prev := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })

	const limit = 100 << 20 // each hostile record inflates to ~60 MB
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	b := newBudget(limits{inflated: limit, gates: math.MaxInt64})
	_, err := decodeBudget(t.Context(), hostileArchive(t, 16), b)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, errInflatedBudget) {
		t.Fatalf("error = %v, want %v", err, errInflatedBudget)
	}
	if got := b.inflated.Load(); got > limit {
		t.Errorf("charged %d MiB, over the %d MiB budget", got>>20, limit>>20)
	}
	// 8 workers, each holding at most its record's bytes (60 MB) plus gates
	// of one 1000-radial record; without reservation they would still stop
	// at the budget, so the bound is on what was reserved, asserted above.
	t.Logf("allocated %d MiB", (after.TotalAlloc-before.TotalAlloc)>>20)
}

func BenchmarkDecodeLowestKATX(b *testing.B) {
	raw := readFixture(b, "KATX_test.ar2v.gz")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := DecodeLowest(b.Context(), raw); err != nil {
			b.Fatal(err)
		}
	}
}

func countValid(s Sweep, pick func(Radial) *Moment) int {
	n := 0
	for _, r := range s.Radials {
		if m := pick(r); m != nil {
			for _, v := range m.Values {
				if !math.IsNaN(float64(v)) {
					n++
				}
			}
		}
	}
	return n
}
