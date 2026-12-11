package level2

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/nexrad/archive2"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

var archiveSite = sites.Site{Code: "ATX", ICAO: "KATX"}

// fakeArchive is the archive bucket: List returns every key with the prefix,
// in key order, and records the prefixes listed; Get returns the body.
type fakeArchive struct {
	objects map[string]s3.Object
	bodies  map[string][]byte

	mu     sync.Mutex
	listed []string
	gets   atomic.Int64
}

func newFakeArchive(keys ...string) *fakeArchive {
	a := &fakeArchive{objects: map[string]s3.Object{}, bodies: map[string][]byte{}}
	for _, k := range keys {
		a.objects[k] = s3.Object{Key: k, LastModified: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Size: 1}
	}
	return a
}

func (a *fakeArchive) List(ctx context.Context, prefix, _ string) ([]s3.Object, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	a.mu.Lock()
	a.listed = append(a.listed, prefix)
	a.mu.Unlock()
	var out []s3.Object
	for k, o := range a.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(x, y s3.Object) int { return strings.Compare(x.Key, y.Key) })
	return out, nil, nil
}

func (a *fakeArchive) Get(_ context.Context, key string) ([]byte, error) {
	a.gets.Add(1)
	body, ok := a.bodies[key]
	if !ok {
		return nil, &scan.Error{Code: scan.Internal, Detail: "object download failed"}
	}
	return body, nil
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func archiveSource(a *fakeArchive) *Source {
	s := newSource(&fakeBucket{fakeLister: newRing().finish(false)})
	s.archive = a
	return s
}

var dayKeys = []string{
	"2026/11/30/KATX/KATX20261130_160959_V06",
	"2026/11/30/KATX/KATX20261130_161708_V06",
	"2026/11/30/KATX/KATX20261130_162417_V06",
	"2026/11/30/KATX/KATX20261130_161708_V06_MDM",
}

func newestInKeys(t *testing.T, keys []string, from, to time.Time) *scan.Ref {
	t.Helper()
	ref, err := archiveSource(newFakeArchive(keys...)).NewestIn(t.Context(), archiveSite, productL2, from, to)
	if err != nil {
		t.Fatalf("NewestIn: %v", err)
	}
	return ref
}

func newestIn(t *testing.T, from, to time.Time) *scan.Ref {
	t.Helper()
	return newestInKeys(t, dayKeys, from, to)
}

func locator(ref *scan.Ref) string {
	if ref == nil {
		return "<nil>"
	}
	return ref.Locator[0]
}

func TestNewestInPicksNewestAtOrBefore(t *testing.T) {
	ref := newestIn(t, at("2026-11-30T16:00:00Z"), at("2026-11-30T16:20:00Z"))
	want := "2026/11/30/KATX/KATX20261130_161708_V06"
	if ref == nil || ref.Locator[0] != want || ref.Identity != "20261130-161708" ||
		!ref.ScanTime.Equal(at("2026-11-30T16:17:08Z")) || !ref.Archive || ref.Complete || ref.Source != "l2" {
		t.Fatalf("ref = %+v, want %s", ref, want)
	}
	if ref.Product != productL2 || ref.RequestedProduct != productL2 || ref.Fallback != "" ||
		ref.Site != archiveSite || len(ref.Locator) != 1 ||
		!ref.UploadedAt.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("ref = %+v", ref)
	}
}

// TestNewestInSuperseded pins issue #51: a ref is Superseded when the
// listing it came from holds a later volume of the site, which only a stamp
// after to can be. _MDM metadata keys are not volumes.
func TestNewestInSuperseded(t *testing.T) {
	for _, tc := range []struct {
		keys []string
		to   string
		want bool
	}{
		{dayKeys, "2026-11-30T16:20:00Z", true},
		{dayKeys, "2026-11-30T16:24:17Z", false},
		{[]string{"2026/11/30/KATX/KATX20261130_161708_V06", "2026/11/30/KATX/KATX20261130_162417_V06_MDM"}, "2026-11-30T16:20:00Z", false},
	} {
		ref := newestInKeys(t, tc.keys, at("2026-11-30T16:00:00Z"), at(tc.to))
		if ref == nil || ref.Superseded != tc.want {
			t.Errorf("to %s, keys %v: ref = %+v, want Superseded %v", tc.to, tc.keys, ref, tc.want)
		}
	}
}

