package level2

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
)

// siteListing is one site of testdata/discovery/listing-*.json.gz (captured by
// the reference tooling's capture_listing.py, removed after v0.1.0).
type siteListing struct {
	Prefixes []string              `json:"prefixes"`
	TSec     int64                 `json:"t"`
	Slots    map[string]slotRecord `json:"slots"`
}

type slotRecord struct {
	S    string   `json:"s"` // winning stamp
	C    string   `json:"c"` // chunk types of the winning stamp
	N    []int    `json:"n"` // winning chunk numbers
	MSec int64    `json:"m"` // max LastModified of the winning chunks
	O    []string `json:"o"` // other stamps in the slot
}

var (
	listingOnce sync.Once
	listingData map[string]siteListing
	errListing  error
)

// loadListing reads the recorded all-site listing once per test binary.
func loadListing(tb testing.TB) map[string]siteListing {
	tb.Helper()
	listingOnce.Do(func() {
		files, err := filepath.Glob("../../../testdata/discovery/listing-*.json.gz")
		if err != nil {
			errListing = err
			return
		}
		if len(files) == 0 {
			errListing = errors.New("no listing under testdata/discovery")
			return
		}
		f, err := os.Open(files[len(files)-1])
		if err != nil {
			errListing = err
			return
		}
		defer f.Close()
		zr, err := gzip.NewReader(f)
		if err != nil {
			errListing = err
			return
		}
		var doc struct {
			Sites map[string]siteListing `json:"sites"`
		}
		errListing = json.NewDecoder(zr).Decode(&doc)
		listingData = doc.Sites
	})
	if errListing != nil {
		tb.Fatalf("load listing: %v", errListing)
	}
	return listingData
}

// fakeLister serves a bucket's listing for one site and counts calls.
type fakeLister struct {
	prefixes []string
	slots    map[string][]s3.Object // keyed "ICAO/slot/"
	calls    atomic.Int64
	failOn   string // a prefix whose LIST fails
}

func (f *fakeLister) List(ctx context.Context, prefix, delimiter string) ([]s3.Object, []string, error) {
	f.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if delimiter == "/" {
		return nil, slices.Clone(f.prefixes), nil
	}
	if prefix == f.failOn {
		return nil, nil, &scan.Error{Code: scan.Internal, Detail: "object listing failed"}
	}
	return f.slots[prefix], nil, nil // callers must not modify it
}

const stampLayoutTest = "20060102-150405"

// slotObjects rebuilds a slot's keys: the winning stamp's chunks, then one
// {stamp}-001-I per other stamp (LastModified m-3600), as capture_listing.py
// documents.
func slotObjects(icao, slot string, rec slotRecord) []s3.Object {
	m := time.Unix(rec.MSec, 0).UTC()
	var objs []s3.Object
	for i, n := range rec.N {
		objs = append(objs, s3.Object{
			Key:          fmt.Sprintf("%s/%s/%s-%03d-%c", icao, slot, rec.S, n, rec.C[i]),
			LastModified: m,
		})
	}
	for _, other := range rec.O {
		objs = append(objs, s3.Object{
			Key:          fmt.Sprintf("%s/%s/%s-001-I", icao, slot, other),
			LastModified: m.Add(-time.Hour),
		})
	}
	return objs
}

func newListingLister(icao string, sl siteListing) *fakeLister {
	f := &fakeLister{prefixes: sl.Prefixes, slots: make(map[string][]s3.Object, len(sl.Slots))}
	for slot, rec := range sl.Slots {
		f.slots[icao+"/"+slot+"/"] = slotObjects(icao, slot, rec)
	}
	return f
}

