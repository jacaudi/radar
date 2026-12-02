package level2

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// History returns the n newest usable Level II volumes of site, oldest first,
// or none when the site has no scan (level2.py:history).
//
// It finds the newest volume as Latest does, then walks back through the ring
// in batches of sampleCount LISTs until it holds n usable volumes or the ring
// is exhausted. When the search took a fallback the ring order cannot be
// trusted (a counter reset puts an older lap behind the newest), so History
// ranks the full listing by stamp instead, as Python does. The same goes for
// a ring whose newest volume is header-only: nothing usable exists. Each
// Ref carries the search's Fallback.
func History(ctx context.Context, l Lister, site sites.Site, n int, now time.Time) ([]scan.Ref, error) {
	f, err := locate(ctx, l, site, now)
	if err != nil || f == nil {
		return nil, err
	}
	var vols []*volume
	if f.fallback != "" || f.vol.headerOnly() {
		vols, err = f.s.ranked(ctx, f.ring)
	} else {
		vols, err = f.s.walkCollect(ctx, f.ring, f.vol, n)
	}
	if err != nil {
		return nil, err
	}
	vols = vols[max(0, len(vols)-n):]
	refs := make([]scan.Ref, len(vols))
	for i, v := range vols {
		ref, err := refFor(site, v, f.fallback)
		if err != nil {
			return nil, err
		}
		refs[i] = *ref
	}
	return refs, nil
}

// walkCollect returns, oldest first, the usable volumes of the ring from
// newest backwards until at least want are held or the ring is exhausted.
func (s searcher) walkCollect(ctx context.Context, ring []int, newest *volume, want int) ([]*volume, error) {
	vols := []*volume{newest}
	start, _ := slices.BinarySearch(ring, newest.slot)
	n := len(ring)
	for done := 1; done < n && len(vols) < want; {
		var batch []int
		for ; done < n && len(batch) < sampleCount; done++ {
			batch = append(batch, ring[((start-done)%n+n)%n])
		}
		got, err := s.listSlots(ctx, batch)
		if err != nil {
			return nil, err
		}
		for _, v := range got {
			if v != nil && !v.headerOnly() {
				vols = append(vols, v)
			}
		}
	}
	slices.Reverse(vols)
	slices.SortStableFunc(vols, func(a, b *volume) int { return strings.Compare(a.stamp, b.stamp) })
	return vols, nil
}
