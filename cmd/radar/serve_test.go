package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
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
		CancelRoot: func() { events.add("root-cancelled"); close(rootCancelled) },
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
