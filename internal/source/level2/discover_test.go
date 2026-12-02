package level2

import (
	"context"
	"errors"
	"maps"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// maxCalls is the design's ceiling for a search that does not fall back: the
// delimiter LIST, two sampled rounds, and one batch of walk-back.
const maxCalls = 1 + 64 + 32

func TestLatestEqualsFanOutAllSites(t *testing.T) {
	listing := loadListing(t)
	if len(listing) != 163 {
		t.Fatalf("listing holds %d sites, want 163", len(listing))
	}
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

			got, err := Latest(t.Context(), f, sites.Site{ICAO: icao}, now)
			if err != nil {
				t.Errorf("%s: Latest: %v", icao, err)
				return nil
			}
			calls := f.calls.Load()
			want, err := oldFanOut(t.Context(), f, icao)
			if err != nil {
				t.Errorf("%s: oldFanOut: %v", icao, err)
				return nil
			}
			if got == nil || want == nil {
				if got != want {
					t.Errorf("%s: got %v, want %v", icao, got, want)
				}
				return nil
			}
			sameScan(t, got, want)
			mu.Lock()
			fallbacks[got.Fallback]++
			mu.Unlock()
			if got.Fallback == "" && calls > maxCalls {
				t.Errorf("%s: %d LISTs, want <= %d", icao, calls, maxCalls)
			}
			return nil
		})
	}
	_ = g.Wait()
	t.Logf("fallbacks across %d sites: %v", len(listing), fallbacks)
	// The capture is a healthy day: no site may have needed a full search, and
	// every site with a scan took the sampled path.
	for reason, n := range fallbacks {
		if reason != "" {
			t.Errorf("%d sites fell back with %q, want none", n, reason)
		}
	}
	nonEmpty := 0
	for _, sl := range listing {
		if len(sl.Slots) > 0 {
			nonEmpty++
		}
	}
	if fallbacks[""] != nonEmpty {
		t.Errorf("%d sites took the sampled path, want %d (the sites with data)", fallbacks[""], nonEmpty)
	}
}

// want is what one synthetic ring must produce: volume number wantV (stamped
// base + 5 min × v), the fallback, and optionally the winning-key count.
type want struct {
	v         int
	fallback  string
	chunks    int // 0 skips
	query     bool
	extraPref []string
}

// checkLatest runs Latest over r, whose newest volume is newestV, and
// compares it with w and with the old fan-out.
func checkLatest(t *testing.T, r *ring, newestV int, w want) {
	t.Helper()
	f := r.finish(w.query, w.extraPref...)
	now := r.stampAt(newestV).Add(4 * time.Minute)
	site := sites.Site{ICAO: r.icao}

	f.calls.Store(0)
	got, err := Latest(t.Context(), f, site, now)
	if err != nil || got == nil {
		t.Fatalf("Latest = %v, %v", got, err)
	}
	calls := f.calls.Load()
	wantStamp := r.stampAt(w.v)
	if got.Identity != wantStamp.Format(stampLayoutTest) {
		t.Errorf("Identity = %s, want %s", got.Identity, wantStamp.Format(stampLayoutTest))
	}
	if got.Fallback != w.fallback {
		t.Errorf("Fallback = %q, want %q", got.Fallback, w.fallback)
	}
	if !got.ScanTime.Equal(wantStamp) || got.ScanTime.Location() != time.UTC {
		t.Errorf("ScanTime = %v, want %v UTC", got.ScanTime, wantStamp)
	}
	const product = "base_reflectivity"
	if got.Source != "l2" || got.Product != product || got.RequestedProduct != product || got.Site.ICAO != r.icao {
		t.Errorf("ref = %+v", got)
	}
	if w.chunks > 0 && len(got.Locator) != w.chunks {
		t.Errorf("locator = %v, want %d keys", got.Locator, w.chunks)
	}
	if !slices.IsSorted(got.Locator) {
		t.Errorf("locator not sorted: %v", got.Locator)
	}
	if w.fallback == "" && calls > maxCalls {
		t.Errorf("%d LISTs, want <= %d", calls, maxCalls)
	}
	old, err := oldFanOut(t.Context(), f, r.icao)
	if err != nil {
		t.Fatalf("oldFanOut: %v", err)
	}
	sameScan(t, got, old)
}

