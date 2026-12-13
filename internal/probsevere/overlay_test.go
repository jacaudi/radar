package probsevere

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// fakeBucket holds objects by key and counts what is asked of it.
type fakeBucket struct {
	mu      sync.Mutex
	objects map[string][]byte
	gets    map[string]int
	sizes   map[string]int64 // listed sizes that differ from the body's
	lists   []string
	listErr error
	getErr  error
	gate    chan struct{} // when set, Get waits for it
}

func newBucket() *fakeBucket {
	return &fakeBucket{objects: map[string][]byte{}, gets: map[string]int{}, sizes: map[string]int64{}}
}

func (b *fakeBucket) List(_ context.Context, prefix, _ string) ([]s3.Object, []string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lists = append(b.lists, prefix)
	if b.listErr != nil {
		return nil, nil, b.listErr
	}
	var out []s3.Object
	for k := range b.objects {
		if strings.HasPrefix(k, prefix) {
			size := int64(len(b.objects[k]))
			if n, ok := b.sizes[k]; ok {
				size = n
			}
			out = append(out, s3.Object{Key: k, LastModified: time.Unix(0, 0), Size: size})
		}
	}
	slices.SortFunc(out, func(a, c s3.Object) int { return strings.Compare(a.Key, c.Key) })
	return out, nil, nil
}