func TestNewestInBoundsInclusive(t *testing.T) {
	const (
		k0959 = "2026/11/30/KATX/KATX20261130_160959_V06"
		k1708 = "2026/11/30/KATX/KATX20261130_161708_V06"
	)
	for _, tc := range []struct {
		from, to, want string
	}{
		{"2026-11-30T16:00:00Z", "2026-11-30T16:17:08Z", k1708},
		{"2026-11-30T16:00:00Z", "2026-11-30T16:17:07Z", k0959},
		{"2026-11-30T16:17:08Z", "2026-11-30T16:20:00Z", k1708},
		{"2026-11-30T16:17:09Z", "2026-11-30T16:20:00Z", "<nil>"},
	} {
		if got := locator(newestIn(t, at(tc.from), at(tc.to))); got != tc.want {
			t.Errorf("[%s, %s] = %s, want %s", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestNewestInFromAfterTo(t *testing.T) {
	a := newFakeArchive(dayKeys...)
	ref, err := archiveSource(a).NewestIn(t.Context(), archiveSite, productL2, at("2026-11-30T16:20:00Z"), at("2026-11-30T16:00:00Z"))
	if ref != nil || err != nil || len(a.listed) != 0 {
		t.Fatalf("ref, err, listed = %+v, %v, %v; want nil, nil, none", ref, err, a.listed)
	}
}

func TestNewestInCrossesMidnight(t *testing.T) {
	const key = "2026/11/29/KATX/KATX20261129_235800_V06"
	a := newFakeArchive(key)
	ref, err := archiveSource(a).NewestIn(t.Context(), archiveSite, productL2, at("2026-11-29T23:45:00Z"), at("2026-11-30T00:05:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	if got := locator(ref); got != key {
		t.Errorf("got %s, want %s", got, key)
	}
	if want := []string{"2026/11/29/KATX/", "2026/11/30/KATX/"}; !slices.Equal(a.listed, want) {
		t.Errorf("listed %v, want %v", a.listed, want)
	}
}

func TestNewestInUsesUTCDays(t *testing.T) {
	pst := time.FixedZone("PST", -8*3600)
	a := newFakeArchive()
	tm := time.Date(2026, 11, 30, 20, 0, 0, 0, pst)
	if _, err := archiveSource(a).NewestIn(t.Context(), archiveSite, productL2, tm.Add(-20*time.Minute), tm); err != nil {
		t.Fatal(err)
	}
	if want := []string{"2026/12/01/KATX/"}; !slices.Equal(a.listed, want) {
		t.Errorf("listed %v, want %v", a.listed, want)
	}
}

func TestArchiveKeyRules(t *testing.T) {
	const d = "2026/11/30/KATX/"
	from, to := at("2026-11-30T16:00:00Z"), at("2026-11-30T16:20:00Z")
	for _, tc := range []struct {
		name string
		keys []string
		want string
	}{
		{"V06 beats gz and numbered", []string{d + "KATX20261130_161708_V06.gz", d + "KATX20261130_161708_V06.001", d + "KATX20261130_161708_V06"}, d + "KATX20261130_161708_V06"},
		{"V06 beats an earlier-sorting gz", []string{d + "KATX20261130_161708.gz", d + "KATX20261130_161708_V06"}, d + "KATX20261130_161708_V06"},
		{"gz alone", []string{d + "KATX20261130_161708_V06.gz"}, d + "KATX20261130_161708_V06.gz"},
		{"first in key order without _Vnn", []string{d + "KATX20261130_161708_V06.gz", d + "KATX20261130_161708.gz"}, d + "KATX20261130_161708.gz"},
		{"MDM alone", []string{d + "KATX20261130_161708_V06_MDM"}, "<nil>"},
		{"wrong ICAO", []string{d + "KTLX20261130_161708_V06"}, "<nil>"},
		{"bad stamp", []string{d + "KATX2026113x_161708_V06"}, "<nil>"},
		{"short name", []string{d + "KATX2026"}, "<nil>"},
		{"empty day", nil, "<nil>"},
	} {
		if got := locator(newestInKeys(t, tc.keys, from, to)); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func wantNotConfigured(t *testing.T, err error) {
	t.Helper()
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.Internal || se.Detail != "the Level II archive is not configured" {
		t.Fatalf("err = %v, want internal: the Level II archive is not configured", err)
	}
}

func TestNewestInWithoutArchive(t *testing.T) {
	s := newSource(&fakeBucket{fakeLister: newRing().finish(false)})
	ref, err := s.NewestIn(t.Context(), archiveSite, productL2, at("2026-11-30T16:00:00Z"), at("2026-11-30T16:20:00Z"))
	if ref != nil {
		t.Errorf("ref = %+v, want nil", ref)
	}
	wantNotConfigured(t, err)
}

func TestNewestInUnknownProduct(t *testing.T) {
	a := newFakeArchive(dayKeys...)
	_, err := archiveSource(a).NewestIn(t.Context(), archiveSite, "N0B", at("2026-11-30T16:00:00Z"), at("2026-11-30T16:20:00Z"))
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.Unsupported {
		t.Errorf("err = %v, want unsupported", err)
	}
	if len(a.listed) != 0 {
		t.Errorf("listed %v, want no List call", a.listed)
	}
}

func TestWithArchiveNilLeavesUnset(t *testing.T) {
	s := New(nil, WithArchive(nil))
	if s.archive != nil {
		t.Fatalf("archive = %#v, want nil interface", s.archive)
	}
	_, err := s.NewestIn(t.Context(), archiveSite, productL2, at("2026-11-30T16:00:00Z"), at("2026-11-30T16:20:00Z"))
	wantNotConfigured(t, err)
}

func TestDownloadArchiveRefReadsArchiveBucket(t *testing.T) {
	const key = "2026/11/30/KATX/KATX20261130_161708_V06"
	a := newFakeArchive(key)
	a.bodies[key] = []byte("volume")
	chunks := &fakeBucket{fakeLister: newRing().finish(false), objects: map[string][]byte{"KATX/1/c-001-S": []byte("chunk")}}
	s := newSource(chunks)
	s.archive = a

	got, err := s.Download(t.Context(), scan.Ref{Archive: true, Locator: []string{key}})
	if err != nil || string(got) != "volume" || a.gets.Load() != 1 || chunks.gets.Load() != 0 {
		t.Fatalf("archive ref: got %q, %v; archive gets %d, chunk gets %d", got, err, a.gets.Load(), chunks.gets.Load())
	}
	got, err = s.Download(t.Context(), scan.Ref{Locator: []string{"KATX/1/c-001-S"}})
	if err != nil || string(got) != "chunk" || a.gets.Load() != 1 || chunks.gets.Load() != 1 {
		t.Fatalf("chunk ref: got %q, %v; archive gets %d, chunk gets %d", got, err, a.gets.Load(), chunks.gets.Load())
	}
}

func TestDownloadArchiveRefRejectsBadRef(t *testing.T) {
	const key = "2026/11/30/KATX/KATX20261130_161708_V06"
	configured := archiveSource(newFakeArchive(key))
	unset := newSource(&fakeBucket{fakeLister: newRing().finish(false)})
	for name, tc := range map[string]struct {
		s   *Source
		loc []string
	}{
		"no archive":   {unset, []string{key}},
		"no locator":   {configured, nil},
		"two locators": {configured, []string{key, key}},
	} {
		_, err := tc.s.Download(t.Context(), scan.Ref{Archive: true, Locator: tc.loc})
		var se *scan.Error
		if !errors.As(err, &se) || se.Code != scan.Internal || se.Detail != "object download failed" {
			t.Errorf("%s: err = %v, want internal: object download failed", name, err)
		}
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixturesDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDecodeArchiveRefSetsCompleteFromFile(t *testing.T) {
	s := newSource(&fakeBucket{fakeLister: newRing().finish(false)})
	for _, tc := range []struct {
		file              string
		archive, complete bool
		want              bool
	}{
		{"KATX_test.ar2v.gz", true, false, true},
		{"smoke_l2.bin", true, false, false},
		{"smoke_l2.bin", false, true, true},
	} {
		ref := testRef()
		ref.Archive, ref.Complete = tc.archive, tc.complete
		d, err := s.Decode(t.Context(), readFixture(t, tc.file), ref)
		if err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		if d.Complete != tc.want {
			t.Errorf("%s archive=%v: Complete = %v, want %v", tc.file, tc.archive, d.Complete, tc.want)
		}
	}
}

func TestDecodeArchiveRefCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ref := testRef()
	ref.Archive = true
	_, err := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(ctx, readFixture(t, "KATX_test.ar2v.gz"), ref)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// laterCancel is a context that reports itself cancelled from its after+1th
// Err call on, so a test can cancel between two steps that poll it.
type laterCancel struct {
	context.Context //nolint:containedctx // it is a context, wrapping its parent

	after int64
	calls atomic.Int64
}

func (c *laterCancel) Err() error {
	if c.calls.Add(1) > c.after {
		return context.Canceled
	}
	return nil
}

// TestDecodeArchiveRefCanceledInEndsVolume cancels once the sweep is decoded,
// while the end-of-volume check runs: the context error comes back, wrapped,
// and no incomplete scan does.
func TestDecodeArchiveRefCanceledInEndsVolume(t *testing.T) {
	raw := readFixture(t, "KATX_test.ar2v.gz")
	count := &laterCancel{Context: t.Context(), after: 1 << 62}
	if _, err := archive2.DecodeLowest(count, raw); err != nil {
		t.Fatal(err)
	}
	ref := testRef()
	ref.Archive = true
	ctx := &laterCancel{Context: t.Context(), after: count.calls.Load()}
	got, err := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(ctx, raw, ref)
	if got != nil || !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "ends volume: ") {
		t.Errorf("Decode = %v, %v; want nil and context.Canceled wrapped as ends volume", got, err)
	}
}
