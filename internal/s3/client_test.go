package s3

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

const (
	testBucket = "secret-bucket-name"
	testKey    = "2026/11/29/KTLX/secret-key-object"
)

func newTestClient(t *testing.T, h http.Handler) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(testBucket, "us-east-1", WithBaseURL(srv.URL))
}

func TestProbeSendsMaxKeysOne(t *testing.T) {
	var query atomic.Value
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query.Store(r.URL.Query())
		_, _ = fmt.Fprint(w, `<ListBucketResult></ListBucketResult>`)
	}))
	if err := c.Probe(t.Context()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	q, _ := query.Load().(url.Values)
	if got := q["max-keys"]; len(got) != 1 || got[0] != "1" {
		t.Errorf("max-keys = %v, want [1]", got)
	}
	if got := q["list-type"]; len(got) != 1 || got[0] != "2" {
		t.Errorf("list-type = %v, want [2]", got)
	}
}

func TestRetriesSlowDown(t *testing.T) {
	var n atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `<Error><Code>SlowDown</Code></Error>`)
			return
		}
		_, _ = fmt.Fprint(w, `<ListBucketResult></ListBucketResult>`)
	}))
	if err := c.Probe(t.Context()); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if got := n.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestPersistentFailureIsInternalWithoutLeak(t *testing.T) {
	var n atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `<Error><Code>InternalError</Code></Error>`)
	}))
	_, err := c.Get(t.Context(), testKey)
	if err == nil {
		t.Fatal("Get: want error")
	}
	if got := n.Load(); got != 3 {
		t.Errorf("requests = %d, want 3", got)
	}
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.Internal {
		t.Fatalf("err = %v, want scan.Error with Internal", err)
	}
	//nolint:tricorder // errstrcmp: the message text is the contract under test (no bucket or key on the wire)
	if msg := err.Error(); strings.Contains(msg, testBucket) || strings.Contains(msg, testKey) || strings.Contains(msg, "KTLX") {
		t.Errorf("error leaks bucket or key: %q", msg)
	}
	var re *ResponseError
	if !errors.As(err, &re) || re.Status != 500 || re.Code != "InternalError" {
		t.Errorf("cause = %+v, want 500 InternalError", re)
	}
}

func TestNoRetryOn404(t *testing.T) {
	var n atomic.Int32
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `<Error><Code>NoSuchKey</Code></Error>`)
	}))
	_, err := c.Get(t.Context(), testKey)
	var re *ResponseError
	if !errors.As(err, &re) || re.Status != 404 || re.Code != "NoSuchKey" {
		t.Fatalf("err = %v, want ResponseError 404 NoSuchKey", err)
	}
	if got := n.Load(); got != 1 {
		t.Errorf("requests = %d, want 1", got)
	}
}

func TestGetReturnsBody(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+testKey {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = fmt.Fprint(w, "payload")
	}))
	b, err := c.Get(t.Context(), testKey)
	if err != nil || string(b) != "payload" {
		t.Fatalf("Get = %q, %v", b, err)
	}
}

func TestNetworkFailureCauseHasNoLocation(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host := ln.Addr().String()
	_ = ln.Close()
	c := New(testBucket, "us-east-1", WithBaseURL("http://"+host))
	_, err = c.Get(t.Context(), testKey)
	if err == nil {
		t.Fatal("Get: want error")
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		msg := e.Error() //nolint:tricorder // errstrcmp: the message text is the contract under test (no location in the cause chain)
		for _, secret := range []string{host, testBucket, "us-east-1", testKey, "KTLX"} {
			if strings.Contains(msg, secret) {
				t.Errorf("%T leaks %q: %q", e, secret, msg)
			}
		}
	}
	if _, ok := errors.AsType[*TransportError](err); !ok {
		t.Errorf("err = %v, want a *TransportError cause", err)
	}
}

func TestContextCancellationStaysDetectable(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Get(ctx, testKey); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled in the chain", err)
	}
}