func (b *fakeBucket) Get(ctx context.Context, key string) ([]byte, error) {
	if b.gate != nil {
		select {
		case <-b.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gets[key]++
	if b.getErr != nil {
		return nil, b.getErr
	}
	body, ok := b.objects[key]
	if !ok {
		return nil, &scan.Error{Code: scan.Internal, Detail: "no such key"}
	}
	return body, nil
}

// put adds a valid file of one 40% object at t and returns its key.
func (b *fakeBucket) put(t time.Time) string {
	k := Key(t)
	body := strings.Replace(doc(feature(`"PROB":"40"`, `"PROB":"5"`, `"PROB":"20"`, `"PROB":"30"`, `"ID":"7"`)),
		"20261212_071436 UTC", t.UTC().Format("20060102_150405")+" UTC", 1)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[k] = []byte(body)
	return k
}

func (b *fakeBucket) getsOf(k string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gets[k]
}

var (
	ilx  = sites.Site{Code: "ILX", ICAO: "KILX"}
	base = time.Date(2026, 6, 17, 22, 0, 40, 0, time.UTC)
)

func refAt(t time.Time) scan.Ref { return scan.Ref{Source: scan.SourceL2, Site: ilx, ScanTime: t} }

// TestKey: the bucket's layout, one prefix per UTC day.
func TestKey(t *testing.T) {
	if got := Key(time.Date(2026, 12, 12, 7, 14, 36, 0, time.UTC)); got != "ProbSevere/20261212/MRMS_PROBSEVERE_20261212_071436.json" {
		t.Errorf("Key = %q", got)
	}
}

// TestMatchNewestAtOrBeforeTheScan: the newest file timed at or before the
// scan start and at most Window earlier is matched; a later file never is.
func TestMatchNewestAtOrBeforeTheScan(t *testing.T) {
	b := newBucket()
	b.put(base.Add(-4 * time.Minute))
	want := b.put(base.Add(-2 * time.Minute))
	b.put(base.Add(time.Second)) // after the scan
	o := newOverlay(b)
	m, err := o.Match(t.Context(), refAt(base))
	if err != nil || m == nil {
		t.Fatalf("Match = %v, %v", m, err)
	}
	if m.Identity != want || !m.ScanTime.Equal(base.Add(-2*time.Minute)) || !slices.Equal(m.Locator, []string{want}) || m.Site != ilx {
		t.Errorf("matched %+v, want %s", m, want)
	}
	// A file timed exactly at the scan start is at or before it.
	exact := b.put(base)
	if m, _ := o.Match(t.Context(), refAt(base)); m == nil || m.Identity != exact {
		t.Errorf("matched %+v, want %s", m, exact)
	}
}

// TestMatchWindow: the window is 20 minutes, as the storm tracks' is (owner,
// 2026-12-12): a file 20 minutes and 1 second older than the scan, or none at
// all, matches nothing, which is no error; one exactly 20 minutes older does.
func TestMatchWindow(t *testing.T) {
	if Window != 20*time.Minute {
		t.Fatalf("Window = %v, want 20m", Window)
	}
	b := newBucket()
	b.put(base.Add(-20*time.Minute - time.Second))
	o := newOverlay(b)
	if m, err := o.Match(t.Context(), refAt(base)); m != nil || err != nil {
		t.Errorf("Match = %+v, %v; want nil, nil", m, err)
	}
	edge := b.put(base.Add(-20 * time.Minute))
	if m, _ := o.Match(t.Context(), refAt(base)); m == nil || m.Identity != edge {
		t.Errorf("Match = %+v, want %s", m, edge)
	}
}

// TestMatchDuringAFeedDelay: on 2026-06-25 at 22Z files reached the bucket
// up to 1144 s late, so the newest file listed for a live scan can be 15
// minutes older than it; the 20-minute window still draws it.
func TestMatchDuringAFeedDelay(t *testing.T) {
	b := newBucket()
	want := b.put(base.Add(-15 * time.Minute))
	if m, err := newOverlay(b).Match(t.Context(), refAt(base)); err != nil || m == nil || m.Identity != want {
		t.Errorf("Match = %+v, %v; want %s", m, err, want)
	}
}

// TestMatchAcrossHourAndDay: the window is listed one hour prefix at a time,
// so a scan just past midnight finds the previous day's last file, and no
// listing reads a whole day.
func TestMatchAcrossHourAndDay(t *testing.T) {
	b := newBucket()
	midnight := time.Date(2026, 6, 18, 0, 3, 0, 0, time.UTC)
	want := b.put(midnight.Add(-5 * time.Minute))
	o := newOverlay(b)
	m, err := o.Match(t.Context(), refAt(midnight))
	if err != nil || m == nil || m.Identity != want {
		t.Fatalf("Match = %+v, %v; want %s", m, err, want)
	}
	wantLists := []string{"ProbSevere/20260617/MRMS_PROBSEVERE_20260617_23", "ProbSevere/20260618/MRMS_PROBSEVERE_20260618_00"}
	if !slices.Equal(b.lists, wantLists) {
		t.Errorf("listed %q, want %q", b.lists, wantLists)
	}
}

// TestMatchIgnoresForeignKeys: a key that is not a ProbSevere file name is
// skipped, not misread.
func TestMatchIgnoresForeignKeys(t *testing.T) {
	b := newBucket()
	b.objects["ProbSevere/20260617/MRMS_PROBSEVERE_20260617_22_readme.txt"] = []byte("x")
	o := newOverlay(b)
	if m, err := o.Match(t.Context(), refAt(base)); m != nil || err != nil {
		t.Errorf("Match = %+v, %v", m, err)
	}
}

// TestMatchListError fails the match: the request fails as for storm tracks.
func TestMatchListError(t *testing.T) {
	b := newBucket()
	b.listErr = &scan.Error{Code: scan.Internal, Detail: "listing failed"}
	if _, err := newOverlay(b).Match(t.Context(), refAt(base)); err == nil {
		t.Fatal("no error")
	}
}

// TestLoad sets the overlay member and one status per name, pointing at the
// counts the renderer sets.
func TestLoad(t *testing.T) {
	b := newBucket()
	k := b.put(base)
	o := newOverlay(b)
	var dst scan.Overlays
	sts, err := o.Load(t.Context(), ref(k, base), []string{scan.OverlayProbSevere}, &dst)
	if err != nil {
		t.Fatal(err)
	}
	ps := dst.ProbSevere
	if ps == nil || !ps.ValidTime.Equal(base) || ps.Product != "ProbSevere 3.0" || len(ps.Objects) != 1 {
		t.Fatalf("overlay %+v", ps)
	}
	if o := ps.Objects[0]; o.Severe != 40 || o.Tor != 5 || o.Hail != 20 || o.Wind != 30 || o.ID != "7" {
		t.Errorf("object %+v", o)
	}
	if len(sts) != 1 || sts[0].Name != scan.OverlayProbSevere || !sts[0].Drawn || sts[0].Objects != &ps.InView || sts[0].Shown != &ps.Shown {
		t.Errorf("statuses %+v", sts)
	}
}

// TestLoadFetchesEachFileOnce: one file serves every site and request, also
// when they arrive together; each Load gets its own counts.
func TestLoadFetchesEachFileOnce(t *testing.T) {
	b := newBucket()
	k := b.put(base)
	b.gate = make(chan struct{})
	o := newOverlay(b)
	var wg sync.WaitGroup
	got := make([]*scan.ProbSevere, 8)
	for i := range got {
		wg.Go(func() {
			var dst scan.Overlays
			if _, err := o.Load(t.Context(), ref(k, base), []string{scan.OverlayProbSevere}, &dst); err != nil {
				t.Error(err)
			}
			got[i] = dst.ProbSevere
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(b.gate)
	wg.Wait()
	var dst scan.Overlays
	if _, err := o.Load(t.Context(), ref(k, base), []string{scan.OverlayProbSevere}, &dst); err != nil {
		t.Fatal(err)
	}
	if n := b.getsOf(k); n != 1 {
		t.Errorf("%d downloads of one file", n)
	}
	got[0].Shown = 99
	if dst.ProbSevere == got[0] || dst.ProbSevere.Shown != 0 {
		t.Error("loads share their counts")
	}
}

// TestLoadKeepsTheNewestFiles: the KeepFiles newest stay decoded; an older
// file (an at= scan) is decoded for its request but never evicts them.
func TestLoadKeepsTheNewestFiles(t *testing.T) {
	b := newBucket()
	var keys []string
	for i := range KeepFiles + 1 {
		keys = append(keys, b.put(base.Add(time.Duration(i)*2*time.Minute)))
	}
	o := newOverlay(b)
	load := func(i int) {
		t.Helper()
		var dst scan.Overlays
		if _, err := o.Load(t.Context(), ref(keys[i], base), []string{scan.OverlayProbSevere}, &dst); err != nil {
			t.Fatal(err)
		}
	}
	for i := range keys {
		load(i)
	}
	for i := 1; i < len(keys); i++ { // the KeepFiles newest: cached
		load(i)
		if n := b.getsOf(keys[i]); n != 1 {
			t.Errorf("file %d downloaded %d times", i, n)
		}
	}
	load(0) // the oldest was evicted, and is fetched again without evicting
	load(0)
	if n := b.getsOf(keys[0]); n != 3 {
		t.Errorf("oldest file downloaded %d times, want 3", n)
	}
	for i := 1; i < len(keys); i++ {
		load(i)
		if n := b.getsOf(keys[i]); n != 1 {
			t.Errorf("after the old file, file %d downloaded %d times", i, n)
		}
	}
}

// TestLoadErrors: a failed download fails the load; a corrupt file is
// decode_failed and is not kept, so a fixed object is read next time.
func TestLoadErrors(t *testing.T) {
	b := newBucket()
	k := b.put(base)
	b.getErr = &scan.Error{Code: scan.Internal, Detail: "download failed"}
	o := newOverlay(b)
	var dst scan.Overlays
	if _, err := o.Load(t.Context(), ref(k, base), []string{scan.OverlayProbSevere}, &dst); err == nil {
		t.Fatal("no error")
	}
	b.getErr = nil
	b.objects[k] = []byte(`{"type":`)
	_, err := o.Load(t.Context(), ref(k, base), []string{scan.OverlayProbSevere}, &dst)
	if se, ok := errors.AsType[*scan.Error](err); !ok || se.Code != scan.DecodeFailed {
		t.Fatalf("err = %v, want decode_failed", err)
	}
	b.put(base)
	if _, err := o.Load(t.Context(), ref(k, base), []string{scan.OverlayProbSevere}, &dst); err != nil || dst.ProbSevere == nil {
		t.Fatalf("after the fix: %v", err)
	}
}

func ref(k string, t time.Time) scan.Ref {
	return scan.Ref{Source: sourceName, Site: ilx, Identity: k, ScanTime: t, Locator: []string{k}}
}

// TestLoadSurvivesTheFirstCallersCancel: the shared download does not run
// under the first caller's context, so its deadline cannot fail another
// site's request that shares the file.
func TestLoadSurvivesTheFirstCallersCancel(t *testing.T) {
	b := newBucket()
	k := b.put(base)
	b.gate = make(chan struct{})
	o := newOverlay(b)
	first, cancel := context.WithCancel(t.Context())
	firstDone := make(chan error, 1)
	go func() {
		var dst scan.Overlays
		_, err := o.Load(first, ref(k, base), []string{scan.OverlayProbSevere}, &dst)
		firstDone <- err
	}()
	time.Sleep(20 * time.Millisecond) // the first caller owns the flight
	secondDone := make(chan *scan.ProbSevere, 1)
	go func() {
		var dst scan.Overlays
		if _, err := o.Load(t.Context(), ref(k, base), []string{scan.OverlayProbSevere}, &dst); err != nil {
			t.Error(err)
		}
		secondDone <- dst.ProbSevere
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	time.Sleep(20 * time.Millisecond)
	close(b.gate)
	if ps := <-secondDone; ps == nil {
		t.Error("the second caller got no file")
	}
	<-firstDone
}

// TestMatchRefusesAnOversizedFile: a listed object larger than the decoder
// accepts is decode_failed at match time, before any of it is downloaded.
func TestMatchRefusesAnOversizedFile(t *testing.T) {
	b := newBucket()
	k := b.put(base)
	b.sizes[k] = maxFileBytes + 1
	_, err := newOverlay(b).Match(t.Context(), refAt(base))
	if se, ok := errors.AsType[*scan.Error](err); !ok || se.Code != scan.DecodeFailed {
		t.Fatalf("err = %v, want decode_failed", err)
	}
	if b.getsOf(k) != 0 {
		t.Error("the oversized file was downloaded")
	}
}
