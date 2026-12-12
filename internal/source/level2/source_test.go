package level2

import (
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

const (
	fixturesDir  = "../../../testdata/fixtures"
	referenceDir = "../../../testdata/reference"
)

// fakeBucket is a Lister with downloads. get overrides the default, which
// returns the key's bytes from objects.
type fakeBucket struct {
	*fakeLister

	objects map[string][]byte
	get     func(ctx context.Context, key string) ([]byte, error)
	gets    atomic.Int64
}

func (b *fakeBucket) Get(ctx context.Context, key string) ([]byte, error) {
	b.gets.Add(1)
	if b.get != nil {
		return b.get(ctx, key)
	}
	data, ok := b.objects[key]
	if !ok {
		return nil, &scan.Error{Code: scan.Internal, Detail: "object download failed"}
	}
	return data, nil
}

func newTestSource(r *ring) (*Source, *fakeBucket) {
	b := &fakeBucket{fakeLister: r.finish(false), objects: map[string][]byte{}}
	s := newSource(b)
	s.now = func() time.Time { return r.stampAt(1000) }
	return s, b
}

func TestSourceIdentity(t *testing.T) {
	s := newSource(&fakeBucket{fakeLister: newRing().finish(false)})
	if s.Name() != "l2" || s.DefaultProduct() != "base_reflectivity" || !slices.Equal(s.Products(), []string{"base_reflectivity"}) {
		t.Errorf("Name %q, Products %v, DefaultProduct %q", s.Name(), s.Products(), s.DefaultProduct())
	}
}

func TestUnknownProductMakesNoS3Call(t *testing.T) {
	// test_unsupported_product_raises
	s, b := newTestSource(newRing())
	site := sites.Site{ICAO: "KTST"}
	_, errLatest := s.Latest(t.Context(), site, "N0B")
	_, errHistory := s.History(t.Context(), site, "N0B", 3)
	for name, err := range map[string]error{"Latest": errLatest, "History": errHistory} {
		var se *scan.Error
		if !errors.As(err, &se) || se.Code != scan.Unsupported || se.Detail != `product "N0B" is not a Level II product` {
			t.Errorf("%s: err = %v, want unsupported", name, err)
		}
	}
	if n := b.calls.Load() + b.gets.Load(); n != 0 {
		t.Errorf("%d S3 calls, want none", n)
	}
}

func TestHistoryRejectsNonPositiveLimit(t *testing.T) {
	s, b := newTestSource(newRing())
	for _, n := range []int{0, -1} {
		_, err := s.History(t.Context(), sites.Site{ICAO: "KTST"}, "base_reflectivity", n)
		var se *scan.Error
		if !errors.As(err, &se) || se.Code != scan.Unsupported || se.Detail != fmt.Sprintf("limit must be >= 1, got %d", n) {
			t.Errorf("n=%d: err = %v", n, err)
		}
	}
	if b.calls.Load() != 0 {
		t.Error("S3 called for an invalid limit")
	}
}

func TestSourceLatestAndHistory(t *testing.T) {
	r := newRing()
	r.fill(span(1, 60), 29, 1000)
	s, _ := newTestSource(r)
	site := sites.Site{ICAO: "KTST"}

	latest, err := s.Latest(t.Context(), site, "base_reflectivity")
	if err != nil || latest == nil {
		t.Fatalf("Latest = %v, %v", latest, err)
	}
	if latest.Source != "l2" || latest.Product != "base_reflectivity" || latest.Site != site {
		t.Errorf("ref = %+v", latest)
	}
	hist, err := s.History(t.Context(), site, "base_reflectivity", 4)
	if err != nil || len(hist) != 4 {
		t.Fatalf("History = %d refs, %v", len(hist), err)
	}
	sameScan(t, &hist[3], latest)
	if hist[0].Identity >= hist[1].Identity {
		t.Errorf("not oldest first: %s, %s", hist[0].Identity, hist[1].Identity)
	}
}

func TestSourceLatestNoScan(t *testing.T) {
	s, _ := newTestSource(newRing())
	ref, err := s.Latest(t.Context(), sites.Site{ICAO: "KTST"}, "base_reflectivity")
	if err != nil || ref != nil {
		t.Errorf("Latest = %v, %v; want nil, nil", ref, err)
	}
}

func chunkKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("KTST/1/20261129-000000-%03d-I", i+1)
	}
	return keys
}

