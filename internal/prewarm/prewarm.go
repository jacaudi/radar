package prewarm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// Outcome label values of radar_prewarm_total (design §6.9).
const (
	outcomePublished   = "published"
	outcomeUnchanged   = "unchanged"
	outcomeInFlight    = "in_flight"
	outcomeSkippedBusy = "skipped_busy"
	outcomeNoScan      = "no_scan"
	outcomeError       = "error"
)

// Pipeline is what the poller needs of the render pipeline;
// *pipeline.Pipeline satisfies it.
type Pipeline interface {
	// Discover finds the newest scan privately, bypassing the shared cache.
	Discover(ctx context.Context, source string, site sites.Site, product string) (*scan.Ref, error)
	// Status reports whether ref is cached for format, whether an on-demand
	// render of it is in flight, and whether the cached sweep spans 360°.
	Status(ref scan.Ref, format string) (cached, inFlight, spans360 bool)
	// RenderIdle renders only when the queue is completely idle; rendered is
	// false when it declined.
	RenderIdle(ctx context.Context, ref scan.Ref, format string) (rendered, spans360 bool, err error)
	// Record confirms target t at time at and, when published is true, makes
	// ref the target's published scan.
	Record(t config.Target, ref *scan.Ref, at time.Time, published bool)
}

// Recorder receives the poller's observations.
type Recorder interface {
	Prewarm(site, source, format, outcome string)
	Error(t config.Target, err error)
}

// state is what the poller remembers about one target: its last published
// scan, when that render started and whether its sweep covered 360°.
type state struct {
	published   *scan.Ref
	renderStart time.Time
	spans360    bool
}

// poller is Run's working state.
type poller struct {
	p           Pipeline
	products    map[string]string
	minRerender time.Duration
	rec         Recorder
	now         func() time.Time
}

// Run polls targets until ctx is done and then returns nil; it returns an error
// only for invalid arguments. products maps a source to its default product.
// Every interval (measured from the start of the previous cycle) each target is
// visited in turn; a cycle that overruns the interval is followed at once by the
// next, and cycles never overlap. minRerender is the least time between renders
// of a target whose scan only grew.
func Run(ctx context.Context, p Pipeline, targets []config.Target, products map[string]string, interval, minRerender time.Duration, rec Recorder, now func() time.Time) error {
	return run(ctx, p, targets, products, interval, minRerender, rec, now, time.After)
}

func run(ctx context.Context, p Pipeline, targets []config.Target, products map[string]string, interval, minRerender time.Duration, rec Recorder, now func() time.Time, after func(time.Duration) <-chan time.Time) error {
	if err := validate(p, targets, products, interval, minRerender, rec, now); err != nil {
		return err
	}
	pl := &poller{p: p, products: products, minRerender: minRerender, rec: rec, now: now}
	states := make([]state, len(targets))
cycles:
	for ctx.Err() == nil {
		start := now()
		for i, t := range targets {
			if err := pl.poll(ctx, t, &states[i]); err != nil {
				break cycles // ctx ended mid-poll
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-after(max(interval-now().Sub(start), 0)):
		}
	}
	return nil //nolint:nilerr // the poll error is ctx's own: ending the context is the clean shutdown Run promises, not a failure
}

func validate(p Pipeline, targets []config.Target, products map[string]string, interval, minRerender time.Duration, rec Recorder, now func() time.Time) error {
	switch {
	case p == nil:
		return errors.New("prewarm: nil pipeline")
	case rec == nil:
		return errors.New("prewarm: nil recorder")
	case now == nil:
		return errors.New("prewarm: nil clock")
	case interval <= 0:
		return fmt.Errorf("prewarm: interval must be positive, got %v", interval)
	case minRerender < 0:
		return fmt.Errorf("prewarm: minimum re-render time must not be negative, got %v", minRerender)
	case len(targets) == 0:
		return errors.New("prewarm: no targets")
	}
	for _, t := range targets {
		if _, ok := products[t.Source]; !ok {
			return fmt.Errorf("prewarm: no default product for source %q", t.Source)
		}
	}
	return nil
}

// poll runs design §6.9 steps 1–5 for one target. It returns ctx's error when
// ctx ended during the poll (the caller stops), and nil otherwise: any other
// failure is reported to the recorder and the target is retried next cycle.
func (pl *poller) poll(ctx context.Context, t config.Target, st *state) error {
	report := func(outcome string) { pl.rec.Prewarm(t.Site.Code, t.Source, t.Format, outcome) }
	fail := func(err error) error {
		if ctx.Err() == nil { // on shutdown the failure is the cancellation
			report(outcomeError)
			pl.rec.Error(t, err)
		}
		return ctx.Err()
	}

	ref, err := pl.p.Discover(ctx, t.Source, t.Site, pl.products[t.Source])
	if err != nil {
		return fail(err)
	}
	if ref == nil {
		report(outcomeNoScan)
		return nil
	}
	if !shouldRender(st, ref, pl.now(), pl.minRerender) {
		// The published scan is still the newest: confirm it. A changed scan
		// is confirmed only by publishing it (design §6.9 step 1), so a
		// pre-render that keeps failing lets the published entry lapse and
		// on-demand requests discover normally.
		pl.p.Record(t, ref, pl.now(), false)
		report(outcomeUnchanged)
		return nil
	}

	cached, inFlight, spans360 := pl.p.Status(*ref, t.Format)
	renderStart := pl.now()
	switch {
	case cached:
		renderStart = st.renderStart // the poller started no render
	case inFlight:
		report(outcomeInFlight)
		return nil
	default:
		rendered, spans, err := pl.p.RenderIdle(ctx, *ref, t.Format)
		if err != nil {
			return fail(err)
		}
		if !rendered {
			report(outcomeSkippedBusy)
			return nil
		}
		spans360 = spans
	}
	pl.p.Record(t, ref, pl.now(), true)
	cp := *ref
	*st = state{published: &cp, renderStart: renderStart, spans360: spans360}
	report(outcomePublished)
	return nil
}

// shouldRender applies step 2 relative to the target's last published scan.
func shouldRender(st *state, ref *scan.Ref, at time.Time, minRerender time.Duration) bool {
	last := st.published
	switch {
	case last == nil, ref.Identity != last.Identity:
		return true
	case ref.Complete && !last.Complete:
		return true
	case len(ref.Locator) > len(last.Locator):
		// The locator grew: more Level II chunks arrived for the same volume.
		return !st.spans360 || at.Sub(st.renderStart) >= minRerender
	}
	return false
}
