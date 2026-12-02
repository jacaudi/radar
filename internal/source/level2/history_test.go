package level2

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// oldHistory is level2.py:history(site, product, n), written without the code
// under test: one LIST per slot of range(1000), the winning stamp per slot,
// header-only sets dropped unless nothing else exists, a stable sort by
// stamp, the last n, oldest first.
func oldHistory(ctx context.Context, l Lister, icao string, n int) ([]*scan.Ref, error) {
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
		objs = slices.Clone(objs)
		slices.SortStableFunc(objs, byKey)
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
	slices.SortStableFunc(pool, func(a, b cand) int { return strings.Compare(a.stamp, b.stamp) })
	pool = pool[max(0, len(pool)-n):]
	refs := make([]*scan.Ref, 0, len(pool))
	for _, c := range pool {
		st, _ := time.Parse(stampLayoutTest, c.stamp)
		ref := &scan.Ref{Identity: c.stamp, ScanTime: st.UTC()}
		for _, o := range c.winning {
			ref.Locator = append(ref.Locator, o.Key)
			if o.LastModified.After(ref.UploadedAt) {
				ref.UploadedAt = o.LastModified
			}
			ref.Complete = ref.Complete || strings.HasSuffix(o.Key, "-E")
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// sameHistory compares a History result with the oracle's, ref by ref.
func sameHistory(t *testing.T, name string, got []scan.Ref, want []*scan.Ref) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: %d refs, want %d", name, len(got), len(want))
		return
	}
	for i := range got {
		sameScan(t, &got[i], want[i])
	}
}

func TestHistoryEqualsFanOut(t *testing.T) {
	listing := loadListing(t)
	var (
		mu        sync.Mutex
		fallbacks = map[string]int{}
		g         errgroup.Group
	)
	g.SetLimit(runtime.GOMAXPROCS(0))
	for _, icao := range slices.Sorted(maps.Keys(listing)) {
		g.Go(func() error {
			sl := listing[icao]
			f := newListingLister(icao, sl)
			now := time.Unix(sl.TSec, 0).UTC()

			got, err := History(t.Context(), f, sites.Site{ICAO: icao}, 5, now)
			if err != nil {
				t.Errorf("%s: History: %v", icao, err)
				return nil
			}
			want, err := oldHistory(t.Context(), f, icao, 5)
			if err != nil {
				t.Errorf("%s: oldHistory: %v", icao, err)
				return nil
			}
			sameHistory(t, icao, got, want)
			if len(got) > 0 {
				mu.Lock()
				fallbacks[got[0].Fallback]++
				mu.Unlock()
			}
			// The two oracles must agree, or this test proves nothing about Latest.
			one, err := oldHistory(t.Context(), f, icao, 1)
			if err != nil {
				t.Errorf("%s: oldHistory(1): %v", icao, err)
				return nil
			}
			fan, err := oldFanOut(t.Context(), f, icao)
			if err != nil {
				t.Errorf("%s: oldFanOut: %v", icao, err)
				return nil
			}
			if len(one) == 1 {
				sameScan(t, one[0], fan)
			} else if fan != nil {
				t.Errorf("%s: oldHistory(1) empty, oldFanOut %+v", icao, fan)
			}
			return nil
		})
	}
	_ = g.Wait()
	t.Logf("fallbacks across %d sites: %v", len(listing), fallbacks)
}

// historyCase runs History over r and compares it with the oracle.
func historyCase(t *testing.T, r *ring, newestV, n int) []scan.Ref {
	t.Helper()
	f := r.finish(false)
	now := r.stampAt(newestV).Add(4 * time.Minute)
	got, err := History(t.Context(), f, sites.Site{ICAO: r.icao}, n, now)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	want, err := oldHistory(t.Context(), f, r.icao, n)
	if err != nil {
		t.Fatalf("oldHistory: %v", err)
	}
	sameHistory(t, "History", got, want)
	return got
}

func TestHistoryRingOrder(t *testing.T) {
	t.Run("head_mid_run_wraps_999_to_1", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 999), 9, 3000) // head slot 10: the walk wraps past slot 1
		got := historyCase(t, r, 3000, 40)
		if len(got) != 40 || got[39].Fallback != "" {
			t.Errorf("got %d refs, last fallback %q", len(got), got[39].Fallback)
		}
		if want := r.stampAt(3000).Format(stampLayoutTest); got[39].Identity != want {
			t.Errorf("newest = %s, want %s", got[39].Identity, want)
		}
	})
	t.Run("n_larger_than_the_ring", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 50), 19, 2000)
		if got := historyCase(t, r, 2000, 500); len(got) != 50 {
			t.Errorf("got %d refs, want all 50", len(got))
		}
	})
	t.Run("n_1_is_latest", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 999), 499, 2000)
		got := historyCase(t, r, 2000, 1)
		latest, err := Latest(t.Context(), r.finish(false), sites.Site{ICAO: r.icao}, r.stampAt(2000))
		if err != nil || len(got) != 1 {
			t.Fatalf("Latest = %v, %v; History = %d refs", latest, err, len(got))
		}
		sameScan(t, &got[0], latest)
	})
	t.Run("header_only_newest_is_skipped", func(t *testing.T) {
		// test_l2_history_skips_header_only_volumes
		r := newRing()
		r.fill(span(1, 5), 3, 100) // volumes 96..100, head slot 4
		r.set(5, 101, "S")         // the next slot, begun and not yet written to
		got := historyCase(t, r, 101, 5)
		if want := r.stampAt(100).Format(stampLayoutTest); got[len(got)-1].Identity != want {
			t.Errorf("newest = %s, want %s", got[len(got)-1].Identity, want)
		}
	})
	t.Run("header_only_volume_in_the_middle_is_skipped", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 60), 59, 200)
		r.set(30, 170, "S")
		got := historyCase(t, r, 200, 40)
		for _, ref := range got {
			if len(ref.Locator) == 1 {
				t.Errorf("header-only volume %s returned", ref.Identity)
			}
		}
	})
	t.Run("only_header_only_volumes", func(t *testing.T) {
		r := newRing()
		for i := range 4 {
			r.put(i+1, 10+i, "S")
		}
		if got := historyCase(t, r, 13, 3); len(got) != 3 {
			t.Errorf("got %d refs, want 3", len(got))
		}
	})
	t.Run("one_ref_per_volume_oldest_first", func(t *testing.T) {
		// test_l2_history_returns_one_ref_per_volume_oldest_first
		r := newRing()
		for i := range 3 {
			r.put(i+1, 1+i, "SIE")
		}
		got := historyCase(t, r, 3, 5)
		if len(got) != 3 {
			t.Fatalf("got %d refs, want 3", len(got))
		}
		for i, ref := range got {
			if want := r.stampAt(1 + i).Format(stampLayoutTest); ref.Identity != want || len(ref.Locator) != 3 {
				t.Errorf("ref %d = %s (%d chunks), want %s (3)", i, ref.Identity, len(ref.Locator), want)
			}
		}
	})
	t.Run("limit_keeps_the_newest", func(t *testing.T) {
		r := newRing()
		for i := range 4 {
			r.put(i+1, 1+i, "SIE")
		}
		got := historyCase(t, r, 4, 2)
		if len(got) != 2 || got[0].Identity != r.stampAt(3).Format(stampLayoutTest) {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("empty_bucket", func(t *testing.T) {
		r := newRing()
		got, err := History(t.Context(), r.finish(false), sites.Site{ICAO: r.icao}, 5, r.base)
		if err != nil || len(got) != 0 {
			t.Errorf("History = %v, %v; want none", got, err)
		}
	})
	t.Run("latest_is_the_last_of_history", func(t *testing.T) {
		// test_l2_latest_agrees_with_the_last_of_history
		r := newRing()
		r.fill(span(1, 80), 39, 500)
		f, now := r.finish(false), r.stampAt(500).Add(time.Minute)
		site := sites.Site{ICAO: r.icao}
		h, err := History(t.Context(), f, site, 3, now)
		if err != nil {
			t.Fatal(err)
		}
		latest, err := Latest(t.Context(), f, site, now)
		if err != nil {
			t.Fatal(err)
		}
		sameScan(t, &h[len(h)-1], latest)
	})
}

// TestHistoryAfterFallbackRanksFullListing: after an RDA counter reset the
// ring holds two runs, and a ring-order walk back from the newest would step
// into the previous lap. History must rank the whole listing by stamp.
func TestHistoryAfterFallbackRanksFullListing(t *testing.T) {
	r := newRing()
	for slot := 1; slot <= 300; slot++ { // the oldest run
		r.put(slot, 100+slot-1, "SIIIE")
	}
	for slot := 301; slot <= 600; slot++ { // the newest run, restarted at slot 301
		r.put(slot, 1000+slot-301, "SIIIE")
	}
	for slot := 601; slot <= 999; slot++ { // a middle run
		r.put(slot, 500+slot-601, "SIIIE")
	}
	// By stamp the order is newest run, middle run, oldest run. Walking the
	// ring back from slot 600 would give the newest run, then the oldest
	// (slots 300..1), then the middle one.
	got := historyCase(t, r, 1299, 700)
	if len(got) != 700 {
		t.Fatalf("got %d refs, want 700", len(got))
	}
	if i := slices.IndexFunc(got, func(ref scan.Ref) bool { return ref.Fallback != scan.FallbackRotation }); i >= 0 {
		t.Fatalf("ref %d Fallback = %q, want %q", i, got[i].Fallback, scan.FallbackRotation)
	}
	if !slices.IsSortedFunc(got, func(a, b scan.Ref) int { return strings.Compare(a.Identity, b.Identity) }) {
		t.Error("refs are not oldest first")
	}
}

func TestHistoryStaleRankingUsesFullListing(t *testing.T) {
	r := newRing()
	r.fill(span(1, 400), 199, 900)
	f := r.finish(false)
	now := r.stampAt(900).Add(3 * time.Hour) // the radar went quiet: stale
	got, err := History(t.Context(), f, sites.Site{ICAO: r.icao}, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	want, err := oldHistory(t.Context(), f, r.icao, 10)
	if err != nil {
		t.Fatal(err)
	}
	sameHistory(t, "History", got, want)
	if len(got) == 0 || got[0].Fallback != scan.FallbackStale {
		t.Errorf("Fallback = %v, want %q", got, scan.FallbackStale)
	}
}

func TestHistoryListErrorPropagates(t *testing.T) {
	r := newRing()
	r.fill(span(1, 20), 9, 100)
	f := r.finish(false)
	f.failOn = "KTST/5/"
	if _, err := History(t.Context(), f, sites.Site{ICAO: r.icao}, 20, r.stampAt(100)); err == nil {
		t.Error("History succeeded over a failing LIST")
	}
}