// oldFanOut is level2.py:history(site, product, 1): one LIST per slot of
// range(1000), the winning stamp per slot, header-only sets dropped unless
// nothing else exists, ranked by stamp (stable, so the last of equals wins).
func oldFanOut(ctx context.Context, l Lister, icao string) (*scan.Ref, error) {
	type cand struct {
		stamp   string
		winning []s3.Object
	}
	var cands, usable []cand
	for slot := range 1000 {
		objs, _, err := l.List(ctx, fmt.Sprintf("%s/%d/", icao, slot), "")
		if err != nil {
			return nil, err
		}
		if len(objs) == 0 {
			continue
		}
		byKey := func(a, b s3.Object) int { return strings.Compare(a.Key, b.Key) }
		if !slices.IsSortedFunc(objs, byKey) {
			objs = slices.Clone(objs)
			slices.SortStableFunc(objs, byKey)
		}
		last := objs[len(objs)-1].Key
		stamp := last[strings.LastIndex(last, "/")+1:][:15]
		var winning []s3.Object
		for _, o := range objs {
			if strings.HasPrefix(o.Key[strings.LastIndex(o.Key, "/")+1:], stamp) {
				winning = append(winning, o)
			}
		}
		c := cand{stamp, winning}
		cands = append(cands, c)
		started := true
		for _, o := range winning {
			started = started && strings.HasSuffix(o.Key, "-S")
		}
		if !started {
			usable = append(usable, c)
		}
	}
	pool := usable
	if len(pool) == 0 {
		pool = cands
	}
	if len(pool) == 0 {
		return nil, nil //nolint:nilnil // no scan
	}
	slices.SortStableFunc(pool, func(a, b cand) int { return strings.Compare(a.stamp, b.stamp) })
	best := pool[len(pool)-1]
	st, _ := time.Parse(stampLayoutTest, best.stamp)
	ref := &scan.Ref{Identity: best.stamp, ScanTime: st.UTC()}
	for _, o := range best.winning {
		ref.Locator = append(ref.Locator, o.Key)
		if o.LastModified.After(ref.UploadedAt) {
			ref.UploadedAt = o.LastModified
		}
		ref.Complete = ref.Complete || strings.HasSuffix(o.Key, "-E")
	}
	return ref, nil
}

// sameScan compares everything of a Ref but Fallback.
func sameScan(t *testing.T, got, want *scan.Ref) {
	t.Helper()
	switch {
	case got == nil && want == nil:
		return
	case got == nil || want == nil:
		t.Fatalf("got %+v, want %+v", got, want)
	}
	timesEqual := got.ScanTime.Equal(want.ScanTime) && got.UploadedAt.Equal(want.UploadedAt)
	if got.Identity != want.Identity || !timesEqual || got.Complete != want.Complete || !slices.Equal(got.Locator, want.Locator) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// ring builds synthetic buckets.
type ring struct {
	icao     string
	base     time.Time
	prefixes []string // explicit override; nil derives them from the slots
	f        *fakeLister
	declared map[int]bool
}

func newRing() *ring {
	return &ring{
		icao:     "KTST",
		base:     time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
		f:        &fakeLister{slots: map[string][]s3.Object{}},
		declared: map[int]bool{},
	}
}

// stampAt is volume number v's stamp: one volume every five minutes.
func (r *ring) stampAt(vol int) time.Time {
	minutes := vol * 5
	return r.base.Add(time.Duration(minutes) * time.Minute)
}

// put writes a slot holding volume v with the given chunk types
// ("SIIE"), uploaded three minutes after the stamp.
func (r *ring) put(slot, v int, chunks string) {
	r.putAt(slot, r.stampAt(v), chunks)
}

func (r *ring) putAt(slot int, stamp time.Time, chunks string) {
	key := fmt.Sprintf("%s/%d/", r.icao, slot)
	r.declared[slot] = true
	for i := range len(chunks) {
		r.f.slots[key] = append(r.f.slots[key], s3.Object{
			Key:          fmt.Sprintf("%s%s-%03d-%c", key, stamp.Format(stampLayoutTest), i+1, chunks[i]),
			LastModified: stamp.Add(3 * time.Minute),
		})
	}
}

// set replaces a slot's content with volume v.
func (r *ring) set(slot, v int, chunks string) {
	r.clear(slot)
	r.put(slot, v, chunks)
}

// clear leaves a slot's prefix in the delimiter LIST with no objects behind
// it, as when the slot expired after that LIST.
func (r *ring) clear(slot int) {
	delete(r.f.slots, fmt.Sprintf("%s/%d/", r.icao, slot))
	r.declared[slot] = true
}

// finish derives the delimiter LIST: prefixes in lexical order, as S3 does.
func (r *ring) finish(withQueryPrefix bool, extra ...string) *fakeLister {
	if r.prefixes == nil {
		for slot := range r.declared {
			r.prefixes = append(r.prefixes, fmt.Sprintf("%s/%d/", r.icao, slot))
		}
		r.prefixes = append(r.prefixes, extra...)
		if withQueryPrefix {
			r.prefixes = append(r.prefixes, r.icao+"/")
		}
		slices.Sort(r.prefixes)
	}
	r.f.prefixes = r.prefixes
	return r.f
}

// fill writes slots[(head-d) mod n] = volume newest-d for d in 0..n-1, a
// rotated ascending ring whose head is slots[head]. Slots are complete.
func (r *ring) fill(slots []int, head, newest int) {
	n := len(slots)
	for d := range n {
		r.put(slots[((head-d)%n+n)%n], newest-d, "SIIIE")
	}
}

func span(lo, hi int) []int {
	var s []int
	for i := lo; i <= hi; i++ {
		s = append(s, i)
	}
	return s
}
