package pipeline

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/jacaudi/radar"
	"github.com/jacaudi/radar/internal/cache"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/scan"
)

// eventually polls cond until it holds. It sleeps only between polls of a
// condition another goroutine will reach; the outcome never depends on timing.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !cond() {
		t.Fatalf("timed out waiting for %s", what)
	}
}

// settled fails the test if goroutines started since before do not wind down.
func settled(t *testing.T, before int) {
	t.Helper()
	eventually(t, "goroutines to wind down", func() bool { return runtime.NumGoroutine() <= before })
}

// defaultKey is the cache key of the default-options request for ref.
func defaultKey(pt *parts, ref scan.Ref, format string) string {
	return cacheKey(ref, format, scan.DefaultRenderOptions(), pt.cfg.GeoJSONMinDBZ)
}

func discoverRef(t *testing.T, pt *parts) scan.Ref {
	t.Helper()
	site, _ := radar.Lookup("ATX")
	ref, err := pt.p.Discover(t.Context(), "l2", site, testProduct)
	if err != nil || ref == nil {
		t.Fatalf("Discover: %v %v", ref, err)
	}
	return *ref
}

// blockDownload makes Download signal entered once and then wait for release.
func blockDownload(pt *parts) (entered <-chan struct{}, release func()) {
	in := make(chan struct{})
	out := make(chan struct{})
	var once sync.Once
	pt.l2.set(func(f *fakeFetcher) {
		f.onDownload = func() {
			once.Do(func() { close(in) })
			<-out
		}
	})
	return in, sync.OnceFunc(func() { close(out) })
}

type served struct {
	resp Response
	err  error
}

func serveAsync(ctx context.Context, p *Pipeline, r Request) <-chan served {
	ch := make(chan served, 1)
	go func() {
		resp, err := p.Serve(ctx, r)
		ch <- served{resp, err}
	}()
	return ch
}

func TestSingleFlightLeaderDisconnect(t *testing.T) {
	pt := newParts(t)
	ref := discoverRef(t, pt)
	key := defaultKey(pt, ref, "png")
	before := runtime.NumGoroutine()
	entered, release := blockDownload(pt)
	defer release()

	ctxA, cancelA := context.WithCancel(t.Context())
	a := serveAsync(ctxA, pt.p, req())
	<-entered // admitted, inside the flight
	b := serveAsync(t.Context(), pt.p, req())
	eventually(t, "the second caller to join", func() bool { return pt.p.flights.waiters(key) == 2 })

	cancelA()
	got := <-a
	if got.err == nil {
		t.Fatal("the disconnected caller got a response")
	}
	wantCode(t, got.err, scan.Internal) // admitted by then
	release()
	gotB := <-b
	if gotB.err != nil {
		t.Fatalf("second caller: %v", gotB.err)
	}
	if string(gotB.resp.Payload) != "PNGDATA" {
		t.Errorf("payload = %q", gotB.resp.Payload)
	}
	if n := pt.png.calls.Load(); n != 1 {
		t.Errorf("renderer calls = %d, want 1", n)
	}
	if n := pt.l2.download.Load(); n != 1 {
		t.Errorf("downloads = %d, want 1", n)
	}
	settled(t, before)
}

// TestSingleFlightJoinAfterLastLeaves has the last waiter of a flight that has
// not been admitted leave while a new caller joins: the newcomer must never be
// handed the cancelled flight's context error.
func TestSingleFlightJoinAfterLastLeaves(t *testing.T) {
	f := newFlights()
	before := runtime.NumGoroutine()
	for i := range 1000 {
		proceed := make(chan struct{})
		run := func(ctx context.Context, _ func()) (Response, error) {
			select {
			case <-ctx.Done():
				return Response{}, ctx.Err()
			case <-proceed:
				return Response{Payload: []byte("ok")}, nil
			}
		}
		flA, _ := f.join(t.Context(), "k", time.Minute, run)
		var wg sync.WaitGroup
		var flB *flight
		var chB <-chan singleflight.Result
		wg.Go(func() { f.leave("k", flA) })
		wg.Go(func() { flB, chB = f.join(t.Context(), "k", time.Minute, run) })
		wg.Wait()
		close(proceed)
		res := <-chB
		if res.Err != nil {
			t.Errorf("iteration %d: the new caller got %v", i, res.Err)
		}
		f.leave("k", flB)
	}
	if n := f.size(); n != 0 {
		t.Errorf("%d flights left in the map", n)
	}
	settled(t, before)
}

