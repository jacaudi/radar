package archive2

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

const (
	fixturesDir  = "../../../testdata/fixtures"
	referenceDir = "../../../testdata/reference"
)

func readFixture(tb testing.TB, name string) []byte {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join(fixturesDir, name))
	if err != nil {
		tb.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func readGz(tb testing.TB, path string) []byte {
	tb.Helper()
	f, err := os.Open(path)
	if err != nil {
		tb.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		tb.Fatalf("gunzip %s: %v", path, err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		tb.Fatalf("read %s: %v", path, err)
	}
	return b
}

func f32s(b []byte) []float32 {
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

type decodedJSON struct {
	SweepIndex int `json:"sweep_index"`
	NRays      int `json:"nrays"`
	NGates     int `json:"ngates"`
	VCP        int `json:"vcp"`
}

func readDecoded(tb testing.TB, id string) decodedJSON {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join(referenceDir, id, "decoded.json"))
	if err != nil {
		tb.Fatal(err)
	}
	var d decodedJSON
	if err := json.Unmarshal(b, &d); err != nil {
		tb.Fatal(err)
	}
	return d
}

// flatten lays a sweep's moment out rays x gates, NaN where the radial has no
// such moment or is shorter, the way Py-ART's get_data pads it.
func flatten(radials []Radial, gates int, pick func(Radial) *Moment) []float32 {
	out := make([]float32, 0, len(radials)*gates)
	nan := float32(math.NaN())
	for _, r := range radials {
		m := pick(r)
		for g := range gates {
			v := nan
			if m != nil && g < len(m.Values) {
				v = m.Values[g]
			}
			out = append(out, v)
		}
	}
	return out
}

func equalBits(t *testing.T, name string, got, want []float32) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d values, want %d", name, len(got), len(want))
	}
	for i := range got {
		g, w := got[i], want[i]
		bothNaN := math.IsNaN(float64(g)) && math.IsNaN(float64(w)) // NaN payloads may differ; NaN position may not
		if math.Float32bits(g) != math.Float32bits(w) && !bothNaN {
			t.Errorf("%s[%d] = %v (%#x), want %v (%#x)", name, i, g, math.Float32bits(g), w, math.Float32bits(w))
			return
		}
	}
}

func decodeFixture(tb testing.TB, raw []byte) *Volume {
	tb.Helper()
	v, err := Decode(tb.Context(), raw)
	if err != nil {
		tb.Fatalf("Decode: %v", err)
	}
	return v
}

// decodedOnce is each fixture's full decode, shared by every test that only
// reads it: a full decode of KATX or the storm volume takes 5-8 s under
// -race, and nine tests read one.
var decodedOnce sync.Map // fixture name → func() (*Volume, error)

// decoded is the shared full decode of the fixture name. Tests must not
// change it; a test that does decodes its own with decodeFixture.
func decoded(tb testing.TB, name string) *Volume {
	tb.Helper()
	// The decode is shared, so it must not end with the test that ran it.
	ctx := context.WithoutCancel(tb.Context())
	f, _ := decodedOnce.LoadOrStore(name, sync.OnceValues(func() (*Volume, error) {
		raw, err := os.ReadFile(filepath.Join(fixturesDir, name))
		if err != nil {
			return nil, err
		}
		return Decode(ctx, raw)
	}))
	once, ok := f.(func() (*Volume, error))
	if !ok {
		tb.Fatalf("decode %s: memo holds %T", name, f)
	}
	v, err := once()
	if err != nil {
		tb.Fatalf("decode %s: %v", name, err)
	}
	return v
}

// katx is the shared full decode of the KATX fixture: read it, never change
// it.
func katx(tb testing.TB) *Volume {
	tb.Helper()
	return decoded(tb, "KATX_test.ar2v.gz")
}