func TestLatestSynthetic(t *testing.T) {
	// A volume v is stamped base + 5 min × v.
	t.Run("full_ring_999", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 999), 499, 2000) // head slot 500
		checkLatest(t, r, 2000, want{v: 2000})
	})
	t.Run("head_mid_run", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 999), 129, 2000) // head slot 130
		checkLatest(t, r, 2000, want{v: 2000})
	})
	t.Run("head_999_next_1", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 999), 998, 2000)
		checkLatest(t, r, 2000, want{v: 2000})
	})
	t.Run("slot_mid_overwrite", func(t *testing.T) {
		// Slot 301 still holds the oldest complete volume and has just
		// received the new volume's first two chunks: only those are served.
		r := newRing()
		r.fill(span(1, 999), 299, 2000)
		r.putAt(301, r.stampAt(2001), "SI")
		checkLatest(t, r, 2001, want{v: 2001, chunks: 2})
	})
	t.Run("slot_mid_overwrite_header_only", func(t *testing.T) {
		// Only the header chunk of the new volume: the per-slot winning
		// filter makes the slot header-only, so the head slot wins.
		r := newRing()
		r.fill(span(1, 999), 299, 2000)
		r.putAt(301, r.stampAt(2001), "S")
		checkLatest(t, r, 2001, want{v: 2000, chunks: 5})
	})
	t.Run("header_only_newest", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 999), 299, 2000)
		r.set(300, 2000, "S")
		checkLatest(t, r, 2000, want{v: 1999})
	})
	t.Run("header_only_newest_at_sample", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 999), 123, 2000) // slot 124 is the sample k=4
		r.set(124, 2000, "S")
		checkLatest(t, r, 2000, want{v: 1999})
	})
	t.Run("header_only_newest_at_slot_1", func(t *testing.T) {
		// The head sits at the wrap point: its predecessor is slot 999.
		r := newRing()
		r.fill(span(1, 999), 0, 2000) // head slot 1
		r.set(1, 2000, "S")
		checkLatest(t, r, 2000, want{v: 1999})
	})
	t.Run("first_sample_empty_head_after_last_sample", func(t *testing.T) {
		// The first sample (slot 1) expired after the delimiter LIST and the
		// head, slot 990, lies beyond the last sample (slot 968).
		r := newRing()
		r.fill(span(1, 999), 989, 2000) // head slot 990
		r.clear(1)
		checkLatest(t, r, 2000, want{v: 2000, fallback: ""})
	})
	t.Run("header_only_newest_and_predecessor", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 999), 299, 2000)
		r.set(300, 2000, "S")
		r.set(299, 1999, "S")
		checkLatest(t, r, 2000, want{v: 1998})
	})
	t.Run("two_runs_both_sampled", func(t *testing.T) {
		// Counter resets leave three ascending runs; the search must notice
		// and fall back. The newest is volume 798 at slot 999.
		r := newRing()
		for i, slot := range span(1, 300) {
			r.put(slot, 100+i, "SIIIE")
		}
		for i, slot := range span(301, 600) {
			r.put(slot, i, "SIIIE")
		}
		for i, slot := range span(601, 999) {
			r.put(slot, 400+i, "SIIIE")
		}
		checkLatest(t, r, 798, want{v: 798, fallback: scan.FallbackRotation})
	})
	t.Run("short_newer_run_between_samples", func(t *testing.T) {
		// Eleven newer volumes lie between samples 93 and 124 and are
		// invisible to the sampling; the old head is days old.
		r := newRing()
		r.fill(span(1, 999), 699, 1000)
		for i := range 11 {
			r.set(100+i, 5000+i, "SIIIE")
		}
		checkLatest(t, r, 5010, want{v: 5010, fallback: scan.FallbackStale})
	})
	t.Run("empty_sampled_slot", func(t *testing.T) {
		// Sample k=2 (slot 62) expired after the delimiter LIST.
		r := newRing()
		r.fill(span(1, 999), 499, 2000)
		r.clear(62)
		checkLatest(t, r, 2000, want{v: 2000})
	})
	t.Run("lexical_prefixes_with_query_prefix", func(t *testing.T) {
		r := newRing()
		r.fill(span(1, 100), 54, 300)
		checkLatest(t, r, 300, want{v: 300, query: true, extraPref: []string{"KTST/foo/", "KTST/x1/", "KTST/-3/"}})
	})
}

