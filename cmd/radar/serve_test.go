package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.events, ",")
}

func loopback(t *testing.T) net.Listener {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestShutdownSequence(t *testing.T) {
	var draining atomic.Bool
	started := make(chan struct{})
	finish := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) {
		if draining.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-finish
		_, _ = io.WriteString(w, "done")
	})
	apiLn, adminLn := loopback(t), loopback(t)
	apiURL := "http://" + apiLn.Addr().String()

	var events eventLog
	sleeping := make(chan struct{})
	resume := make(chan struct{})
	var slept time.Duration
	pollerStopped := make(chan struct{})
	rootCancelled := make(chan struct{})

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	p := serveParams{
		API:             mux,
		APIListener:     apiLn,
		Admin:           http.NewServeMux(),
		AdminListener:   adminLn,
		Drain:           func() { draining.Store(true); events.add("drain") },
		DrainWait:       time.Second,
		ShutdownTimeout: 5 * time.Second,
		Sleep: func(d time.Duration) {
			slept = d
			events.add("sleep")
			close(sleeping)
			<-resume
		},
		Background: []func(context.Context) error{func(ctx context.Context) error {
			<-ctx.Done()
			events.add("poller-cancelled")
			close(pollerStopped)
			return nil
		}},
		CancelRoot: sync.OnceFunc(func() { events.add("root-cancelled"); close(rootCancelled) }),
	}
	done := make(chan error, 1)
	go func() { done <- serve(ctx, p) }()

	if code, _ := get(t, apiURL+"/ready"); code != http.StatusOK {
		t.Fatalf("/ready before shutdown = %d, want 200", code)
	}
	type result struct {
		code int
		body string
	}
	slow := make(chan result, 1)
	go func() {
		code, body := get(t, apiURL+"/slow")
		slow <- result{code, body}
	}()
	<-started

	stop() // stands in for SIGTERM
	<-sleeping
	if code, _ := get(t, apiURL+"/ready"); code != http.StatusServiceUnavailable {
		t.Errorf("/ready while draining = %d, want 503 with the listener still open", code)
	}
	select {
	case <-pollerStopped:
		t.Fatal("the poller was cancelled during the drain wait")
	default:
	}
	close(resume)
	<-pollerStopped
	select {
	case <-rootCancelled:
		t.Fatal("the root context was cancelled with a request still in flight")
	default:
	}
	close(finish)
	if r := <-slow; r.code != http.StatusOK || r.body != "done" {
		t.Errorf("in-flight request = %d %q, want 200 done", r.code, r.body)
	}
	if err := <-done; err != nil {
		t.Fatalf("serve = %v, want nil", err)
	}
	<-rootCancelled
	if got, want := events.all(), "drain,sleep,poller-cancelled,root-cancelled"; got != want {
		t.Errorf("events = %q, want %q", got, want)
	}
	if slept != time.Second {
		t.Errorf("drain wait = %v, want 1s", slept)
	}
	dialer := net.Dialer{Timeout: time.Second}
	if c, err := dialer.DialContext(t.Context(), "tcp", apiLn.Addr().String()); err == nil {
		_ = c.Close()
		t.Error("the API listener is still accepting after shutdown")
	}
}

// TestShutdownBoundedByRootWork: a background loop busy with work that runs
// under the service root context (a pre-render) does not hold the process past
// the drain wait plus the shutdown timeout; the root is cancelled once the
// servers have stopped.
func TestShutdownBoundedByRootWork(t *testing.T) {
	rootCtx, cancelRoot := context.WithCancel(context.WithoutCancel(t.Context()))
	defer cancelRoot()
	busy := make(chan struct{})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	apiLn, adminLn := loopback(t), loopback(t)
	go func() {
		done <- serve(ctx, serveParams{
			API: http.NewServeMux(), APIListener: apiLn,
			Admin: http.NewServeMux(), AdminListener: adminLn,
			Drain: func() {}, Sleep: func(time.Duration) {},
			ShutdownTimeout: time.Second, CancelRoot: cancelRoot,
			Background: []func(context.Context) error{func(context.Context) error {
				close(busy)
				<-rootCtx.Done() // ignores the poller context, like a running pre-render
				return nil
			}},
		})
	}()
	<-busy
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return: root-context work outlived the shutdown bound")
	}
}