func TestDecodeKATXMatchesPyART(t *testing.T) {
	v := katx(t)
	if len(v.Sweeps) != 14 {
		t.Fatalf("%d sweeps, want 14", len(v.Sweeps))
	}
	for i, s := range v.Sweeps {
		want := 720
		if i >= 8 {
			want = 360
		}
		if len(s.Radials) != want {
			t.Errorf("sweep %d: %d radials, want %d", i, len(s.Radials), want)
		}
	}
	d := readDecoded(t, "katx")
	s := v.Sweeps[d.SweepIndex]
	if len(s.Radials) != d.NRays {
		t.Fatalf("selected sweep has %d radials, want %d", len(s.Radials), d.NRays)
	}
	dir := filepath.Join(referenceDir, "katx")
	equalBits(t, "REF", flatten(s.Radials, d.NGates, func(r Radial) *Moment { return r.REF }),
		f32s(readGz(t, filepath.Join(dir, "ref.f32.gz"))))
	equalBits(t, "RHO", flatten(s.Radials, d.NGates, func(r Radial) *Moment { return r.RHO }),
		f32s(readGz(t, filepath.Join(dir, "rho.f32.gz"))))

	az, err := os.ReadFile(filepath.Join(dir, "az.f64"))
	if err != nil {
		t.Fatal(err)
	}
	if len(az)/8 != len(s.Radials) {
		t.Fatalf("az.f64 has %d values for %d radials", len(az)/8, len(s.Radials))
	}
	for i, r := range s.Radials {
		want := float32(math.Float64frombits(binary.LittleEndian.Uint64(az[i*8:])))
		if got := float32(r.Azimuth); got != want {
			t.Errorf("azimuth[%d] = %v, want %v", i, got, want)
			break
		}
	}
	m := s.Radials[0].REF
	if m == nil || m.FirstGateM != 2125 || m.GateSpacingM != 250 || m.Gates != d.NGates {
		t.Errorf("REF geometry = %+v, want first 2125 m, spacing 250 m, %d gates", m, d.NGates)
	}
}

func TestDecodeDates(t *testing.T) {
	v := katx(t)
	want := time.Date(2026, 5, 1, 18, 9, 41, 0, time.UTC)
	if !v.Start.Equal(want) {
		t.Errorf("Start = %v, want %v", v.Start, want)
	}
	if v.Start.Location() != time.UTC {
		t.Errorf("Start location = %v, want UTC", v.Start.Location())
	}
	// The selected sweep's first radial is the reference scan_time 18:14:29.
	if got := v.Sweeps[6].Radials[0].Time.Truncate(time.Second); !got.Equal(time.Date(2026, 5, 1, 18, 14, 29, 0, time.UTC)) {
		t.Errorf("sweep 6 first radial time = %v", got)
	}
	if v.VCP != 35 {
		t.Errorf("VCP = %d, want 35", v.VCP)
	}
	if math.Abs(v.Lat-48.194610595703125) > 0 || math.Abs(v.Lon+122.49569702148438) > 0 {
		t.Errorf("location = %v, %v", v.Lat, v.Lon)
	}
}

func TestFixedAnglesFromMessage5(t *testing.T) {
	v := katx(t)
	want := []float64{0.48, 0.48, 0.88, 0.88, 1.32, 1.32, 0.48, 0.48, 1.8, 2.42, 3.12, 4, 5.1, 6.42}
	if len(v.FixedAngles) != len(want) {
		t.Fatalf("%d fixed angles, want %d: %v", len(v.FixedAngles), len(want), v.FixedAngles)
	}
	for i, a := range v.FixedAngles {
		if got := math.Round(a*100) / 100; got != want[i] {
			t.Errorf("FixedAngles[%d] = %v, want %v", i, got, want[i])
		}
	}
	for i, s := range v.Sweeps {
		if s.ElevationNumber != i+1 {
			t.Errorf("sweep %d has ElevationNumber %d", i, s.ElevationNumber)
		}
	}
}

