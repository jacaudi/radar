package pipeline

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// Overlay finds and loads one overlay drawn over a scan, such as the storm
// tracks of issue #49. One overlay may answer to several names, each a part
// of what it can draw (storm_tracks and storm_track_history): they share one
// Match and one Load. A new overlay is a new implementation registered with
// WithOverlay, and a member of scan.Overlays its renderers draw.
type Overlay interface {
	// Match returns the overlay object to draw over the scan ref, or nil when
	// there is none. Its Identity is part of the payload's cache key, so a
	// match that changes (a product published later) is drawn again. The
	// answer must depend only on the ref's site and ScanTime: the pipeline
	// memoises it on those, for DISCOVERY_TTL, across sources and products.
	Match(ctx context.Context, ref scan.Ref) (*scan.Ref, error)
	// Load downloads and decodes the matched object into its member of dst,
	// drawing the parts names asks for (the requested names of this overlay,
	// sorted), and returns one status per name, in that order.
	Load(ctx context.Context, m scan.Ref, names []string, dst *scan.Overlays) ([]scan.OverlayStatus, error)
}

// overlayEntry is a registered overlay name: the overlay, and the family it
// shares a match with (the first name it was registered under).
type overlayEntry struct {
	ov     Overlay
	family string
}

// WithOverlay registers ov under names, the overlay query parameter's values
// that ask for it; a request naming several of them matches and loads ov
// once. Register each overlay once.
func WithOverlay(ov Overlay, names ...string) Option {
	return func(p *Pipeline) {
		if p.overlays == nil {
			p.overlays = make(map[string]overlayEntry)
		}
		for _, n := range names {
			p.overlays[n] = overlayEntry{ov: ov, family: names[0]}
		}
	}
}

// OverlayNames lists the configured overlays, sorted: the valid values of
// the overlay parameter.
func (p *Pipeline) OverlayNames() []string { return slices.Sorted(maps.Keys(p.overlays)) }