func TestDownloadOrder(t *testing.T) {
	// test_chunks_are_ordered_and_concatenated: chunks finish in the reverse
	// of their order, yet are joined in locator order.
	keys := []string{"KTST/3/20260918-150000-001-S", "KTST/3/20260918-150000-002-I", "KTST/3/20260918-150000-003-E"}
	body := map[string]string{keys[0]: "first", keys[1]: "second", keys[2]: "third"}
	done := map[string]chan struct{}{}
	for _, k := range keys {
		done[k] = make(chan struct{})
	}
	b := &fakeBucket{fakeLister: newRing().finish(false)}
	b.get = func(ctx context.Context, key string) ([]byte, error) {
		defer close(done[key])
		if i := slices.Index(keys, key); i+1 < len(keys) {
			select { // finish only after the next chunk has
			case <-done[keys[i+1]]:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return []byte(body[key]), nil
	}
	got, err := newSource(b).Download(t.Context(), scan.Ref{Locator: keys})
	if err != nil || string(got) != "firstsecondthird" {
		t.Errorf("Download = %q, %v", got, err)
	}
}

func TestDownloadRunsAtMost32AtOnce(t *testing.T) {
	keys := chunkKeys(100)
	var inflight, peak atomic.Int64
	release := make(chan struct{})
	var once sync.Once
	b := &fakeBucket{fakeLister: newRing().finish(false)}
	b.get = func(ctx context.Context, key string) ([]byte, error) {
		n := inflight.Add(1)
		defer inflight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if n == downloadWorkers {
			once.Do(func() { close(release) }) // 32 requests are in flight at once
		}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []byte(key[len(key)-5:]), nil
	}
	got, err := newSource(b).Download(t.Context(), scan.Ref{Locator: keys})
	if err != nil {
		t.Fatal(err)
	}
	if p := peak.Load(); p != downloadWorkers {
		t.Errorf("peak concurrency %d, want %d", p, downloadWorkers)
	}
	var want strings.Builder
	for _, k := range keys {
		want.WriteString(k[len(k)-5:])
	}
	if string(got) != want.String() {
		t.Error("chunks joined out of order")
	}
}

func TestDownloadFailure(t *testing.T) {
	keys := chunkKeys(5)
	b := &fakeBucket{fakeLister: newRing().finish(false)}
	b.get = func(ctx context.Context, key string) ([]byte, error) {
		if key == keys[2] {
			return nil, &scan.Error{Code: scan.Internal, Detail: "object download failed"}
		}
		<-ctx.Done() // the others are abandoned once one fails
		return nil, ctx.Err()
	}
	_, err := newSource(b).Download(t.Context(), scan.Ref{Locator: keys})
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.Internal || se.Detail != "object download failed" {
		t.Errorf("err = %v, want internal download failure", err)
	}
}

func TestDownloadEmptyLocator(t *testing.T) {
	got, err := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Download(t.Context(), scan.Ref{})
	if err != nil || len(got) != 0 {
		t.Errorf("Download = %q, %v", got, err)
	}
}

type decodedJSON struct {
	SweepIndex   int     `json:"sweep_index"`
	FixedAngle   float64 `json:"fixed_angle"`
	NRays        int     `json:"nrays"`
	NGates       int     `json:"ngates"`
	FirstGateM   float64 `json:"first_gate_m"`
	GateSpacingM float64 `json:"gate_spacing_m"`
	ScanTime     string  `json:"scan_time"`
	VCP          int     `json:"vcp"`
	Lat          float64 `json:"lat"`
	Lon          float64 `json:"lon"`
}

func readRef(t *testing.T, id string) decodedJSON {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(referenceDir, id, "decoded.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d decodedJSON
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func readGz(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readF32(t *testing.T, path string) []float32 {
	t.Helper()
	b := readGz(t, path)
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

func readF64(t *testing.T, path string) []float64 {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]float64, len(b)/8)
	for i := range out {
		out[i] = math.Float64frombits(binary.LittleEndian.Uint64(b[i*8:]))
	}
	return out
}

func equalBits(t *testing.T, name string, got, want []float32) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: %d values, want %d", name, len(got), len(want))
		return
	}
	for i := range got {
		if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
			t.Errorf("%s[%d] = %v, want %v", name, i, got[i], want[i])
			return
		}
	}
}

func testRef() scan.Ref {
	return scan.Ref{
		Source:           "l2",
		Site:             sites.Site{ICAO: "KATX", Code: "ATX"},
		Product:          "base_reflectivity",
		RequestedProduct: "base_reflectivity",
		Identity:         "20260918-143000",
		ScanTime:         time.Date(2026, 9, 18, 14, 30, 0, 0, time.UTC),
		UploadedAt:       time.Date(2026, 9, 18, 14, 31, 0, 0, time.UTC),
		Complete:         true,
		Locator:          []string{"KATX/1/20260918-143000-001-S"},
	}
}

func decodeFixture(t *testing.T, file string) (*scan.DecodedScan, scan.Ref) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixturesDir, file))
	if err != nil {
		t.Fatal(err)
	}
	ref := testRef()
	got, err := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(t.Context(), raw, ref)
	if err != nil {
		t.Fatalf("Decode(%s): %v", file, err)
	}
	return got, ref
}