func TestLatestCompleteAndUploaded(t *testing.T) {
	r := newRing()
	r.put(1, 1, "SIIE")
	r.put(2, 2, "SII") // in progress
	f := r.finish(false)
	now := r.stampAt(2).Add(2 * time.Minute)
	got, err := Latest(t.Context(), f, sites.Site{ICAO: r.icao}, now)
	if err != nil || got == nil {
		t.Fatalf("Latest = %v, %v", got, err)
	}
	if got.Complete || got.Identity != r.stampAt(2).Format(stampLayoutTest) {
		t.Errorf("ref = %+v", got)
	}
	if want := r.stampAt(2).Add(3 * time.Minute); !got.UploadedAt.Equal(want) {
		t.Errorf("UploadedAt = %v, want %v", got.UploadedAt, want)
	}
}

func TestLatestOnlyHeaderOnly(t *testing.T) {
	r := newRing()
	r.put(1, 1, "S")
	r.put(2, 2, "S")
	r.put(3, 3, "S")
	got, err := Latest(t.Context(), r.finish(false), sites.Site{ICAO: r.icao}, r.stampAt(3).Add(time.Minute))
	if err != nil || got == nil || got.Identity != r.stampAt(3).Format(stampLayoutTest) {
		t.Fatalf("Latest = %+v, %v", got, err)
	}
}

func TestLatestNoScan(t *testing.T) {
	r := newRing()
	f := r.finish(true, "KTST/odd/")
	got, err := Latest(t.Context(), f, sites.Site{ICAO: r.icao}, r.base)
	if err != nil || got != nil {
		t.Fatalf("Latest = %v, %v; want nil, nil", got, err)
	}
	if f.calls.Load() != 1 {
		t.Errorf("%d LISTs, want 1", f.calls.Load())
	}
}

func TestLatestListErrorPropagates(t *testing.T) {
	r := newRing()
	r.fill(span(1, 20), 9, 100)
	f := r.finish(false)
	f.failOn = "KTST/5/"
	_, err := Latest(t.Context(), f, sites.Site{ICAO: r.icao}, r.stampAt(100).Add(time.Minute))
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.Internal {
		t.Fatalf("err = %v, want a scan.Internal error", err)
	}
}

func TestLatestContextCanceled(t *testing.T) {
	r := newRing()
	r.fill(span(1, 999), 499, 2000)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Latest(ctx, r.finish(false), sites.Site{ICAO: r.icao}, r.stampAt(2000)); err == nil {
		t.Fatal("canceled context returned no error")
	}
}

func BenchmarkLatestPAIH(b *testing.B) {
	listing := loadListing(b)
	sl, ok := listing["PAIH"]
	if !ok {
		b.Fatal("PAIH missing from the listing")
	}
	f := newListingLister("PAIH", sl)
	now := time.Unix(sl.TSec, 0).UTC()
	site := sites.Site{ICAO: "PAIH"}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Latest(b.Context(), f, site, now); err != nil {
			b.Fatal(err)
		}
	}
}