// overlayNames validates the requested overlay names and returns them
// sorted and without repeats, so the same set always makes the same cache
// key. None requested is nil.
func (p *Pipeline) overlayNames(names []string) ([]string, error) {
	for _, n := range names {
		if _, ok := p.overlays[n]; !ok {
			return nil, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("overlay must be a comma-separated list of %v", p.OverlayNames())}
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	return slices.Compact(slices.Sorted(slices.Values(names))), nil
}

// overlayRequest validates r's overlay names, sorting them and dropping
// repeats, and the options of its overlays, which move into the render
// options: the track limit needs a storm-track overlay, the ProbSevere
// threshold the ProbSevere overlay.
func (p *Pipeline) overlayRequest(r *Request) error {
	names, err := p.overlayNames(r.Overlays)
	if err != nil {
		return err
	}
	r.Overlays = names
	if r.TrackLimit != nil {
		if !slices.Contains(names, scan.OverlayStormTracks) && !slices.Contains(names, scan.OverlayStormTrackHistory) {
			return &scan.Error{Code: scan.Unsupported, Detail: "[track_limit] needs overlay=storm_tracks or storm_track_history"}
		}
		r.Opts.TrackLimit = *r.TrackLimit
	}
	if r.ProbMin != nil {
		if !slices.Contains(names, scan.OverlayProbSevere) {
			return &scan.Error{Code: scan.Unsupported, Detail: "[prob_min] needs overlay=prob_severe"}
		}
		r.Opts.ProbMin = *r.ProbMin
	}
	return nil
}

// overlayMatch is one requested overlay family, the names of it requested
// (sorted) and the object it matched for a scan; ref is nil when there was
// none.
type overlayMatch struct {
	names []string
	ov    Overlay
	ref   *scan.Ref
}

// overlayKey is the cache-key part of the matched overlays: each requested
// name and the identity its overlay matched, "-" for none. It is empty when
// no overlay was requested, so such a request keeps today's key and
// validator.
func overlayKey(ms []overlayMatch) string {
	var b strings.Builder
	for _, m := range ms {
		id := "-"
		if m.ref != nil {
			id = m.ref.Identity
		}
		for _, n := range m.names {
			fmt.Fprintf(&b, "|o%s=%s", n, id)
		}
	}
	return b.String()
}

// matchOverlays matches each requested overlay family to the scan ref, once
// however many of its names were requested. names is sorted, so the
// families come in the order of their first requested name.
func (p *Pipeline) matchOverlays(ctx context.Context, names []string, ref scan.Ref) ([]overlayMatch, error) {
	var out []overlayMatch
	at := map[string]int{} // family → index in out
	for _, n := range names {
		e := p.overlays[n]
		if i, ok := at[e.family]; ok {
			out[i].names = append(out[i].names, n)
			continue
		}
		m, err := p.matchOverlay(ctx, e.family, e.ov, ref)
		if err != nil {
			return nil, err
		}
		at[e.family] = len(out)
		out = append(out, overlayMatch{names: []string{n}, ov: e.ov, ref: m})
	}
	return out, nil
}

// overlayDiscKey identifies one overlay match: the overlay family, the site
// and the scan's start time.
type overlayDiscKey struct {
	name, site string
	scanTime   time.Time
}

func (k overlayDiscKey) String() string {
	return "overlay|" + k.name + "|" + k.site + "|" + k.scanTime.UTC().Format(time.RFC3339Nano)
}

// matchOverlay is the TTL-cached, single-flighted Match of one overlay for
// one scan, run as a discovery is: under the service root context, its own
// deadline and a discovery slot. The memo expires with DISCOVERY_TTL, so a
// product published after the scan is found within one TTL.
func (p *Pipeline) matchOverlay(ctx context.Context, name string, ov Overlay, ref scan.Ref) (*scan.Ref, error) {
	key := overlayDiscKey{name: name, site: ref.Site.Code, scanTime: ref.ScanTime}
	if m, ok := p.cachedOverlayMatch(key); ok {
		return m, nil
	}
	ch := p.group.DoChan(key.String(), func() (any, error) { //nolint:contextcheck // the flight runs under the service root context, never a caller's (design §6.1)
		// Re-check: a flight that finished while this caller was between its
		// miss and the group may already have filled the entry.
		if m, ok := p.cachedOverlayMatch(key); ok {
			return m, nil
		}
		return guard(func() (any, error) {
			fctx, cancel := context.WithTimeout(p.root, discoveryTimeout)
			defer cancel()
			select {
			case p.discSlots <- struct{}{}:
				defer func() { <-p.discSlots }()
			case <-fctx.Done():
				return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("overlay: %w", fctx.Err())}
			}
			m, err := ov.Match(fctx, ref)
			if err != nil {
				return nil, err
			}
			p.storeOverlayMatch(key, m)
			return m, nil
		})
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		m, _ := res.Val.(*scan.Ref)
		return m, nil
	case <-ctx.Done():
		return nil, &scan.Error{Code: scan.Internal, Detail: deadlineDetail, Err: fmt.Errorf("overlay: %w", ctx.Err())}
	}
}

func (p *Pipeline) cachedOverlayMatch(key overlayDiscKey) (*scan.Ref, bool) {
	if p.cfg.DiscoveryTTL <= 0 {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	hit, ok := p.ovMatch[key]
	if !ok || p.now().Sub(hit.at) >= hit.ttl {
		return nil, false
	}
	return hit.ref, true
}

// storeOverlayMatch memoises m and drops the expired entries, so the memo
// holds at most the matches of one TTL: at= requests key it by scan time,
// which has no other bound.
func (p *Pipeline) storeOverlayMatch(key overlayDiscKey, m *scan.Ref) {
	ttl := p.cfg.DiscoveryTTL
	if ttl <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if p.ovMatch == nil {
		p.ovMatch = make(map[overlayDiscKey]discovered)
	}
	maps.DeleteFunc(p.ovMatch, func(_ overlayDiscKey, d discovered) bool { return now.Sub(d.at) >= d.ttl })
	p.ovMatch[key] = discovered{ref: m, at: now, ttl: ttl}
}

// overlayError marks a failure to load an overlay, so the require ladder
// never reads an overlay's decode failure as the scan's (tryRung). It
// unwraps to the overlay's own error, whose code the request fails with.
type overlayError struct{ err error }

func (e *overlayError) Error() string { return e.err.Error() }
func (e *overlayError) Unwrap() error { return e.err }

// overlaysDrawn reports whether resp drew every overlay r asked for. An
// answer without the statuses (a NotModified that rendered nothing) cannot
// tell, and counts as not drawn.
func overlaysDrawn(r Request, resp Response) bool {
	if len(r.Overlays) == 0 {
		return true
	}
	if len(resp.Metadata.Overlays) != len(r.Overlays) {
		return false
	}
	for _, st := range resp.Metadata.Overlays {
		if !st.Drawn {
			return false
		}
	}
	return true
}

// settledStatuses copies out what the statuses point at in the render's
// overlays (StormTracks.Shown, ProbSevere.InView and ProbSevere.Shown, which
// the renderer sets), once the render is done, so the cached metadata holds
// values, not pointers into the render's input.
func settledStatuses(sts []scan.OverlayStatus) []scan.OverlayStatus {
	settle := func(p *int) *int {
		if p == nil {
			return nil
		}
		n := *p
		return &n
	}
	for i, s := range sts {
		sts[i].Shown = settle(s.Shown)
		sts[i].Objects = settle(s.Objects)
	}
	return sts
}

// loadOverlays loads every matched overlay into opts and returns the
// metadata's statuses, in name order; nil when none was requested. Each
// requested name of an overlay that matched nothing is reported as not
// drawn.
func loadOverlays(ctx context.Context, ms []overlayMatch, opts *scan.RenderOptions) ([]scan.OverlayStatus, error) {
	if len(ms) == 0 {
		return nil, nil
	}
	out := make([]scan.OverlayStatus, 0, len(ms))
	for _, m := range ms {
		if m.ref == nil {
			for _, n := range m.names {
				out = append(out, scan.OverlayStatus{Name: n})
			}
			continue
		}
		sts, err := m.ov.Load(ctx, *m.ref, m.names, &opts.Overlays)
		if err != nil {
			return nil, &overlayError{err: err}
		}
		out = append(out, sts...)
	}
	slices.SortStableFunc(out, func(a, b scan.OverlayStatus) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
