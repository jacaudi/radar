package level3

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

const fixturesDir = "../../../testdata/fixtures"

var tlx = sites.Site{Code: "TLX", ICAO: "KTLX", Lat: 35.333, Lon: -97.278}

// testNow is 00:10 UTC, so "yesterday" is a different calendar day.
var testNow = time.Date(2026, 11, 30, 0, 10, 0, 0, time.UTC)

type fakeBucket struct {
	mu      sync.Mutex
	objects map[string][]byte
	mod     map[string]time.Time
	lists   []string // prefixes listed, in call order
	failErr error
}

func newBucket() *fakeBucket {
	return &fakeBucket{objects: map[string][]byte{}, mod: map[string]time.Time{}}
}

func (b *fakeBucket) put(key string, body []byte) {
	b.objects[key] = body
	b.mod[key] = testNow.Add(-time.Hour)
}

func (b *fakeBucket) List(_ context.Context, prefix, delimiter string) ([]s3.Object, []string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lists = append(b.lists, prefix)
	if b.failErr != nil {
		return nil, nil, b.failErr
	}
	if delimiter != "" {
		return nil, nil, errors.New("unexpected delimiter")
	}
	var out []s3.Object
	for k := range b.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, s3.Object{Key: k, LastModified: b.mod[k], Size: int64(len(b.objects[k]))})
		}
	}
	return out, nil, nil
}

func (b *fakeBucket) Get(_ context.Context, key string) ([]byte, error) {
	data, ok := b.objects[key]
	if !ok {
		return nil, &scan.Error{Code: scan.Internal, Detail: "object download failed"}
	}
	return data, nil
}

func newTestSource() (*Source, *fakeBucket) {
	b := newBucket()
	s := newSource(b)
	s.now = func() time.Time { return testNow }
	return s, b
}

// key names a TLX object at the given time of today's (testNow's) date.
func key(product string, at time.Time) string {
	return "TLX_" + product + "_" + at.Format("2006_01_02_15_04_05")
}