func TestFlightDeadlineEndsTheFlight(t *testing.T) {
	f := newFlights()
	fl, ch := f.join(t.Context(), "k", 20*time.Millisecond, func(ctx context.Context, _ func()) (Response, error) {
		<-ctx.Done()
		return Response{}, ctx.Err()
	})
	res := <-ch
	if !errors.Is(res.Err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want deadline exceeded", res.Err)
	}
	f.leave("k", fl)
	if n := f.size(); n != 0 {
		t.Errorf("%d flights left in the map", n)
	}
}

func TestContextErrorsBecomeInternalEnvelopes(t *testing.T) {
	for name, in := range map[string]error{
		"deadline": context.DeadlineExceeded,
		"canceled": context.Canceled,
		"wrapped":  errors.Join(errors.New("x"), context.DeadlineExceeded),
	} {
		t.Run(name, func(t *testing.T) {
			se := wantCode(t, envelope(in), scan.Internal)
			if se.Detail != "request deadline exceeded" {
				t.Errorf("detail = %q", se.Detail)
			}
		})
	}
	typed := &scan.Error{Code: scan.DecodeFailed, Detail: "bad"}
	if got := envelope(typed); !errors.Is(got, typed) {
		t.Errorf("a typed error was rewritten: %v", got)
	}
}

func TestCancelBeforeWorkerOnly(t *testing.T) {
	t.Run("last_waiter_leaves_while_waiting_for_admission", func(t *testing.T) {
		pt := newPartsQ(t, 1, 2)
		ref := discoverRef(t, pt)
		key := defaultKey(pt, ref, "png")
		before := runtime.NumGoroutine()
		hold, err := pt.queue.Admit(t.Context()) // the only worker
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		a := serveAsync(ctx, pt.p, req())
		eventually(t, "the flight to queue", func() bool { return pt.queue.Depth() >= 2 })
		cancel()
		wantCode(t, (<-a).err, scan.QueueFull)
		// The flight was cancelled: it gives its slot back and does no work.
		eventually(t, "the cancelled flight to leave the queue", func() bool { return pt.queue.Depth() == 1 })
		eventually(t, "the flight to be gone", func() bool { return !pt.p.flights.has(key) })
		hold()
		if n := pt.l2.download.Load(); n != 0 {
			t.Errorf("downloads = %d, want 0", n)
		}
		if cached, _, _ := pt.p.Status(ref, "png"); cached {
			t.Error("a cancelled flight filled the cache")
		}
		settled(t, before)
	})
	t.Run("last_waiter_leaves_while_holding_a_worker", func(t *testing.T) {
		pt := newPartsQ(t, 1, 2)
		ref := discoverRef(t, pt)
		entered, release := blockDownload(pt)
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		a := serveAsync(ctx, pt.p, req())
		<-entered
		cancel()
		wantCode(t, (<-a).err, scan.Internal)
		release()
		// The render finished for nobody and filled the cache: a retry hits.
		eventually(t, "the abandoned render to fill the cache", func() bool {
			cached, _, _ := pt.p.Status(ref, "png")
			return cached
		})
		if resp := mustServe(t, pt.p, req()); !resp.CacheHit {
			t.Error("the retry missed the cache")
		}
		if n := pt.png.calls.Load(); n != 1 {
			t.Errorf("renderer calls = %d, want 1", n)
		}
	})
}

