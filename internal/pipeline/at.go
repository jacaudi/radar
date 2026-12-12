package pipeline

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

const (
	// futureSkew is how far after now an at may be before it is rejected as
	// in the future; it absorbs client clock skew (at= design §4.3 step 1).
	futureSkew = time.Minute
	// atFlightPrefix keeps an at listing flight apart from a discovery flight
	// of the same target (at= design §4.3 step 3).
	atFlightPrefix = "at|"
)

// atWindow is the window a request at at is served from: the
// scan.StaleAfter up to at, both inclusive.
func atWindow(at time.Time) window {
	return window{notBefore: at.Add(-scan.StaleAfter), notAfter: at}
}

// windowMissDetail is the 404 detail when no scan started inside w.
func windowMissDetail(srcName string, site sites.Site, w window) string {
	return fmt.Sprintf("no %s scan for %s in the %d minutes up to %s",
		srcName, site.Code, int(scan.StaleAfter.Minutes()), w.notAfter.UTC().Format(time.RFC3339))
}

// serveAt serves the scan at r.At (at= design §4.3): reject a future at, find
// the newest scan that started in the window up to at, and serve it.
func (p *Pipeline) serveAt(ctx context.Context, r Request, srcName string, src Source, rend Renderer, site sites.Site, product, format string, opts scan.RenderOptions, minDBZ float64) (Response, error) {
	at := r.At.UTC()
	if at.Sub(p.now()) > futureSkew {
		return Response{}, &scan.Error{Code: scan.Unsupported, Detail: "at is in the future"}
	}
	if p.now().Sub(at) <= liveWindow {
		resp, done, err := p.serveLive(ctx, r, srcName, src, rend, site, product, format, opts, minDBZ, at)
		if done || err != nil {
			return resp, err
		}
	}
	w := atWindow(at)
	cand, err := p.newestIn(ctx, srcName, src, site, product, w)
	if err != nil {
		return Response{}, err
	}
	// A source that broke its contract is held to the window too.
	if cand == nil || !w.contains(cand.ScanTime) {
		return Response{}, &scan.Error{Code: scan.NoRecentScan, Detail: windowMissDetail(srcName, site, w)}
	}
	resp, err := p.serveCandidate(ctx, r, srcName, src, rend, site, *cand, opts, minDBZ, format, at)
	if err != nil {
		return Response{}, err
	}
	// An answer missing a requested overlay can still change once the
	// overlay's product is published, so it is never pinned.
	resp.Final = final(p.now(), at, *cand, resp) && overlaysDrawn(r, resp)
	return resp, nil
}

// final reports whether the archive leg's answer can no longer change
// (issue #51, Response.Final): at is past the live window, the served scan
// is complete, and the listing it came from held a later volume. Past the
// live window a past at always resolves to the same scan; inside it the
// answer can still move as discovery and the History listing catch up, and
// a chunk-set render gives way to the archive object's (at= design §4.3,
// F4). Supersession comes from the listing, never a live call, which the
// archive leg does not make (at= design §7, test 4); a later volume on the
// next UTC day is not listed, and the answer is then not final.
func final(now, at time.Time, cand scan.Ref, resp Response) bool {
	if now.Sub(at) <= liveWindow || !cand.Superseded {
		return false
	}
	// A listed ref's completeness is the decoded one, except an archive
	// object's, which only the file tells (at= design §4.4).
	if cand.Archive {
		return resp.Metadata.Complete
	}
	return cand.Complete
}

// serveLive is the live edge (at= design §4.3 step 2): the newest ref N, got
// as a request without at gets it, is served as such a request serves it when
// it started at or before at; otherwise the newest volume the require
// ladder's History listing holds before N, complete or not, is served when it
// started in the window. done is false when neither applies and the archive
// leg is next. A listing error is returned, never fallen through: the archive
// may not hold that volume yet, so the archive could serve the one before it.
func (p *Pipeline) serveLive(ctx context.Context, r Request, srcName string, src Source, rend Renderer, site sites.Site, product, format string, opts scan.RenderOptions, minDBZ float64, at time.Time) (resp Response, done bool, err error) {
	n, err := p.newestRef(ctx, srcName, src, site, product, format, opts, r.MinDBZ, r.Tilt)
	if err != nil || n == nil {
		return Response{}, false, err
	}
	w := atWindow(at)
	if !n.ScanTime.After(at) {
		switch {
		case !w.contains(n.ScanTime):
			err = &scan.Error{Code: scan.NoRecentScan, Detail: windowMissDetail(srcName, site, w)}
		case r.Require == "":
			resp, err = p.serveNewest(ctx, r, srcName, src, rend, site, product, *n, opts, minDBZ, format, w)
		default:
			resp, err = p.serveRequire(ctx, r, srcName, src, rend, site, product, *n, opts, minDBZ, format, w)
		}
		return resp, true, err
	}
	refs, err := p.stepBackListing(ctx, srcName, src, site, product, *n)
	if err != nil {
		return Response{}, true, err
	}
	prev := previousIn(refs, *n, w)
	if prev == nil {
		return Response{}, false, nil
	}
	resp, err = p.serveCandidate(ctx, r, srcName, src, rend, site, *prev, opts, minDBZ, format, at)
	return resp, true, err
}

