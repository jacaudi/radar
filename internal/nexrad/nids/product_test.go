package nids

import (
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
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

type decodedJSON struct {
	ProductCode int     `json:"product_code"`
	FixedAngle  float64 `json:"fixed_angle"`
	NRays       int     `json:"nrays"`
	NGates      int     `json:"ngates"`
	FirstGateM  float64 `json:"first_gate_m"`
	ScanTime    string  `json:"scan_time"`
	VCP         int     `json:"vcp"`
	Lat         float64 `json:"lat"`
	Lon         float64 `json:"lon"`
}

func loadDecoded(tb testing.TB, id string) decodedJSON {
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

func checkAgainstReference(t *testing.T, fixture, id string, wantSpacing float64) {
	t.Helper()
	d := loadDecoded(t, id)
	p, err := Decode(t.Context(), readFixture(t, fixture))
	if err != nil {
		t.Fatal(err)
	}
	type shape struct{ code, radials, gates int }
	if got, want := (shape{p.Code, len(p.Radials), p.NGates}), (shape{d.ProductCode, d.NRays, d.NGates}); got != want {
		t.Fatalf("shape = %+v, want %+v", got, want)
	}
	scanTime, err := time.Parse(time.RFC3339, d.ScanTime)
	if err != nil {
		t.Fatal(err)
	}
	type meta struct {
		spacing, firstGate, elevation, lat, lon float64
		vcp                                     int
		scanTime                                time.Time
	}
	got := meta{p.GateSpacingM, p.FirstGateM, p.Elevation, p.Lat, p.Lon, p.VCP, p.ScanTime}
	want := meta{wantSpacing, d.FirstGateM, d.FixedAngle, d.Lat, d.Lon, d.VCP, scanTime}
	if got != want {
		t.Errorf("metadata = %+v, want %+v", got, want)
	}

	dir := filepath.Join(referenceDir, id)
	ref := readGz(t, filepath.Join(dir, "ref.f32.gz"))
	az, err := os.ReadFile(filepath.Join(dir, "az.f64"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ref) != 4*d.NRays*d.NGates || len(az) != 8*d.NRays {
		t.Fatalf("reference sizes: ref %d az %d", len(ref), len(az))
	}
	for i, r := range p.Radials {
		if len(r.Values) != d.NGates {
			t.Errorf("radial %d has %d gates", i, len(r.Values))
			return
		}
		if got, want := math.Float64bits(r.Start), binary.LittleEndian.Uint64(az[i*8:]); got != want {
			t.Errorf("radial %d start %v, want %v", i, r.Start, math.Float64frombits(want))
			return
		}
		for j, v := range r.Values {
			want := binary.LittleEndian.Uint32(ref[(i*d.NGates+j)*4:])
			if math.Float32bits(v) != want {
				t.Errorf("value [%d][%d] = %v (%#x), want %#x", i, j, v, math.Float32bits(v), want)
				return
			}
		}
	}
}

func TestDecodeN0BMatchesPyART(t *testing.T) {
	checkAgainstReference(t, "smoke_l3.nids", "tlx-n0b", 250)
}

// BenchmarkDecodeTLX is the Level III decode of the TLX N0B fixture (design
// §11.5); task perf:check gates it against the committed baseline.
func BenchmarkDecodeTLX(b *testing.B) {
	raw := readFixture(b, "smoke_l3.nids")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Decode(b.Context(), raw); err != nil {
			b.Fatal(err)
		}
	}
}

func TestDecodeN0QMatchesPyART(t *testing.T) {
	checkAgainstReference(t, "n0q_2022.nids", "n0q-2022", 1000)
}

// withCode rewrites the message-header and product-description product codes.
func withCode(t *testing.T, raw []byte, code int16) []byte {
	t.Helper()
	i := bytes.Index(raw, []byte("\r\r\n"))
	i = i + 3 + bytes.Index(raw[i+3:], []byte("\r\r\n")) + 3
	out := bytes.Clone(raw)
	binary.BigEndian.PutUint16(out[i:], uint16(code))
	binary.BigEndian.PutUint16(out[i+18+2+8+2+4:], uint16(code)) // PDB product code
	return out
}

func requireDecodeFailed(t *testing.T, err error) *scan.Error {
	t.Helper()
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.DecodeFailed {
		t.Fatalf("err = %v, want scan.Error decode_failed", err)
	}
	return se
}

func TestUnsupportedProductCode(t *testing.T) {
	_, err := Decode(t.Context(), withCode(t, readFixture(t, "smoke_l3.nids"), 19))
	se := requireDecodeFailed(t, err)
	if se.Detail != "unsupported product" {
		t.Errorf("detail = %q", se.Detail)
	}
}

func TestTruncatedInputs(t *testing.T) {
	raw := readFixture(t, "smoke_l3.nids")
	for _, n := range []int{0, 1, 29, 30, 60, 100, 147, 148, 149, 200, 1000, len(raw) / 2, len(raw) - 1} {
		_, err := Decode(t.Context(), raw[:n])
		requireDecodeFailed(t, err)
	}
}

func TestContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Decode(ctx, readFixture(t, "smoke_l3.nids")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestHostileLengths flips every header byte and plants oversized counts; the
// decoder must return (never panic) and never allocate from an input length.
func TestHostileLengths(t *testing.T) {
	raw := readFixture(t, "n0q_2022.nids")
	for i := range 200 {
		c := bytes.Clone(raw)
		c[i] ^= 0xFF
		_, _ = Decode(t.Context(), c)
	}
	// Halfwords 52-53 claim a 4 GiB uncompressed size.
	i := bytes.Index(raw, []byte("\r\r\n"))
	i = i + 3 + bytes.Index(raw[i+3:], []byte("\r\r\n")) + 3
	c := bytes.Clone(raw)
	binary.BigEndian.PutUint32(c[i+18+84:], 0xFFFFFFFF)
	requireDecodeFailed(t, func() error { _, err := Decode(t.Context(), c); return err }())
}

func FuzzDecode(f *testing.F) {
	f.Add(readFixture(f, "n0q_2022.nids"))
	f.Add(readFixture(f, "smoke_l3.nids")[:4000])
	f.Add(uncompressed(f, readFixture(f, "n0q_2022.nids")))
	for _, name := range []string{"hgx_n0g.nids", "hgx_n0c.nids", "hgx_n0x.nids"} {
		f.Add(readFixture(f, name)[:4000])
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = Decode(t.Context(), b)
	})
}

// msgStart returns the offset of the message header (after the WMO and AWIPS
// lines).
func msgStart(raw []byte) int {
	i := bytes.Index(raw, []byte("\r\r\n"))
	return i + 3 + bytes.Index(raw[i+3:], []byte("\r\r\n")) + 3
}

// uncompressed rebuilds a fixture with its symbology block expanded: headers,
// then the bzip2 output, message length fixed and the compression flag cleared.
func uncompressed(tb testing.TB, raw []byte) []byte {
	tb.Helper()
	m := msgStart(raw)
	length := int(binary.BigEndian.Uint32(raw[m+8:]))
	body, err := io.ReadAll(bzip2.NewReader(bytes.NewReader(raw[m+headersLen : m+length])))
	if err != nil {
		tb.Fatal(err)
	}
	out := append(bytes.Clone(raw[:m+headersLen]), body...)
	binary.BigEndian.PutUint32(out[m+8:], uint32(headersLen+len(body)))
	binary.BigEndian.PutUint16(out[m+msgHeaderLen+82:], 0) // halfword 51: no compression
	binary.BigEndian.PutUint32(out[m+msgHeaderLen+84:], 0) // halfwords 52-53
	return out
}

func TestDecodeUncompressedMatchesCompressed(t *testing.T) {
	raw := readFixture(t, "n0q_2022.nids")
	want, err := Decode(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(t.Context(), uncompressed(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Radials) != len(want.Radials) || got.NGates != want.NGates {
		t.Fatalf("uncompressed decode differs: %d x %d vs %d x %d",
			len(got.Radials), got.NGates, len(want.Radials), want.NGates)
	}
}

// TestHostileSymbologyLengths plants every symbology block length around the
// minimum, and layer lengths, in an uncompressed product.
func TestHostileSymbologyLengths(t *testing.T) {
	base := uncompressed(t, readFixture(t, "n0q_2022.nids"))
	sym := msgStart(base) + headersLen
	for blen := range uint32(40) {
		c := bytes.Clone(base)
		binary.BigEndian.PutUint32(c[sym+4:], blen)
		_, err := Decode(t.Context(), c)
		requireDecodeFailed(t, err)
	}
	for _, llen := range []uint32{0, 1, 2, 7, 8, 13, 14, 0x7FFFFFFF, 0xFFFFFFFF} {
		c := bytes.Clone(base)
		binary.BigEndian.PutUint32(c[sym+12:], llen)
		_, _ = Decode(t.Context(), c) // must return, whatever the verdict
	}
}