func TestDecodeFillsScan(t *testing.T) {
	// test_decode_the_committed_fixture
	got, ref := decodeFixture(t, "KATX_test.ar2v.gz")
	d := readRef(t, "katx")
	if got.ElevationDeg != d.FixedAngle {
		t.Errorf("ElevationDeg = %v, want %v", got.ElevationDeg, d.FixedAngle)
	}
	if got.ElevationDeg < 0.4 || got.ElevationDeg > 0.6 {
		t.Errorf("ElevationDeg = %v, want the 0.48° lowest tilt", got.ElevationDeg)
	}
	type header struct {
		Site                              scan.Site
		Source, Product, RequestedProduct string
		UploadedAt                        time.Time
		Complete                          bool
		VCP, NRays, NGates                int
		RadarLat, RadarLon                float64
		FirstGateM, GateSpacingM          float64
		LenAz, LenEl, LenREF              int
	}
	want := header{
		Site: ref.Site, Source: "l2", Product: ref.Product, RequestedProduct: ref.RequestedProduct,
		UploadedAt: ref.UploadedAt, Complete: ref.Complete,
		VCP: 35, NRays: 720, NGates: d.NGates,
		RadarLat: d.Lat, RadarLon: d.Lon, FirstGateM: d.FirstGateM, GateSpacingM: d.GateSpacingM,
		LenAz: 720, LenEl: 720, LenREF: 720 * d.NGates,
	}
	have := header{
		Site: got.Site, Source: got.Source, Product: got.Product, RequestedProduct: got.RequestedProduct,
		UploadedAt: got.UploadedAt, Complete: got.Complete,
		VCP: got.VCP, NRays: got.NRays(), NGates: got.NGates,
		RadarLat: got.RadarLat, RadarLon: got.RadarLon, FirstGateM: got.FirstGateM, GateSpacingM: got.GateSpacingM,
		LenAz: len(got.Azimuth), LenEl: len(got.Elevation), LenREF: len(got.REF),
	}
	if have != want {
		t.Errorf("scan header = %+v, want %+v", have, want)
	}
	// scan_time is the selected sweep's own first radial (sweep 6, 288.643 s
	// into a volume that began 18:09:41), not the volume start.
	if want := time.Date(2026, 5, 1, 18, 14, 29, 643_000_000, time.UTC); !got.ScanTime.Equal(want) || got.ScanTime.Location() != time.UTC {
		t.Errorf("ScanTime = %v, want %v UTC", got.ScanTime, want)
	}
	if got.RHO == nil {
		t.Error("RHO is nil on a dual-pol volume")
	}
}

