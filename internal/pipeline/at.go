package pipeline

import (
	"context"
	"fmt"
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
	w := atWindow(at)
	cand, err := p.newestIn(ctx, srcName, src, site, product, w)
	if err != nil {
		return Response{}, err
	}
	// A source that broke its contract is held to the window too.
	if cand == nil || !w.contains(cand.ScanTime) {
		return Response{}, &scan.Error{Code: scan.NoRecentScan, Detail: windowMissDetail(srcName, site, w)}
	}
	return p.serveCandidate(ctx, r, srcName, src, rend, site, *cand, opts, minDBZ, format, at)
}

// serveCandidate is step 5: serve ref under the request's own options and
// floor, then judge require on what was served. It never uses tryRung, whose
// skip of decode failures on incomplete refs would turn an undecodable archive
// volume's 502 into a 404. There is no ladder below a historical candidate.
func (p *Pipeline) serveCandidate(ctx context.Context, r Request, srcName string, src Source, rend Renderer, site sites.Site, ref scan.Ref, opts scan.RenderOptions, minDBZ float64, format string, at time.Time) (Response, error) {
	resp, err := p.serveRef(ctx, src, rend, ref, opts, minDBZ, format)
	if err != nil {
		return Response{}, err
	}
	if r.Require == "" {
		return resp, nil
	}
	if !r.Require.Passes(resp.Metadata.Complete, resp.Spans360) {
		return Response{}, &scan.Error{Code: scan.NoRecentScan, Detail: requireMissDetail(srcName, site, r.Require, atWindow(at))}
	}
	p.m.RequireServed(srcName, string(r.Require), "at") //nolint:contextcheck // the instruments record under their own background context
	return resp, nil
}

// newestIn is the archive/listing leg (at= design §4.3 step 3): the source's
// newest scan in w, under its own single flight keyed by target and at, with
// a discovery slot and the service root context. Nothing is memoised: a past
// window's answer is fetched again, and an error is never reused.
func (p *Pipeline) newestIn(ctx context.Context, source string, src Source, site sites.Site, product string, w window) (*scan.Ref, error) {
	k := discKey{source: source, site: site.Code, product: product}
	ch := p.group.DoChan(atFlightPrefix+k.String()+"|"+w.notAfter.Format(time.RFC3339), func() (any, error) { //nolint:contextcheck // the flight runs under the service root context, never a caller's (design §6.1)
		return guard(func() (any, error) {
			fctx, cancel := context.WithTimeout(p.root, discoveryTimeout)
			defer cancel()
			select {
			case p.discSlots <- struct{}{}:
				defer func() { <-p.discSlots }()
			case <-fctx.Done():
				return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("at: %w", fctx.Err())}
			}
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