func TestCacheRecheckAfterAdmission(t *testing.T) {
	pt := newPartsQ(t, 1, 2)
	ref := discoverRef(t, pt)
	key := defaultKey(pt, ref, "png")
	hold, err := pt.queue.Admit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a := serveAsync(t.Context(), pt.p, req())
	eventually(t, "the flight to queue", func() bool { return pt.queue.Depth() >= 2 })
	// Something else renders the same key while the flight waits.
	pt.cache.Set(key, cache.Entry{Payload: []byte("OTHER"), MediaType: "image/png", Metadata: scan.Metadata{}})
	hold()
	got := <-a
	if got.err != nil {
		t.Fatal(got.err)
	}
	if string(got.resp.Payload) != "OTHER" || !got.resp.CacheHit {
		t.Errorf("resp = %q hit=%v, want the cached payload as a hit", got.resp.Payload, got.resp.CacheHit)
	}
	if n := pt.l2.download.Load(); n != 0 {
		t.Errorf("downloads = %d, want 0", n)
	}
	if n := pt.png.calls.Load(); n != 0 {
		t.Errorf("renders = %d, want 0", n)
	}
}

func TestCallerDeadlineCodes(t *testing.T) {
	t.Run("before_admission_is_queue_full", func(t *testing.T) {
		pt := newPartsQ(t, 1, 2)
		hold, err := pt.queue.Admit(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer hold()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		_, err = pt.p.Serve(ctx, req())
		wantCode(t, err, scan.QueueFull)
	})
	t.Run("after_admission_is_internal_and_the_cache_fills", func(t *testing.T) {
		pt := newParts(t)
		ref := discoverRef(t, pt)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		pt.l2.set(func(f *fakeFetcher) { f.onDownload = func() { <-ctx.Done() } }) // outlast the caller
		_, err := pt.p.Serve(ctx, req())
		se := wantCode(t, err, scan.Internal)
		if se.Detail != "request deadline exceeded" {
			t.Errorf("detail = %q", se.Detail)
		}
		eventually(t, "the flight to fill the cache", func() bool {
			cached, _, _ := pt.p.Status(ref, "png")
			return cached
		})
	})
}

func TestRenderIdleWhenBusy(t *testing.T) {
	pt := newParts(t)
	ref := discoverRef(t, pt)
	entered, release := blockDownload(pt)
	defer release()
	a := serveAsync(t.Context(), pt.p, req())
	<-entered // an on-demand render is admitted
	rendered, _, err := pt.p.RenderIdle(t.Context(), ref, "png")
	if err != nil || rendered {
		t.Fatalf("RenderIdle while busy = %v, %v; want false, nil", rendered, err)
	}
	if n := pt.l2.download.Load(); n != 1 {
		t.Errorf("downloads = %d, want only the on-demand one", n)
	}
	release()
	if got := <-a; got.err != nil {
		t.Fatal(got.err)
	}
}

func TestRenderIdleRenders(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.rays = 720 })
	ref := discoverRef(t, pt)
	rendered, spans, err := pt.p.RenderIdle(t.Context(), ref, "png")
	if err != nil || !rendered || !spans {
		t.Fatalf("RenderIdle = %v %v %v, want true true nil", rendered, spans, err)
	}
	if cached, _, s := pt.p.Status(ref, "png"); !cached || !s {
		t.Errorf("Status = cached %v spans360 %v", cached, s)
	}
	if got := pt.queue.Busy(); got != 0 {
		t.Errorf("workers busy after RenderIdle = %d", got)
	}
	// The default-options request is now a hit.
	if resp := mustServe(t, pt.p, req()); !resp.CacheHit {
		t.Error("Serve missed what RenderIdle cached")
	}
	if _, _, err := pt.p.RenderIdle(t.Context(), ref, "nope"); err == nil {
		t.Error("an unknown format was accepted")
	} else {
		wantCode(t, err, scan.Unsupported)
	}
}

func TestRenderIdleCacheRecheck(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.rays = 720 })
	ref := discoverRef(t, pt)
	pt.cache.Set(defaultKey(pt, ref, "png"), cache.Entry{Payload: []byte("X"), MediaType: "image/png", Spans360: true})
	rendered, spans, err := pt.p.RenderIdle(t.Context(), ref, "png")
	if err != nil || !rendered || !spans {
		t.Fatalf("RenderIdle = %v %v %v, want true true nil", rendered, spans, err)
	}
	if n := pt.l2.download.Load(); n != 0 {
		t.Errorf("downloads = %d, want 0", n)
	}
}

