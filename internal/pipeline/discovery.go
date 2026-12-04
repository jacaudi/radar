package pipeline

import (
	"context"
	"fmt"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

const (
	// discoveryTimeout bounds one shared discovery flight (design §6.1).
	discoveryTimeout = 30 * time.Second
	// liveWindow is how far before now an at may be for the live path (the
	// newest ref and the require ladder's History listing) to be consulted
	// before the archive: it covers two volumes plus the archive's lag
	// (at= design §4.2).
	liveWindow = 30 * time.Minute
	// staleTTL is how long a Level II "stale" fallback result is cached, so a
	// radar down for maintenance costs one full search per 10 minutes rather
	// than one per DISCOVERY_TTL_SECONDS (design §6.2).
	staleTTL = 10 * time.Minute
	// maxConcurrentDiscoveries bounds the on-demand discovery flights that run
	// upstream at once across all keys; further flights wait for a slot within
	// their own deadline.
	maxConcurrentDiscoveries = 8
	// maxConcurrentAtListings bounds the at= archive listings that hold a
	// discovery slot at once, so newest-scan discovery and the require
	// step-back always reach the rest (maxConcurrentDiscoveries -
	// maxConcurrentAtListings).
	maxConcurrentAtListings = 4
)

// discKey identifies one discovery: the source name, the 3-char site code and
// the product. Only validated products are ever keyed, so the cache and the
// flight group are bounded by the sites and products that exist.
type discKey struct{ source, site, product string }

func (k discKey) String() string { return k.source + "|" + k.site + "|" + k.product }

// discovered is a cached discovery result, a nil ref included, with the TTL it
// was stored under.
type discovered struct {
	ref *scan.Ref
	at  time.Time
	ttl time.Duration
}

// discover is the TTL-cached, single-flighted discovery behind Serve. Callers
// share one flight per key; the flight runs under the service root context
// with its own deadline, so one caller leaving never cancels the others, and
// a result nobody waits for still fills the cache.
func (p *Pipeline) discover(ctx context.Context, source string, src Source, site sites.Site, product string) (*scan.Ref, error) {
	key := discKey{source: source, site: site.Code, product: product}
	if ref, ok := p.cachedDiscovery(key); ok {
		return ref, nil
	}
	ch := p.group.DoChan(key.String(), func() (any, error) { //nolint:contextcheck // the flight runs under the service root context, never a caller's (design §6.1)
		// Re-check: a flight that finished while this caller was between its
		// miss and the group may already have filled the entry.
		if ref, ok := p.cachedDiscovery(key); ok {
			return ref, nil
		}
		return guard(func() (any, error) {
			fctx, cancel := context.WithTimeout(p.root, discoveryTimeout)
			defer cancel()
			select {
			case p.discSlots <- struct{}{}:
				defer func() { <-p.discSlots }()
			case <-fctx.Done():
				return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("discovery: %w", fctx.Err())}
			}
			ref, err := p.latest(fctx, source, src, site, product)
			if err != nil {
				return nil, err
			}
			p.storeDiscovery(key, ref)
			return ref, nil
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
		return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("discovery: %w", ctx.Err())}
	}
}

// latest runs one discovery and accounts for it: the duration, and a fallback
// to the counter and the hook.
func (p *Pipeline) latest(ctx context.Context, source string, src Source, site sites.Site, product string) (*scan.Ref, error) {
	started := time.Now()
	ref, err := src.Fetcher.Latest(ctx, site, product)
	p.m.DiscoveryDuration(source, time.Since(started)) //nolint:contextcheck // the instruments record under their own background context
	if err != nil {
		return nil, err
	}
	if ref != nil && ref.Fallback != "" {
		p.m.DiscoveryFallback(source, ref.Fallback) //nolint:contextcheck // the instruments record under their own background context
		if p.hook != nil {
			p.hook(source, site.Code, ref.Fallback)
		}
	}
	return ref, nil
}

func (p *Pipeline) cachedDiscovery(key discKey) (*scan.Ref, bool) {
	if p.cfg.DiscoveryTTL <= 0 {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	hit, ok := p.disc[key]
	if !ok || p.now().Sub(hit.at) >= hit.ttl {
		return nil, false
	}
	return hit.ref, true
}

func (p *Pipeline) storeDiscovery(key discKey, ref *scan.Ref) {
	ttl := p.cfg.DiscoveryTTL
	if ttl <= 0 {
		return
	}
	if ref != nil && ref.Fallback == scan.FallbackStale {
		ttl = staleTTL
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.disc[key] = discovered{ref: ref, at: p.now(), ttl: ttl}
}

// Discover runs one discovery for the poller, which must never share or fill
// the on-demand cache (design §6.9). It counts and hooks a fallback exactly as
// an on-demand discovery does, and is bounded by its own timeout. A radar that
// answers with a stale fallback is remembered privately for staleTTL, so a
// radar down for maintenance costs one full search per 10 minutes rather than
// one per poll cycle (design §6.2 step 6).
func (p *Pipeline) Discover(ctx context.Context, source string, site sites.Site, product string) (*scan.Ref, error) {
	src, err := p.resolveSource(source)
	if err != nil {
		return nil, err
	}
	key := discKey{source: source, site: site.Code, product: product}
	if ref, ok := p.memoisedStale(key); ok {
		return ref, nil
	}
	ctx, cancel := context.WithTimeout(ctx, p.pollTimeout)
	defer cancel()
	ref, err := p.latest(ctx, source, src, site, product)
	if err != nil {
		return nil, envelope(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ref != nil && ref.Fallback == scan.FallbackStale {
		p.pollMemo[key] = discovered{ref: ref, at: p.now(), ttl: staleTTL}
	} else {
		delete(p.pollMemo, key)
	}
	return ref, nil
}

// memoisedStale returns the poller's remembered stale-fallback result for key
// while it is younger than staleTTL.
func (p *Pipeline) memoisedStale(key discKey) (*scan.Ref, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	hit, ok := p.pollMemo[key]
	if !ok || p.now().Sub(hit.at) >= hit.ttl {
		return nil, false
	}
	return hit.ref, true
}