// previousIn is the newest listed ref inside w that is not newest's snapshot,
// complete or not, or nil. Once newest exists the volume before it is final,
// and an aborted one is still the volume under way at at.
func previousIn(refs []scan.Ref, newest scan.Ref, w window) *scan.Ref {
	for i := range slices.Backward(refs) {
		if !sameSnapshot(refs[i], newest) && w.contains(refs[i].ScanTime) {
			picked := refs[i]
			picked.Locator = slices.Clone(picked.Locator) // callers never share the memo's slice
			return &picked
		}
	}
	return nil
}

// serveCandidate is step 5: serve ref under the request's own options and
// floor, then judge require on what was served. It never uses tryRung, whose
// skip of decode failures on incomplete refs would turn an undecodable archive
// volume's 502 into a 404. There is no ladder below a historical candidate.
func (p *Pipeline) serveCandidate(ctx context.Context, r Request, srcName string, src Source, rend Renderer, site sites.Site, ref scan.Ref, opts scan.RenderOptions, minDBZ float64, format string, at time.Time) (Response, error) {
	resp, err := p.serveRef(ctx, r, src, rend, ref, opts, minDBZ, format)
	if err != nil {
		return Response{}, err
	}
	if r.Require == "" {
		return resp, nil
	}
	// A NotModified answer met require when it was first served: its
	// validator names the require (see Response.Validator).
	if !resp.NotModified && !r.Require.Passes(resp.Metadata.Complete, resp.Spans360) {
		return Response{}, &scan.Error{Code: scan.NoRecentScan, Detail: requireMissDetail(srcName, site, r.Require, atWindow(at))}
	}
	p.m.RequireServed(srcName, string(r.Require), "at") //nolint:contextcheck // the instruments record under their own background context
	return resp, nil
}

// newestIn is the archive/listing leg (at= design §4.3 step 3): the source's
// newest scan in w, under its own single flight keyed by target and at, with
// an at slot, a discovery slot and the service root context. Nothing is
// memoised: a past window's answer is fetched again, and an error is never
// reused.
func (p *Pipeline) newestIn(ctx context.Context, source string, src Source, site sites.Site, product string, w window) (*scan.Ref, error) {
	k := discKey{source: source, site: site.Code, product: product}
	ch := p.group.DoChan(atFlightPrefix+k.String()+"|"+w.notAfter.Format(time.RFC3339), func() (any, error) { //nolint:contextcheck // the flight runs under the service root context, never a caller's (design §6.1)
		return guard(func() (any, error) {
			fctx, cancel := context.WithTimeout(p.root, discoveryTimeout)
			defer cancel()
			if err := p.atSlotsAcquire(fctx); err != nil {
				return nil, err
			}
			defer p.atSlotsRelease()
			started := time.Now()
			ref, err := src.Fetcher.NewestIn(fctx, site, product, w.notBefore, w.notAfter)
			p.m.DiscoveryDuration(source, time.Since(started))
			return ref, err
		})
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		ref, _ := res.Val.(*scan.Ref)
		return ref, nil
	case <-ctx.Done():
		return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("at: %w", ctx.Err())}
	}
}

// atSlotsAcquire takes an at slot, then a discovery slot, both within ctx, so
// at listings never hold more than maxConcurrentAtListings discovery slots.
func (p *Pipeline) atSlotsAcquire(ctx context.Context) error {
	select {
	case p.atSlots <- struct{}{}:
	case <-ctx.Done():
		return &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("at: %w", ctx.Err())}
	}
	select {
	case p.discSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		<-p.atSlots
		return &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("at: %w", ctx.Err())}
	}
}

// atSlotsRelease gives back the slots atSlotsAcquire took.
func (p *Pipeline) atSlotsRelease() {
	<-p.discSlots
	<-p.atSlots
}