func TestStatusInFlight(t *testing.T) {
	pt := newParts(t)
	ref := discoverRef(t, pt)
	entered, release := blockDownload(pt)
	defer release()
	a := serveAsync(t.Context(), pt.p, req())
	<-entered
	if cached, inFlight, _ := pt.p.Status(ref, "png"); cached || !inFlight {
		t.Errorf("Status during a render = cached %v inFlight %v, want false true", cached, inFlight)
	}
	if _, inFlight, _ := pt.p.Status(ref, "geojson"); inFlight {
		t.Error("another format reported in flight")
	}
	release()
	<-a
	eventually(t, "the flight to end", func() bool {
		cached, inFlight, _ := pt.p.Status(ref, "png")
		return cached && !inFlight
	})
}

func TestDiscoveryFlightLeaderDisconnect(t *testing.T) {
	// The discovery flight already runs under the service root context with
	// its own deadline and callers that select on their own ctx (Task 24), so
	// a leaving caller cannot cancel it. It holds no worker, so the
	// cancel-when-empty half of the waiter protocol does not apply.
	pt := newParts(t, func(c *config.Config) { c.DiscoveryTTL = 30 * time.Second })
	before := runtime.NumGoroutine()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	pt.l2.set(func(f *fakeFetcher) {
		f.onLatest = func() {
			once.Do(func() { close(entered) })
			<-release
		}
	})
	ctxA, cancelA := context.WithCancel(t.Context())
	a := serveAsync(ctxA, pt.p, req())
	<-entered
	b := serveAsync(t.Context(), pt.p, req())
	cancelA()
	if got := <-a; got.err == nil {
		t.Fatal("the disconnected caller got a response")
	}
	close(release)
	gotB := <-b
	if gotB.err != nil {
		t.Fatalf("second caller: %v", gotB.err)
	}
	if string(gotB.resp.Payload) != "PNGDATA" {
		t.Errorf("payload = %q", gotB.resp.Payload)
	}
	if n := pt.l2.latest.Load(); n != 1 {
		t.Errorf("Latest calls = %d, want 1", n)
	}
	settled(t, before)
}

const secret = "panic-secret-value"

// boom is the injected panic.
func boom() { panic(secret) } //nolint:tricorder // the test injects a panic into a flight to prove it is contained

func TestPanicInAFlightBecomesInternal(t *testing.T) {
	cases := map[string]func(pt *parts){
		"latest":   func(pt *parts) { pt.l2.set(func(f *fakeFetcher) { f.onLatest = boom }) },
		"download": func(pt *parts) { pt.l2.set(func(f *fakeFetcher) { f.onDownload = boom }) },
		"render":   func(pt *parts) { pt.png.onRender = boom },
	}
	for name, arm := range cases {
		t.Run(name, func(t *testing.T) {
			pt := newParts(t)
			arm(pt)
			_, err := pt.p.Serve(t.Context(), req())
			se := wantCode(t, err, scan.Internal)
			if strings.Contains(se.Detail, secret) {
				t.Errorf("the panic value leaked into %q", se.Detail)
			}
			if name == "latest" {
				pt.l2.set(func(f *fakeFetcher) { f.onLatest = nil })
			} else {
				pt.l2.set(func(f *fakeFetcher) { f.onDownload = nil })
				pt.png.onRender = nil
			}
			// The flight is gone: the next request runs normally.
			mustServe(t, pt.p, req())
		})
	}
}

// Shutdown of the poller (its context) after admission must not abandon the
// pre-render: it runs under the service root context with the render deadline.
func TestRenderIdleSurvivesPollerContextCancel(t *testing.T) {
	pt := newParts(t)
	ref := discoverRef(t, pt)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pt.l2.set(func(f *fakeFetcher) { f.onDownload = cancel }) // the poller stops mid-render
	rendered, _, err := pt.p.RenderIdle(ctx, ref, "png")
	if err != nil || !rendered {
		t.Fatalf("RenderIdle = %v, %v; want true, nil", rendered, err)
	}
	if cached, _, _ := pt.p.Status(ref, "png"); !cached {
		t.Error("the completed pre-render was not cached")
	}
}
