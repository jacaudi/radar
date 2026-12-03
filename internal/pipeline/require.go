package pipeline

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// historyFlightPrefix keeps a History flight apart from a discovery flight of
// the same target: sharing the bare discKey would hand a discovery caller the
// History result (design §4.4).
const historyFlightPrefix = "history|"

// stepBack is the memo of one History step-back: the rejected volume it was
// computed for, the ref it chose (nil for "none") and, for "none", how long
// it may be reused.
type stepBack struct {
	rejected string
	ref      *scan.Ref
	at       time.Time
	ttl      time.Duration
}

// refKey is the rung-memory key of ref: the same discKey Serve builds from
// the source name, site code and validated product.
func refKey(ref scan.Ref) discKey {
	return discKey{source: ref.Source, site: ref.Site.Code, product: ref.RequestedProduct}
}

// recordFull remembers ref as its target's newest full-circle snapshot
// (design §4.3). A write never moves the memory backwards: a render of an
// older volume finishing after a newer one is ignored, and so is a shorter
// view of the same growing volume.
func (p *Pipeline) recordFull(ref scan.Ref) {
	k := refKey(ref)
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.fullSnap[k]
	if !ok || ref.ScanTime.After(cur.ScanTime) || (ref.Identity == cur.Identity && len(ref.Locator) > len(cur.Locator)) {
		p.fullSnap[k] = ref
	}
}

// lastFull returns the newest full-circle snapshot recorded for k.
func (p *Pipeline) lastFull(k discKey) (scan.Ref, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ref, ok := p.fullSnap[k]
	return ref, ok
}

// sameSnapshot reports whether a and b are the same view of one volume: the
// same identity at the same locator length. A volume growing between two
// listings is a different snapshot (design §4.4).
func sameSnapshot(a, b scan.Ref) bool {
	return a.Identity == b.Identity && len(a.Locator) == len(b.Locator)
}

// stepBackRef is rung 3 (design §4.4): the newest Complete ref among the two
// newest listed volumes that is not rejected's snapshot, or nil when there is
// none. The listing runs under its own single flight, keyed apart from
// discovery, and is memoised per target for the rejected volume it answered.
func (p *Pipeline) stepBackRef(ctx context.Context, source string, src Source, site sites.Site, product string, rejected scan.Ref) (*scan.Ref, error) {
	k := discKey{source: source, site: site.Code, product: product}
	ref, ok := p.cachedStepBack(k, rejected)
	if !ok {
		ch := p.group.DoChan(historyFlightPrefix+k.String(), func() (any, error) { //nolint:contextcheck // the flight runs under the service root context, never a caller's (design §6.1)
			if ref, ok := p.cachedStepBack(k, rejected); ok {
				return ref, nil
			}
			return guard(func() (any, error) {
				fctx, cancel := context.WithTimeout(p.root, discoveryTimeout)
				defer cancel()
				select {
				case p.discSlots <- struct{}{}:
					defer func() { <-p.discSlots }()
				case <-fctx.Done():
					return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("history: %w", fctx.Err())}
				}
				return p.listStepBack(fctx, source, src, site, product, rejected)
			})
		})
		select {
		case res := <-ch:
			if res.Err != nil {
				return nil, res.Err
			}
			ref, _ = res.Val.(*scan.Ref)
		case <-ctx.Done():
			return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("history: %w", ctx.Err())}
		}
	}
	// A joiner may have rejected a different snapshot of the same volume.
	if ref != nil && sameSnapshot(*ref, rejected) {
		return nil, nil //nolint:nilnil // no earlier ref is a nil ref, as in Fetcher.Latest
	}
	return ref, nil
}

// cachedStepBack is the memo lookup: a hit needs the same rejected volume,
// and either a chosen ref or an unexpired "none".
func (p *Pipeline) cachedStepBack(k discKey, rejected scan.Ref) (*scan.Ref, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.steps[k]
	if !ok || e.rejected != rejected.Identity {
		return nil, false
	}
	if e.ref != nil || (e.ttl > 0 && p.now().Sub(e.at) < e.ttl) {
		return e.ref, true
	}
	return nil, false
}

// listStepBack lists the two newest volumes, accounts for the listing like
// latest does, picks the step-back and memoises it. An error is returned
// as is and never memoised, so the next request lists again.
func (p *Pipeline) listStepBack(ctx context.Context, source string, src Source, site sites.Site, product string, rejected scan.Ref) (*scan.Ref, error) {
	started := time.Now()
	refs, err := src.Fetcher.History(ctx, site, product, 2)
	p.m.DiscoveryDuration(source, time.Since(started)) //nolint:contextcheck // the instruments record under their own background context
	if err != nil {
		return nil, err
	}
	ttl := p.cfg.DiscoveryTTL
	if len(refs) > 0 {
		newest := refs[len(refs)-1]
		if newest.Fallback != "" {
			p.m.DiscoveryFallback(source, newest.Fallback) //nolint:contextcheck // the instruments record under their own background context
			if p.hook != nil {
				p.hook(source, site.Code, newest.Fallback)
			}
			if ttl > 0 && newest.Fallback == scan.FallbackStale {
				ttl = staleTTL // as storeDiscovery: a stale radar is not re-listed every request
			}
		}
	}
	picked := pickStepBack(refs, rejected)
	k := discKey{source: source, site: site.Code, product: product}
	p.mu.Lock()
	p.steps[k] = stepBack{rejected: rejected.Identity, ref: picked, at: p.now(), ttl: ttl}
	p.mu.Unlock()
	return picked, nil
}

// pickStepBack is the newest Complete listed ref that is not rejected's
// snapshot, or nil.
func pickStepBack(refs []scan.Ref, rejected scan.Ref) *scan.Ref {
	for i := range slices.Backward(refs) {
		if refs[i].Complete && !sameSnapshot(refs[i], rejected) {
			picked := refs[i]
			return &picked
		}
	}
	return nil
}