func TestDecodeStormAndProgress(t *testing.T) {
	for _, tc := range []struct{ id, file string }{
		{"l2-storm", "l2_storm.bin"},
		{"l2-progress", "l2_progress.bin"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			v := decoded(t, tc.file)
			d := readDecoded(t, tc.id)
			if v.VCP != d.VCP {
				t.Errorf("VCP = %d, want %d", v.VCP, d.VCP)
			}
			if d.SweepIndex >= len(v.Sweeps) {
				t.Fatalf("%d sweeps, need index %d", len(v.Sweeps), d.SweepIndex)
			}
			s := v.Sweeps[d.SweepIndex]
			if len(s.Radials) != d.NRays {
				t.Fatalf("%d radials, want %d", len(s.Radials), d.NRays)
			}
			got := flatten(s.Radials, d.NGates, func(r Radial) *Moment { return r.REF })
			equalBits(t, "REF", got, f32s(readGz(t, filepath.Join(referenceDir, tc.id, "ref.f32.gz"))))
			rho := filepath.Join(referenceDir, tc.id, "rho.f32.gz")
			equalBits(t, "RHO", flatten(s.Radials, d.NGates, func(r Radial) *Moment { return r.RHO }), f32s(readGz(t, rho)))
		})
	}
}

func TestDecodeGzipAndRawAgree(t *testing.T) {
	raw := readFixture(t, "smoke_l2.bin")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	a, b := decodeFixture(t, raw), decodeFixture(t, buf.Bytes())
	if len(a.Sweeps) != len(b.Sweeps) || len(a.Sweeps[0].Radials) != len(b.Sweeps[0].Radials) || !a.Start.Equal(b.Start) {
		t.Error("gzip and raw decode differ")
	}
}

func TestTruncatedInputs(t *testing.T) {
	raw := readFixture(t, "smoke_l2.bin")
	for n := 0; n < len(raw); n += 997 {
		v, err := Decode(t.Context(), raw[:n])
		var se *scan.Error
		switch {
		case err == nil && v == nil:
			t.Errorf("prefix %d: nil volume without error", n)
		case err != nil && (!errors.As(err, &se) || se.Code != scan.DecodeFailed || se.Detail != "could not read Level II volume"):
			t.Errorf("prefix %d: error %v is not the decode_failed scan.Error", n, err)
		}
	}
}

func TestDecodeGarbageIsDecodeFailed(t *testing.T) {
	for name, in := range map[string][]byte{
		"empty":    nil,
		"short":    []byte("AR2V0006."),
		"not_l2":   bytes.Repeat([]byte{0x42}, 4096),
		"bad_gzip": {0x1f, 0x8b, 0x08, 0x00, 0xff},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Decode(t.Context(), in)
			var se *scan.Error
			if !errors.As(err, &se) || se.Code != scan.DecodeFailed {
				t.Fatalf("error = %v, want decode_failed", err)
			}
		})
	}
}

func TestDecodeHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	raw := readFixture(t, "smoke_l2.bin")
	if _, err := Decode(ctx, raw); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

// head returns the volume header and the first n LDM records of raw, the last
// with a negated length as a volume's final record has.
func head(tb testing.TB, raw []byte, n int) []byte {
	tb.Helper()
	data, err := inflate(raw, newBudget(defaultLimits()))
	if err != nil {
		tb.Fatal(err)
	}
	recs, err := splitRecords(data)
	if err != nil {
		tb.Fatal(err)
	}
	out := slices.Clone(data[:volumeHeaderLen])
	for i, rec := range recs[:n] {
		size := uint32(len(rec))
		if i == n-1 {
			size = -size
		}
		out = binary.BigEndian.AppendUint32(out, size)
		out = append(out, rec...)
	}
	return out
}

