package pipeline

import (
	"context"
	"errors"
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

// stepBack is the memo of one History listing: the listed refs (oldest
// first), when it was taken and, for a listing that yields no pick, how long
// it may be reused. It holds a listing and not a pick so that every caller
// chooses for its own rejected snapshot (design §4.4).
type stepBack struct {
	refs []scan.Ref
	at   time.Time
	ttl  time.Duration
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
// discovery, and is memoised per target; each caller picks from the listing
// for its own rejected snapshot.
func (p *Pipeline) stepBackRef(ctx context.Context, source string, src Source, site sites.Site, product string, rejected scan.Ref) (*scan.Ref, error) {
	k := discKey{source: source, site: site.Code, product: product}
	refs, ok := p.cachedListing(k, rejected)
	if !ok {
		ch := p.group.DoChan(historyFlightPrefix+k.String(), func() (any, error) { //nolint:contextcheck // the flight runs under the service root context, never a caller's (design §6.1)
			if refs, ok := p.cachedListing(k, rejected); ok {
				return refs, nil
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
				return p.listStepBack(fctx, source, src, site, product)
			})
		})
		select {
		case res := <-ch:
			if res.Err != nil {
				return nil, res.Err
			}
			refs, _ = res.Val.([]scan.Ref)
		case <-ctx.Done():
			return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("history: %w", ctx.Err())}
		}
	}
	return pickStepBack(refs, rejected), nil
}

// cachedListing is the memo lookup. A listing serves a caller only when it
// contains the caller's rejected volume (so it is at least as new as the
// caller's view) and either yields a pick for that caller (the volume before
// a given volume never changes) or is an unexpired "none".
func (p *Pipeline) cachedListing(k discKey, rejected scan.Ref) ([]scan.Ref, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.steps[k]
	if !ok || !slices.ContainsFunc(e.refs, func(r scan.Ref) bool { return r.Identity == rejected.Identity }) {
		return nil, false
	}
	if pickStepBack(e.refs, rejected) != nil || (e.ttl > 0 && p.now().Sub(e.at) < e.ttl) {
		return e.refs, true
	}
	return nil, false
}

// listStepBack lists the two newest volumes, accounts for the listing like
// latest does and memoises it. An error is returned as is and never
// memoised, so the next request lists again.
func (p *Pipeline) listStepBack(ctx context.Context, source string, src Source, site sites.Site, product string) ([]scan.Ref, error) {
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
	k := discKey{source: source, site: site.Code, product: product}
	p.mu.Lock()
	p.steps[k] = stepBack{refs: slices.Clone(refs), at: p.now(), ttl: ttl}
	p.mu.Unlock()
	return refs, nil
}

// pickStepBack is the newest Complete listed ref that is not rejected's
// snapshot, or nil.
func pickStepBack(refs []scan.Ref, rejected scan.Ref) *scan.Ref {
	for i := range slices.Backward(refs) {
		if refs[i].Complete && !sameSnapshot(refs[i], rejected) {
			picked := refs[i]
			picked.Locator = slices.Clone(picked.Locator) // callers never share the memo's slice
			return &picked
		}
	}
	return nil
}

// serveRequire is the require ladder (design §4.2-4.4): the newest ref, then
// the remembered earlier full snapshot of the same volume (sweep only), then
// the History step-back. Every rung renders under the request's own options
// and floor, so each has its own cache key. A rung that fails require falls
// to the next; nothing below require is ever served.
func (p *Pipeline) serveRequire(ctx context.Context, r Request, srcName string, src Source, rend Renderer, site sites.Site, product string, ref scan.Ref, opts scan.RenderOptions, floor float64, format string) (Response, error) {
	k := discKey{source: srcName, site: site.Code, product: product}
	served := func(rung string) { p.m.RequireServed(srcName, string(r.Require), rung) } //nolint:contextcheck // the instruments record under their own background context

	// A volume demand skips an incomplete newest ref without rendering it.
	if r.Require != scan.RequireVolume || ref.Complete {
		resp, ok, err := p.tryRung(ctx, r.Require, src, rend, ref, opts, floor, format)
		if err != nil {
			return Response{}, err
		}
		if ok {
			served("newest")
			return resp, nil
		}
	}
	if r.Require == scan.RequireSweep {
		if lf, ok := p.earlierSnapshot(k, ref); ok {
			resp, passed, err := p.tryRung(ctx, r.Require, src, rend, lf, opts, floor, format)
			if err != nil {
				return Response{}, err
			}
			if passed {
				served("earlier_snapshot")
				return resp, nil
			}
		}
	}
	cand, err := p.stepBackRef(ctx, srcName, src, site, product, ref)
	if err != nil {
		return Response{}, err
	}
	if cand != nil {
		resp, passed, err := p.tryRung(ctx, r.Require, src, rend, *cand, opts, floor, format)
		if err != nil {
			return Response{}, err
		}
		if passed {
			served("history")
			return resp, nil
		}
	}
	return Response{}, &scan.Error{Code: scan.NoRecentScan, Detail: fmt.Sprintf("no %s scan for %s meets require=%s", srcName, site.Code, r.Require)}
}

// earlierSnapshot is rung 2's applies-when test: a full-circle snapshot is
// remembered for k, it is of the same volume as ref, and it is not the view
// ref already is (design §4.3).
func (p *Pipeline) earlierSnapshot(k discKey, ref scan.Ref) (scan.Ref, bool) {
	lf, ok := p.lastFull(k)
	if !ok || lf.Identity != ref.Identity || sameSnapshot(lf, ref) {
		return scan.Ref{}, false
	}
	return lf, true
}

// tryRung serves ref and reports whether it meets rq. A decode failure of an
// incomplete ref is not an error here: the volume was still being written,
// so the ladder moves on (design §4.2). Any other error, and a decode failure
// of a complete ref, is returned.
func (p *Pipeline) tryRung(ctx context.Context, rq scan.Require, src Source, rend Renderer, ref scan.Ref, opts scan.RenderOptions, floor float64, format string) (resp Response, passed bool, err error) {
	resp, err = p.serveRef(ctx, src, rend, ref, opts, floor, format)
	if err != nil {
		if !ref.Complete && isDecodeFailed(err) {
			return Response{}, false, nil
		}
		return Response{}, false, err
	}
	return resp, rq.Passes(resp.Metadata.Complete, resp.Spans360), nil
}

// isDecodeFailed reports whether err is a decode_failed envelope.
func isDecodeFailed(err error) bool {
	se, ok := errors.AsType[*scan.Error](err)
	return ok && se != nil && se.Code == scan.DecodeFailed
}