func today(h, m int) time.Time {
	return time.Date(2026, 11, 30, h, m, 0, 0, time.UTC)
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(fixturesDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wantCode(t *testing.T, err error, code scan.ErrorCode) *scan.Error {
	t.Helper()
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
	return se
}

func TestSourceIdentity(t *testing.T) {
	s := New(nil)
	if s.Name() != "l3" || s.DefaultProduct() != "N0B" || !slices.Equal(s.Products()[:2], []string{"N0B", "N0Q"}) {
		t.Errorf("Name %q, Products %v, DefaultProduct %q", s.Name(), s.Products(), s.DefaultProduct())
	}
}

func TestLatestReturnsNilWhenBucketIsEmpty(t *testing.T) {
	// test_latest_returns_none_when_bucket_is_empty
	s, _ := newTestSource()
	ref, err := s.Latest(t.Context(), tlx, "N0B")
	if err != nil || ref != nil {
		t.Errorf("Latest = %v, %v, want nil, nil", ref, err)
	}
}

func TestLatestPicksTheNewestKeyForToday(t *testing.T) {
	// test_latest_picks_the_newest_key_for_today
	s, b := newTestSource()
	older, newer := key("N0B", today(0, 1)), key("N0B", today(0, 6))
	b.put(older, []byte("x"))
	b.put(newer, []byte("x"))
	ref, err := s.Latest(t.Context(), tlx, "N0B")
	if err != nil || ref == nil {
		t.Fatalf("Latest = %v, %v", ref, err)
	}
	if !slices.Equal(ref.Locator, []string{newer}) || ref.Identity != newer {
		t.Errorf("Locator %v, Identity %q, want %q", ref.Locator, ref.Identity, newer)
	}
	type shape struct {
		source, product, requested, fallback string
		complete                             bool
		site                                 sites.Site
	}
	got := shape{ref.Source, ref.Product, ref.RequestedProduct, ref.Fallback, ref.Complete, ref.Site}
	if want := (shape{"l3", "N0B", "N0B", "", true, tlx}); got != want {
		t.Errorf("ref = %+v, want %+v", got, want)
	}
	if want := today(0, 6); !ref.ScanTime.Equal(want) || ref.ScanTime.Location() != time.UTC {
		t.Errorf("ScanTime = %v, want %v", ref.ScanTime, want)
	}
	if !ref.UploadedAt.Equal(b.mod[newer]) {
		t.Errorf("UploadedAt = %v, want %v", ref.UploadedAt, b.mod[newer])
	}
}

func TestLatestFallsBackToYesterdayAcrossTheUTCBoundary(t *testing.T) {
	// test_latest_falls_back_to_yesterday_across_the_utc_boundary
	s, b := newTestSource()
	k := key("N0B", time.Date(2026, 11, 29, 23, 58, 0, 0, time.UTC))
	b.put(k, []byte("x"))
	ref, err := s.Latest(t.Context(), tlx, "N0B")
	if err != nil || ref == nil || !slices.Equal(ref.Locator, []string{k}) {
		t.Fatalf("Latest = %+v, %v", ref, err)
	}
}

func TestListsYesterdayThenToday(t *testing.T) {
	s, b := newTestSource()
	if _, err := s.Latest(t.Context(), tlx, "N0Q"); err != nil {
		t.Fatal(err)
	}
	want := []string{"TLX_N0Q_2026_11_29", "TLX_N0Q_2026_11_30"}
	if !slices.Equal(b.lists, want) {
		t.Errorf("LISTs = %v, want %v", b.lists, want)
	}
}

func TestNoFallbackToN0Q(t *testing.T) {
	// Owner decision: the Python N0B -> N0Q fallback is not ported.
	s, b := newTestSource()
	b.put(key("N0Q", today(0, 2)), []byte("x"))
	ref, err := s.Latest(t.Context(), tlx, "N0B")
	if err != nil || ref != nil {
		t.Errorf("Latest = %+v, %v, want nil, nil", ref, err)
	}
	if len(b.lists) != 2 || !strings.HasPrefix(b.lists[0], "TLX_N0B_") || !strings.HasPrefix(b.lists[1], "TLX_N0B_") {
		t.Errorf("LISTs = %v, want exactly two N0B prefixes", b.lists)
	}
}

func TestN0QNeverFallsBackFurther(t *testing.T) {
	// test_n0q_never_falls_back_further: an N0B object exists and is ignored.
	s, b := newTestSource()
	b.put(key("N0B", today(0, 2)), []byte("x"))
	ref, err := s.Latest(t.Context(), tlx, "N0Q")
	if err != nil || ref != nil {
		t.Errorf("Latest = %+v, %v, want nil, nil", ref, err)
	}
}

func TestUnsupportedProductMakesNoS3Call(t *testing.T) {
	// test_unsupported_product_raises
	s, b := newTestSource()
	_, errLatest := s.Latest(t.Context(), tlx, "NOPE")
	_, errHistory := s.History(t.Context(), tlx, "NOPE", 3)
	for name, err := range map[string]error{"Latest": errLatest, "History": errHistory} {
		se := wantCode(t, err, scan.Unsupported)
		if se.Detail != `product "NOPE" is not a Level III product` {
			t.Errorf("%s detail = %q", name, se.Detail)
		}
	}
	if len(b.lists) != 0 {
		t.Errorf("%d LISTs, want none", len(b.lists))
	}
}

func TestHistoryLimitBelowOneIsUnsupported(t *testing.T) {
	s, b := newTestSource()
	_, err := s.History(t.Context(), tlx, "N0B", 0)
	if se := wantCode(t, err, scan.Unsupported); se.Detail != "limit must be >= 1, got 0" {
		t.Errorf("detail = %q", se.Detail)
	}
	if len(b.lists) != 0 {
		t.Errorf("%d LISTs, want none", len(b.lists))
	}
}

func minutes(refs []scan.Ref) []int {
	out := make([]int, len(refs))
	for i := range refs {
		out[i] = refs[i].ScanTime.Minute()
	}
	return out
}

func TestHistoryIsEmptyWhenNothingIsStored(t *testing.T) {
	// test_l3_history_is_empty_when_nothing_is_stored
	s, _ := newTestSource()
	refs, err := s.History(t.Context(), tlx, "N0B", 5)
	if err != nil || len(refs) != 0 {
		t.Errorf("History = %v, %v", refs, err)
	}
}

func TestHistoryReturnsOldestFirst(t *testing.T) {
	// test_l3_history_returns_oldest_first
	s, b := newTestSource()
	for _, m := range []int{30, 10, 20} {
		b.put(key("N0B", today(3, m)), []byte("x"))
	}
	refs, err := s.History(t.Context(), tlx, "N0B", 5)
	if err != nil || !slices.Equal(minutes(refs), []int{10, 20, 30}) {
		t.Errorf("minutes = %v, %v", minutes(refs), err)
	}
}

func TestHistoryHonoursTheLimitKeepingTheNewest(t *testing.T) {
	// test_l3_history_honours_the_limit_keeping_the_newest
	s, b := newTestSource()
	for _, m := range []int{10, 20, 30, 40} {
		b.put(key("N0B", today(3, m)), []byte("x"))
	}
	refs, err := s.History(t.Context(), tlx, "N0B", 2)
	if err != nil || !slices.Equal(minutes(refs), []int{30, 40}) {
		t.Errorf("minutes = %v, %v", minutes(refs), err)
	}
}

func TestHistoryRanksAcrossTheDayBoundary(t *testing.T) {
	s, b := newTestSource()
	b.put(key("N0B", time.Date(2026, 11, 29, 23, 55, 0, 0, time.UTC)), []byte("x"))
	b.put(key("N0B", today(0, 5)), []byte("x"))
	refs, err := s.History(t.Context(), tlx, "N0B", 5)
	if err != nil || len(refs) != 2 || refs[0].ScanTime.Day() != 29 || refs[1].ScanTime.Day() != 30 {
		t.Errorf("History = %+v, %v", refs, err)
	}
}

func TestLatestAgreesWithTheLastOfHistory(t *testing.T) {
	// test_l3_latest_agrees_with_the_last_of_history
	s, b := newTestSource()
	for _, m := range []int{10, 20, 30} {
		b.put(key("N0B", today(3, m)), []byte("x"))
	}
	latest, err := s.Latest(t.Context(), tlx, "N0B")
	if err != nil {
		t.Fatal(err)
	}
	hist, err := s.History(t.Context(), tlx, "N0B", 3)
	if err != nil || latest == nil || len(hist) != 3 {
		t.Fatalf("Latest = %+v, History = %+v, %v", latest, hist, err)
	}
	if latest.Identity != hist[2].Identity || !latest.ScanTime.Equal(hist[2].ScanTime) {
		t.Errorf("Latest %q, last of History %q", latest.Identity, hist[2].Identity)
	}
}

func TestScanTimeFallsBackToLastModified(t *testing.T) {
	s, b := newTestSource()
	b.put("TLX_N0B_2026_11_30_garbage", []byte("x"))
	ref, err := s.Latest(t.Context(), tlx, "N0B")
	if err != nil || ref == nil || !ref.ScanTime.Equal(b.mod["TLX_N0B_2026_11_30_garbage"]) {
		t.Errorf("Latest = %+v, %v", ref, err)
	}
}

func TestS3FailureIsInternalWithoutLeakingTheLocation(t *testing.T) {
	// test_s3_failure_becomes_internal_without_leaking_the_bucket: the S3
	// client already sanitizes; the source passes the error through unchanged.
	s, b := newTestSource()
	b.failErr = &scan.Error{Code: scan.Internal, Detail: "object listing failed", Err: errors.New("AccessDenied")}
	_, err := s.Latest(t.Context(), tlx, "N0B")
	se := wantCode(t, err, scan.Internal)
	if strings.Contains(se.Detail, "TLX") || strings.Contains(se.Detail, "nexrad") {
		t.Errorf("detail leaks: %q", se.Detail)
	}
	if len(b.lists) != 1 {
		t.Errorf("%d LISTs after a failure, want 1", len(b.lists))
	}
}

func TestDownloadReturnsTheObjectBytes(t *testing.T) {
	// test_download_returns_the_object_bytes
	s, b := newTestSource()
	fx := fixture(t, "smoke_l3.nids")
	b.put(key("N0B", today(0, 3)), fx)
	ref, err := s.Latest(t.Context(), tlx, "N0B")
	if err != nil || ref == nil {
		t.Fatal(ref, err)
	}
	got, err := s.Download(t.Context(), *ref)
	if err != nil || !slices.Equal(got, fx) {
		t.Errorf("Download = %d bytes, %v", len(got), err)
	}
}

func TestDownloadFailureIsInternal(t *testing.T) {
	s, _ := newTestSource()
	_, err := s.Download(t.Context(), scan.Ref{Locator: []string{"TLX_N0B_missing"}})
	wantCode(t, err, scan.Internal)
}

func TestDecodeFillsScan(t *testing.T) {
	// test_decode_the_committed_fixture
	s, b := newTestSource()
	fx := fixture(t, "smoke_l3.nids")
	b.put(key("N0B", today(0, 4)), fx)
	ref, err := s.Latest(t.Context(), tlx, "N0B")
	if err != nil || ref == nil {
		t.Fatal(ref, err)
	}
	d, err := s.Decode(t.Context(), fx, *ref)
	if err != nil {
		t.Fatal(err)
	}
	if d.Site != tlx || d.Source != "l3" || d.Product != "N0B" || d.RequestedProduct != "N0B" || !d.Complete || d.VCP != 35 {
		t.Errorf("scan = %+v", d)
	}
	if d.ScanTime.IsZero() || d.ScanTime.Location() != time.UTC || d.ElevationDeg < 0 || !d.UploadedAt.Equal(ref.UploadedAt) {
		t.Errorf("ScanTime %v, ElevationDeg %v, UploadedAt %v", d.ScanTime, d.ElevationDeg, d.UploadedAt)
	}
	if d.GateSpacingM != 250 || d.NGates <= 0 || d.NRays() == 0 {
		t.Errorf("spacing %v gates %d rays %d", d.GateSpacingM, d.NGates, d.NRays())
	}
	if len(d.REF) != d.NRays()*d.NGates || len(d.Elevation) != d.NRays() || d.RHO != nil {
		t.Errorf("REF %d, Elevation %d, RHO %v", len(d.REF), len(d.Elevation), d.RHO != nil)
	}
	if i := slices.IndexFunc(d.Elevation, func(e float64) bool { return e != d.ElevationDeg }); i >= 0 {
		t.Errorf("Elevation[%d] = %v, want %v", i, d.Elevation[i], d.ElevationDeg)
	}
	finite := 0
	for _, v := range d.REF {
		if !math.IsNaN(float64(v)) {
			finite++
		}
	}
	if finite == 0 {
		t.Error("REF has no finite gate")
	}
}

func TestDecodeFillsScanN0Q(t *testing.T) {
	s, _ := newTestSource()
	fx := fixture(t, "n0q_2022.nids")
	ref := scan.Ref{Site: tlx, Product: "N0Q", RequestedProduct: "N0Q", Complete: true}
	d, err := s.Decode(t.Context(), fx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if d.GateSpacingM != 1000 || d.Product != "N0Q" || d.NGates <= 0 || len(d.REF) != d.NRays()*d.NGates {
		t.Errorf("spacing %v product %q gates %d", d.GateSpacingM, d.Product, d.NGates)
	}
}

func TestDecodeAzimuthIsRadialStart(t *testing.T) {
	// Py-ART's Level III get_azimuth returns the radials' starting angles.
	s, _ := newTestSource()
	d, err := s.Decode(t.Context(), fixture(t, "smoke_l3.nids"), scan.Ref{Site: tlx, Product: "N0B"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Azimuth[0] < 0 || d.Azimuth[0] >= 360 || d.Azimuth[0] == d.Azimuth[1] {
		t.Errorf("Azimuth[0:2] = %v", d.Azimuth[:2])
	}
}

func nov30(h, m, sec int) time.Time {
	return time.Date(2026, 11, 30, h, m, sec, 0, time.UTC)
}

func identity(ref *scan.Ref) string {
	if ref == nil {
		return "<nil>"
	}
	return ref.Identity
}

// sameRef compares every field of two refs.
func sameRef(a, b scan.Ref) bool {
	return a.Source == b.Source && a.Site == b.Site && a.Product == b.Product &&
		a.RequestedProduct == b.RequestedProduct && a.Identity == b.Identity &&
		a.ScanTime.Equal(b.ScanTime) && a.UploadedAt.Equal(b.UploadedAt) &&
		a.Complete == b.Complete && slices.Equal(a.Locator, b.Locator) &&
		a.Fallback == b.Fallback && a.Archive == b.Archive
}

func TestNewestInPicksNewestAtOrBefore(t *testing.T) {
	s, b := newTestSource()
	const (
		k1708 = "TLX_N0B_2026_11_30_16_17_08"
		k2417 = "TLX_N0B_2026_11_30_16_24_17"
	)
	b.put(k1708, []byte("x"))
	b.put(k2417, []byte("x"))
	ref, err := s.NewestIn(t.Context(), tlx, "N0B", nov30(16, 0, 0), nov30(16, 20, 0))
	if err != nil || ref == nil || ref.Identity != k1708 {
		t.Fatalf("NewestIn = %+v, %v, want %s", ref, err, k1708)
	}
	s.now = func() time.Time { return nov30(23, 0, 0) }
	hist, err := s.History(t.Context(), tlx, "N0B", 2)
	if err != nil || len(hist) != 2 || hist[0].Identity != k1708 {
		t.Fatalf("History = %+v, %v", hist, err)
	}
	if !sameRef(*ref, hist[0]) {
		t.Errorf("NewestIn ref = %+v, History ref = %+v", *ref, hist[0])
	}
}

// TestNewestInSuperseded pins issue #51: a ref is Superseded when the
// listing it came from holds a later product of the site.
func TestNewestInSuperseded(t *testing.T) {
	s, b := newTestSource()
	b.put("TLX_N0B_2026_11_30_16_17_08", []byte("x"))
	b.put("TLX_N0B_2026_11_30_16_24_17", []byte("x"))
	for _, tc := range []struct {
		to   time.Time
		want bool
	}{
		{nov30(16, 20, 0), true},
		{nov30(16, 24, 17), false},
	} {
		ref, err := s.NewestIn(t.Context(), tlx, "N0B", nov30(16, 0, 0), tc.to)
		if err != nil || ref == nil || ref.Superseded != tc.want {
			t.Errorf("to %v: ref = %+v, %v, want Superseded %v", tc.to, ref, err, tc.want)
		}
	}
}

func TestNewestInBoundsInclusive(t *testing.T) {
	const k = "TLX_N0B_2026_11_30_16_17_08"
	for _, tc := range []struct {
		name     string
		from, to time.Time
		want     string
	}{
		{"to equals the key", nov30(16, 0, 0), nov30(16, 17, 8), k},
		{"to one second before", nov30(16, 0, 0), nov30(16, 17, 7), "<nil>"},
		{"from equals the key", nov30(16, 17, 8), nov30(16, 20, 0), k},
		{"from one second after", nov30(16, 17, 9), nov30(16, 20, 0), "<nil>"},
	} {
		s, b := newTestSource()
		b.put(k, []byte("x"))
		ref, err := s.NewestIn(t.Context(), tlx, "N0B", tc.from, tc.to)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := identity(ref); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestNewestInFromAfterTo(t *testing.T) {
	s, b := newTestSource()
	b.put("TLX_N0B_2026_11_30_16_17_08", []byte("x"))
	ref, err := s.NewestIn(t.Context(), tlx, "N0B", nov30(16, 20, 0), nov30(16, 0, 0))
	if ref != nil || err != nil || len(b.lists) != 0 {
		t.Fatalf("ref, err, lists = %+v, %v, %v; want nil, nil, none", ref, err, b.lists)
	}
}

func TestNewestInCrossesMidnight(t *testing.T) {
	s, b := newTestSource()
	const k = "TLX_N0B_2026_11_29_23_58_00"
	b.put(k, []byte("x"))
	ref, err := s.NewestIn(t.Context(), tlx, "N0B", time.Date(2026, 11, 29, 23, 45, 0, 0, time.UTC), nov30(0, 5, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got := identity(ref); got != k {
		t.Errorf("got %s, want %s", got, k)
	}
	if want := []string{"TLX_N0B_2026_11_29", "TLX_N0B_2026_11_30"}; !slices.Equal(b.lists, want) {
		t.Errorf("lists %v, want %v", b.lists, want)
	}
}

func TestNewestInUnknownProduct(t *testing.T) {
	s, b := newTestSource()
	_, err := s.NewestIn(t.Context(), tlx, "base_reflectivity", nov30(16, 0, 0), nov30(16, 20, 0))
	wantCode(t, err, scan.Unsupported)
	if len(b.lists) != 0 {
		t.Errorf("lists %v, want no List call", b.lists)
	}
}

func TestDecodeRejectsGarbage(t *testing.T) {
	// test_decode_rejects_garbage
	s, _ := newTestSource()
	_, err := s.Decode(t.Context(), []byte("not a nids file"), scan.Ref{Site: tlx, Product: "N0B"})
	wantCode(t, err, scan.DecodeFailed)
}

// The catalogue lists each product's tilts in order, tilt 1 first (issue
// #47): reflectivity's six are one product code (153) at rising angles. A
// product with no row has one tilt, itself; an unknown product has none.
func TestTiltsCatalogue(t *testing.T) {
	s := New(nil)
	for product, want := range map[string][]string{
		"N0B":   {"N0B", "NAB", "N1B", "NBB", "N2B", "N3B"},
		"N0Q":   {"N0Q"},
		"bogus": nil,
	} {
		if got := s.Tilts(product); !slices.Equal(got, want) {
			t.Errorf("Tilts(%q) = %v, want %v", product, got, want)
		}
	}
}

// A tilt key is listed under its own prefix and served as its own product.
func TestLatestServesATiltKey(t *testing.T) {
	s, b := newTestSource()
	k := key("N1B", today(0, 6))
	b.put(k, []byte("x"))
	b.put(key("N0B", today(0, 9)), []byte("x"))
	ref, err := s.Latest(t.Context(), tlx, "N1B")
	if err != nil || ref == nil {
		t.Fatalf("Latest = %v, %v", ref, err)
	}
	if ref.Identity != k || ref.Product != "N1B" {
		t.Errorf("ref %q product %q, want %q N1B", ref.Identity, ref.Product, k)
	}
}

// A real N1B product decodes at its own angle, as tilt 3.
func TestDecodeN1BAtItsOwnAngle(t *testing.T) {
	s, _ := newTestSource()
	ref := scan.Ref{Site: tlx, Product: "N1B", RequestedProduct: "N1B", Complete: true}
	d, err := s.Decode(t.Context(), fixture(t, "n1b_tlx.nids"), ref)
	if err != nil {
		t.Fatal(err)
	}
	if d.Tilt != 3 || d.ElevationDeg != 1.3 || d.NRays() == 0 {
		t.Errorf("tilt %d at %v° with %d rays, want tilt 3 at 1.3°", d.Tilt, d.ElevationDeg, d.NRays())
	}
}

// The tilt is the served product's slot in the catalogue, whatever the ref
// asked for (review finding 2): N1B is tilt 3, N0B and N0Q tilt 1.
func TestDecodeTiltIsTheProductsSlot(t *testing.T) {
	s, _ := newTestSource()
	for product, want := range map[string]int{"N1B": 3, "N0B": 1} {
		ref := scan.Ref{Site: tlx, Product: product, RequestedProduct: product, Complete: true, Tilt: 5}
		fx := map[string]string{"N1B": "n1b_tlx.nids", "N0B": "smoke_l3.nids"}[product]
		d, err := s.Decode(t.Context(), fixture(t, fx), ref)
		if err != nil {
			t.Fatalf("%s: %v", product, err)
		}
		if d.Tilt != want {
			t.Errorf("%s: tilt %d, want %d", product, d.Tilt, want)
		}
	}
}