func FuzzDecode(f *testing.F) {
	// The head (volume header, metadata record and first radial record) of
	// each fixture: whole fixtures cost seconds per exec under coverage
	// instrumentation, so a 30 s run would mutate almost nothing. head
	// negates the last length, so the seeds reach the final-record framing.
	for _, name := range []string{"smoke_l2.bin", "l2_progress.bin", "l2_storm.bin", "KATX_test.ar2v.gz"} {
		f.Add(head(f, readFixture(f, name), 2))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		_, _ = Decode(t.Context(), raw)
	})
}

// FuzzParseMessages mutates decompressed message streams directly: bzip2's
// checksums make mutated compressed records fail before any message parsing,
// so FuzzDecode alone barely reaches it. Seeds are the start of each of the
// first two records, and the first Message 5 of the metadata record.
func FuzzParseMessages(f *testing.F) {
	for _, name := range []string{"smoke_l2.bin", "l2_progress.bin", "KATX_test.ar2v.gz"} {
		data, err := inflate(readFixture(f, name), newBudget(defaultLimits()))
		if err != nil {
			f.Fatal(err)
		}
		recs, err := splitRecords(data)
		if err != nil {
			f.Fatal(err)
		}
		for i, rec := range recs[:2] {
			buf, err := decompressRecord(rec, newBudget(defaultLimits()))
			if err != nil {
				f.Fatal(err)
			}
			f.Add(buf[:min(len(buf), 16<<10)])
			if i == 0 {
				tail := buf[firstMessage5(f, buf):]
				f.Add(tail[:min(len(tail), 3*legacyMsgLen)])
			}
		}
	}
	f.Fuzz(func(t *testing.T, buf []byte) {
		_, _ = parseMessages(t.Context(), buf, newBudget(limits{inflated: 1 << 20, gates: 1 << 22}))
	})
}

// firstMessage5 returns the offset of the first Message 5 in the metadata record.
func firstMessage5(tb testing.TB, buf []byte) int {
	tb.Helper()
	for off := 0; off+ctmLen+msgHeaderLen <= len(buf); off += legacyMsgLen {
		if buf[off+ctmLen+3] == typeMessage5 {
			return off
		}
	}
	tb.Fatal("no Message 5 in the metadata record")
	return 0
}

// hostileArchive is a valid volume header followed by n copies of the
// testdata record: 1000 Message 31s of 60 000 bytes whose REF, VEL and RHO
// blocks overlap one gate run, so ~39 KB of input inflates to ~60 MB of
// bytes and 180 M decoded gates, past the default budgets.
// testdata/gen_hostile.py writes it.
func hostileArchive(tb testing.TB, n int) []byte {
	tb.Helper()
	return hostileArchiveOf(tb, "hostile_record.bz2", n)
}

// smallHostileArchive is hostileArchive of the 8-message record (~480 KB and
// 1.44 M gates a record), for tests that set their own small budgets:
// inflating the full record costs ~14 s under -race, this one a fraction of
// a second.
func smallHostileArchive(tb testing.TB, n int) []byte {
	tb.Helper()
	return hostileArchiveOf(tb, "hostile_record_small.bz2", n)
}

func hostileArchiveOf(tb testing.TB, record string, n int) []byte {
	tb.Helper()
	rec, err := os.ReadFile(filepath.Join("testdata", record))
	if err != nil {
		tb.Fatal(err)
	}
	out := slices.Clone(readFixture(tb, "smoke_l2.bin")[:volumeHeaderLen])
	for range n {
		out = binary.BigEndian.AppendUint32(out, uint32(len(rec)))
		out = append(out, rec...)
	}
	return out
}