func TestServeReturnsServerFailure(t *testing.T) {
	apiLn, adminLn := loopback(t), loopback(t)
	if err := apiLn.Close(); err != nil { // Serve on a closed listener fails at once
		t.Fatal(err)
	}
	var rootCancelled atomic.Bool
	err := serve(t.Context(), serveParams{
		API: http.NewServeMux(), APIListener: apiLn,
		Admin: http.NewServeMux(), AdminListener: adminLn,
		Drain: func() {}, Sleep: func(time.Duration) {},
		ShutdownTimeout: time.Second, CancelRoot: func() { rootCancelled.Store(true) },
	})
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("serve = %v, want the listener error", err)
	}
	if !rootCancelled.Load() {
		t.Error("the root context must be cancelled on failure too")
	}
}

// buildFrom wires the service from a fake environment, as serveCommand does.
func buildFrom(t *testing.T, env map[string]string) serveParams {
	t.Helper()
	cfg, err := loadConfig(lookupFrom(env), 2)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	p, err := build(t.Context(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return p
}

func status(t *testing.T, h http.Handler, path string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))
	return rec.Code
}

// TestBuildRoutes pins what build exposes where: the API handler serves
// /health and never /metrics, the admin handler serves /metrics, the
// background loops are the readiness monitor plus the poller only when there
// are prewarm targets, and the handler deadline leaves the API server's write
// timeout five seconds to answer (design §6.1, §7).
func TestBuildRoutes(t *testing.T) {
	t.Run("without_targets", func(t *testing.T) {
		p := buildFrom(t, nil)
		if got := status(t, p.API, "/health"); got != http.StatusOK {
			t.Errorf("API /health = %d, want 200", got)
		}
		if got := status(t, p.API, "/metrics"); got != http.StatusNotFound {
			t.Errorf("API /metrics = %d, want 404", got)
		}
		if got := status(t, p.Admin, "/metrics"); got != http.StatusOK {
			t.Errorf("admin /metrics = %d, want 200", got)
		}
		if got := len(p.Background); got != 1 {
			t.Errorf("background loops = %d, want 1 (the readiness monitor)", got)
		}
		if want := apiWriteTimeout - 5*time.Second; p.HandlerDeadline != want {
			t.Errorf("handler deadline = %v, want %v", p.HandlerDeadline, want)
		}
	})
	t.Run("with_a_prewarm_target", func(t *testing.T) {
		p := buildFrom(t, map[string]string{"PREWARM_TARGETS": "TLX:l2:png"})
		if got := len(p.Background); got != 2 {
			t.Errorf("background loops = %d, want 2 (monitor and poller)", got)
		}
	})
}

// TestBuildWiresTheLevel3TiltCatalogue: build hands the pipeline the Level
// III catalogue, so a tilt past reflectivity's six is refused, by name,
// before any listing (issue #47).
func TestBuildWiresTheLevel3TiltCatalogue(t *testing.T) {
	p := buildFrom(t, nil)
	rec := httptest.NewRecorder()
	p.API.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/scan/TLX?source=l3&tilt=7", http.NoBody))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "tilt must be 1 to 6 for l3 product N0B (N0B NAB N1B NBB N2B N3B)") {
		t.Errorf("status %d, body %.200q", rec.Code, rec.Body.String())
	}
}

// TestBuildWiresTheStormTrackOverlay: the service names storm_tracks and
// storm_track_history among the overlays a request may ask for (issue #49). An unknown name is refused
// before any discovery, so no network is needed.
func TestBuildWiresTheStormTrackOverlay(t *testing.T) {
	p := buildFrom(t, nil)
	rec := httptest.NewRecorder()
	p.API.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/scan/KTLX?overlay=bogus", http.NoBody))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "[prob_severe storm_track_history storm_tracks]") {
		t.Errorf("status %d, body %s; want 400 listing [prob_severe storm_track_history storm_tracks]", rec.Code, rec.Body.String())
	}
}

// TestBuildWiresTheProbSevereOverlay: prob_severe is an overlay a request
// may ask for, and prob_min is accepted only with it (issue #50); both are
// refused before any discovery, so no network is needed.
func TestBuildWiresTheProbSevereOverlay(t *testing.T) {
	p := buildFrom(t, nil)
	rec := httptest.NewRecorder()
	p.API.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/scan/KTLX?overlay=storm_tracks&prob_min=30", http.NoBody))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "[prob_min] needs overlay=prob_severe") {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.String())
	}
}
