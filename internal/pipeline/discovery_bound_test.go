package pipeline

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/sites"
)

// TestDiscoveryConcurrencyIsBoundedAcrossKeys: however many distinct
// (source, site, product) keys are requested at once, at most
// maxConcurrentDiscoveries upstream discoveries run together, and every
// request still gets its answer.
func TestDiscoveryConcurrencyIsBoundedAcrossKeys(t *testing.T) {
	codes := []string{
		"ATX", "TLX", "IND", "FWS", "OKX", "LOT", "MPX", "DMX", "BOX", "JAX",
		"MLB", "AMX", "HGX", "LZK", "SHV", "ICT", "EAX", "GRB", "DTX", "CLE",
	}
	// Every site's render is admitted: the bound under test is discovery's,
	// and a queue smaller than the sites failed some with queue_full.
	pt := newPartsQ(t, 2, len(codes))
	var cur, peak atomic.Int32
	pt.l2.set(func(f *fakeFetcher) {
		f.onLatest = func() {
			n := cur.Add(1)
			defer cur.Add(-1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	var wg sync.WaitGroup
	for _, code := range codes {
		if _, ok := sites.Lookup(code); !ok {
			t.Errorf("test site %q is not in the sites table", code)
			continue
		}
		wg.Go(func() {
			if _, err := pt.p.Serve(t.Context(), req(func(r *Request) { r.Site = code })); err != nil {
				t.Errorf("Serve(%s): %v", code, err)
			}
		})
	}
	wg.Wait()
	if got := peak.Load(); got > maxConcurrentDiscoveries {
		t.Errorf("peak concurrent discoveries = %d, want <= %d", got, maxConcurrentDiscoveries)
	}
	if got := pt.l2.latest.Load(); int(got) != len(codes) {
		t.Errorf("Latest calls = %d, want %d (one per site)", got, len(codes))
	}
}