func TestHostileRecordsHitTheBudget(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Decode(t.Context(), hostileArchive(t, 20))
	runtime.ReadMemStats(&after)
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.DecodeFailed || se.Detail != "could not read Level II volume" {
		t.Fatalf("error = %v, want decode_failed", err)
	}
	// Without a budget this input decodes ~15 GB. With one, the bytes
	// allocated are bounded by the caps, whatever the worker count:
	//   - 2*maxInflatedBytes: the inflated cap, read once into 1 MiB
	//     chunks and copied once into the record buffer;
	//   - 4*maxGates: the gate cap at 4 bytes a gate;
	//   - 512 MiB: read buffers, parsing garbage, and the race detector,
	//     which adds ~50 MiB per in-flight record.
	// 1.5 GiB in all. Allocation rises with each worker up to 4 (each
	// inflates one more record before the gate budget trips) and falls
	// once the shared inflated budget binds first. Measured TotalAlloc
	// under -race, MiB by GOMAXPROCS: 1→705, 2→882, 3→1059, 4→1236,
	// 5→281, 8→291, 32→332; the peak is 1236 at 4 workers (1007
	// without -race).
	const ceiling = 2*maxInflatedBytes + 4*maxGates + 512<<20
	if got := after.TotalAlloc - before.TotalAlloc; got > ceiling {
		t.Errorf("hostile decode allocated %d MiB, want under %d", got>>20, uint64(ceiling)>>20)
	}
}

func TestBudgetsAreEnforced(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  []byte
		lim  limits
		want error
	}{
		// Each small record inflates to ~480 KB, so the first one trips
		// 256 KiB before any gates are decoded.
		"inflated_records": {smallHostileArchive(t, 3), limits{inflated: 256 << 10, gates: 1 << 30}, errInflatedBudget},
		// An unlimited inflated budget must still let the record through,
		// and its 1.44 M gates trip 1 Mi.
		"gates":  {smallHostileArchive(t, 1), limits{inflated: math.MaxInt64, gates: 1 << 20}, errGateBudget},
		"gunzip": {gzipOf(t, make([]byte, 2<<20)), limits{inflated: 1 << 20, gates: math.MaxInt64}, errInflatedBudget},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decodeWith(t.Context(), tc.raw, tc.lim)
			var se *scan.Error
			if !errors.As(err, &se) || se.Code != scan.DecodeFailed {
				t.Fatalf("error = %v, want decode_failed", err)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("cause = %v, want %v", se.Err, tc.want)
			}
		})
	}
}

func TestRealFixturesFitTheBudgets(t *testing.T) {
	for _, name := range []string{"KATX_test.ar2v.gz", "l2_storm.bin", "l2_progress.bin", "smoke_l2.bin"} {
		dl := defaultLimits()
		b := newBudget(dl)
		if _, err := decodeBudget(t.Context(), readFixture(t, name), b); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Logf("%s: inflated %d MiB of %d, gates %d M of %d", name,
			b.inflated.Load()>>20, dl.inflated>>20, b.gates.Load()>>20, dl.gates>>20)
		if b.inflated.Load()*2 > dl.inflated || b.gates.Load()*2 > dl.gates {
			t.Errorf("%s uses over half a budget", name)
		}
	}
}

func gzipOf(tb testing.TB, b []byte) []byte {
	tb.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		tb.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// A cancel that lands while a record is being parsed stops the parse at the
// next message instead of finishing every radial of the record (a Level II
// record holds hundreds). The hook cancels after inflation, before the parse.
func TestCancelMidRecordStopsTheParse(t *testing.T) {
	raw := readFixture(t, "smoke_l2.bin")
	data, err := inflate(raw, newBudget(defaultLimits()))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := splitRecords(data)
	if err != nil || len(recs) < 2 {
		t.Fatalf("records = %d, %v", len(recs), err)
	}
	// The second record is radial data; sanity-check it parses fully first.
	full, err := unpackRecord(t.Context(), recs[1], newBudget(defaultLimits()), decodeOptions{})
	if err != nil || len(full.radials) < 10 {
		t.Fatalf("uncancelled record: %d radials, %v", len(full.radials), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got, err := unpackRecord(ctx, recs[1], newBudget(defaultLimits()), decodeOptions{onRecord: cancel})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if len(got.radials) != 0 {
		t.Errorf("parsed %d radials after the cancel, want none", len(got.radials))
	}
}