func TestDecodeMatchesReference(t *testing.T) {
	for _, tc := range []struct{ id, file string }{
		{"katx", "KATX_test.ar2v.gz"},
		{"l2-storm", "l2_storm.bin"},
		{"l2-progress", "l2_progress.bin"}, // in progress: a sector of the sweep
	} {
		t.Run(strings.ReplaceAll(tc.id, "-", "_"), func(t *testing.T) {
			got, _ := decodeFixture(t, tc.file)
			d := readRef(t, tc.id)
			dir := filepath.Join(referenceDir, tc.id)
			if got.VCP != d.VCP || got.NRays() != d.NRays || got.NGates != d.NGates || got.ElevationDeg != d.FixedAngle {
				t.Errorf("VCP %d NRays %d NGates %d el %v, want %d %d %d %v",
					got.VCP, got.NRays(), got.NGates, got.ElevationDeg, d.VCP, d.NRays, d.NGates, d.FixedAngle)
			}
			if got.ScanTime.Format("2006-01-02T15:04:05Z") != d.ScanTime {
				t.Errorf("ScanTime = %v, want %s", got.ScanTime, d.ScanTime)
			}
			equalBits(t, "REF", got.REF, readF32(t, filepath.Join(dir, "ref.f32.gz")))
			wantRHO := readF32(t, filepath.Join(dir, "rho.f32.gz"))
			if got.RHO == nil {
				if slices.ContainsFunc(wantRHO, func(x float32) bool { return x == x }) {
					t.Error("RHO is nil, but the reference has RHO gates")
				}
			} else {
				equalBits(t, "RHO", got.RHO, wantRHO)
			}
			az := readF64(t, filepath.Join(dir, "az.f64"))
			for i, a := range got.Azimuth {
				if float32(a) != float32(az[i]) {
					t.Errorf("azimuth[%d] = %v, want %v", i, a, az[i])
					break
				}
			}
			el := readF64(t, filepath.Join(dir, "el.f64"))
			for i, e := range got.Elevation {
				if float32(e) != float32(el[i]) {
					t.Errorf("elevation[%d] = %v, want %v", i, e, el[i])
					break
				}
			}
		})
	}
}

func TestDecodeRejectsGarbage(t *testing.T) {
	// test_decode_rejects_garbage
	_, err := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(t.Context(), []byte("not a volume"), testRef())
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.DecodeFailed {
		t.Errorf("err = %v, want decode_failed", err)
	}
}

func TestDecodeCanceled(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixturesDir, "KATX_test.ar2v.gz"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(ctx, raw, testRef())
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// A ref with a tilt decodes that tilt (issue #47): tilt 3 of the VCP 35
// fixture is its 1.32° surveillance cut, and the scan says which tilt it is.
func TestDecodeServesTheRefsTilt(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixturesDir, "KATX_test.ar2v.gz"))
	if err != nil {
		t.Fatal(err)
	}
	ref := testRef()
	ref.Tilt = 3
	got, err := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(t.Context(), raw, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tilt != 3 || math.Abs(got.ElevationDeg-1.318359375) > 1e-9 || got.NRays() != 720 {
		t.Errorf("tilt %d at %v° with %d rays, want tilt 3 at 1.318359375° with 720", got.Tilt, got.ElevationDeg, got.NRays())
	}
}

// Without a tilt the lowest is served and reported as tilt 1.
func TestDecodeWithoutTiltIsTiltOne(t *testing.T) {
	got, _ := decodeFixture(t, "KATX_test.ar2v.gz")
	if got.Tilt != 1 {
		t.Errorf("Tilt = %d, want 1", got.Tilt)
	}
}
