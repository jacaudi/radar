package pipeline

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/prewarm"
)

// nopRecorder discards the poller's observations.
type nopRecorder struct{ errs atomic.Int32 }

func (*nopRecorder) Prewarm(_, _, _, _ string)    {}
func (r *nopRecorder) Error(config.Target, error) { r.errs.Add(1) }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !cond() {
		t.Fatalf("never reached: %s", what)
	}
}

// TestPublishedScanLapsesWhenPreRenderCannotKeepUp is design anti-goal §2: when
// the scan changes and the pre-render keeps being declined, the poller must not
// keep confirming the old published scan; once the staleness bound passes, a
// default request discovers the new scan instead of serving the frozen one.
func TestPublishedScanLapsesWhenPreRenderCannotKeepUp(t *testing.T) {
	pt := newParts(t, withTarget(atxL2PNG))
	ctx := t.Context()
	done := make(chan error, 1)
	go func() {
		done <- prewarm.Run(ctx, pt.p, []config.Target{atxL2PNG}, map[string]string{"l2": testProduct}, 5*time.Millisecond, 0, &nopRecorder{}, pt.clock.Now)
	}()
	waitFor(t, "first scan published", func() bool { return len(pt.p.PublishedAges(pt.clock.Now())) == 1 })

	// The radar moves on while every worker slot is taken, so RenderIdle declines.
	release, err := pt.queue.Admit(ctx)
	if err != nil {
		t.Fatalf("Admit: %v", err)
	}
	defer release()
	pt.l2.set(func(f *fakeFetcher) { f.identity = "vol-2" })
	base := pt.l2.latest.Load()
	pt.clock.advance(pt.p.stalenessBound() + time.Second)
	// Two full discoveries after the advance: the poller has seen vol-2 at the
	// advanced time and declined to render it.
	waitFor(t, "two polls after the advance", func() bool { return pt.l2.latest.Load() >= base+3 })

	mustServe(t, pt.p, req())
	if got := pt.l2.lastDownloaded().Identity; got != "vol-2" {
		t.Errorf("a default request rendered %q, want the newly discovered vol-2: the published scan was frozen", got)
	}
}
