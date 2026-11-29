package httpretry

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTransport is a stub RoundTripper that returns a scripted sequence of
// (resp, err) pairs.
type fakeTransport struct {
	calls    atomic.Int32
	scripted []roundTripResult
}

type roundTripResult struct {
	statusCode int
	body       string
	err        error
}

func (f *fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	idx := int(f.calls.Add(1)) - 1
	if idx >= len(f.scripted) {
		// Out of script: fail loudly so the test sees the unexpected call.
		return nil, errors.New("fakeTransport: more calls than scripted")
	}
	r := f.scripted[idx]
	if r.err != nil {
		return nil, r.err
	}
	return &http.Response{
		StatusCode: r.statusCode,
		Body:       io.NopCloser(strings.NewReader(r.body)),
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

func newRequest(ctx context.Context, t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/x", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	return req
}

// fast returns a Transport with test-speed backoff and no per-attempt
// deadline. There is no MaxAttempts: the table is the only source of the
// count.
func fast(base http.RoundTripper) *Transport {
	return &Transport{
		Base:           base,
		InitialBackoff: 1 * time.Millisecond,
		MaxBackoff:     1 * time.Millisecond,
	}
}

// Design §6.2's table, row by row, including the default row and 504.
func TestAttemptsFor_EveryRowOfTheTable(t *testing.T) {
	cases := []struct {
		name   string
		status int
		err    error
		want   int
	}{
		{"400_unknown_site_unsupported_is_deterministic", 400, nil, 1},
		{"404_no_recent_scan_is_deterministic", 404, nil, 1},
		{"502_decode_failed_replays_the_same_bytes_within_the_discovery_TTL", 502, nil, 1},
		{"503_queue_full_gets_2,_not_4_—_4_defeats_fail-fast", 503, nil, 2},
		{"500_internal_gets_4", 500, nil, 4},
		{"408_is_transient", 408, nil, 4},
		{"429_is_transient", 429, nil, 4},
		{"504_is_DROPPED_from_the_stock_retryable_set", 504, nil, 1},
		{"200_terminates", 200, nil, 1},
		{"default_row:_301", 301, nil, 1},
		{"default_row:_401", 401, nil, 1},
		{"default_row:_403", 403, nil, 1},
		{"default_row:_501", 501, nil, 1},
		{"default_row:_505", 505, nil, 1},
		{"network_error_is_transient", 0, errors.New("connection refused"), 4},
		{"scheme_mismatch_is_deterministic", 0, http.ErrSchemeMismatch, 1},
		{"an_HTTPS_client_answered_in_plain_HTTP_is_deterministic", 0,
			tls.RecordHeaderError{RecordHeader: [5]byte{'H', 'T', 'T', 'P', '/'}}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var resp *http.Response
			if tc.err == nil {
				resp = &http.Response{StatusCode: tc.status}
			}
			if got := attemptsFor(resp, tc.err); got != tc.want {
				t.Errorf("attemptsFor(status=%d, err=%v) = %d, want %d", tc.status, tc.err, got, tc.want)
			}
		})
	}
	if got := attemptsFor(nil, nil); got != 1 {
		t.Errorf("attemptsFor(nil, nil) = %d, want 1", got)
	}
}

// An integer Retry-After is honoured as sent, and never beyond maxBackoff. The
// two absurd rows are the ones that matter: seconds-to-nanoseconds overflows
// int64 just above 9223372036, and a wrapped product is NEGATIVE, which min()
// keeps and the timer treats as "retry now".
func TestBackoffFor_HonoursAnIntegerRetryAfterUpToTheCap(t *testing.T) {
	cases := []struct {
		name       string
		header     string
		maxBackoff time.Duration
		want       time.Duration
	}{
		{"an_integer_is_honoured_as_sent", "2", 30 * time.Second, 2 * time.Second},
		{"zero_means_retry_now", "0", 30 * time.Second, 0},
		{"exactly_the_cap_is_honoured", "30", 30 * time.Second, 30 * time.Second},
		{"above_the_cap_is_capped", "120", 30 * time.Second, 30 * time.Second},
		{"a_sub-second_cap_still_caps_a_whole_second", "1", 500 * time.Millisecond, 500 * time.Millisecond},
		{"the_first_value_whose_nanoseconds_overflow_is_capped", "9223372037", 30 * time.Second, 30 * time.Second},
		{"the_largest_int64_is_capped", "9223372036854775807", 30 * time.Second, 30 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{"Retry-After": []string{tc.header}}}
			got := backoffFor(1, 1*time.Second, tc.maxBackoff, resp)
			if got != tc.want {
				t.Errorf("backoffFor(Retry-After: %s, max %v) = %v, want %v", tc.header, tc.maxBackoff, got, tc.want)
			}
		})
	}
}

// A Retry-After that is not a non-negative integer of seconds is ignored, and
// the wait is the jittered exponential one: uniform in [0, initial) on the
// first retry. Every header here would land outside that range if it were
// honoured, so a wait inside it means the header was not used.
func TestBackoffFor_IgnoresARetryAfterItCannotUse(t *testing.T) {
	const initial = 1 * time.Second
	cases := []struct {
		name   string
		header string
	}{
		{"negative", "-5"},
		{"fractional", "20.5"},
		{"an_HTTP-date", "Wed, 21 Oct 2015 07:28:00 GMT"},
		{"beyond_int64", "99999999999999999999"},
		{"not_a_number", "soon"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{"Retry-After": []string{tc.header}}}
			got := backoffFor(1, initial, 30*time.Second, resp)
			if got < 0 || got >= initial {
				t.Errorf("backoffFor(Retry-After: %s) = %v, want the jittered wait in [0, %v)", tc.header, got, initial)
			}
		})
	}
}

// Mixed sequences use the budget of the response that just arrived: after
// attempt n with response r, retry iff n < attemptsFor(r). Design §6.2 rule 3.
func TestRoundTrip_MixedSequencesUseTheBudgetOfTheLastResponse(t *testing.T) {
	cases := []struct {
		name     string
		script   []int
		wantCall int
	}{
		{"503_then_500s_runs_to_four", []int{503, 500, 500, 500}, 4},
		{"500_then_503_stops_at_two", []int{500, 503}, 2},
		{"500,500,503_stops_at_three", []int{500, 500, 503}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scripted := make([]roundTripResult, len(tc.script))
			for i, s := range tc.script {
				scripted[i] = roundTripResult{statusCode: s}
			}
			stub := &fakeTransport{scripted: scripted}
			resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if got := stub.calls.Load(); int(got) != tc.wantCall {
				t.Errorf("got %d calls, want %d", got, tc.wantCall)
			}
			if resp.StatusCode != tc.script[tc.wantCall-1] {
				t.Errorf("surfaced status %d, want the last response %d", resp.StatusCode, tc.script[tc.wantCall-1])
			}
		})
	}
}

func TestRoundTrip_SuccessOnFirstAttempt(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 200, body: "ok"},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Errorf("got status %d, want 200", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 1 {
		t.Errorf("got %d calls, want 1", got)
	}
}

// A 500 is retried within the table's budget. The script is all-500 on
// purpose: [503, 502, 200] would stop at the 502, because a 502 is terminal
// and a 503 allows only one retry.
func TestRoundTrip_RetriesOn500ThenSucceeds(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 500, body: "internal"},
		{statusCode: 500, body: "internal"},
		{statusCode: 200, body: "ok"},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Errorf("got status %d, want 200", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 3 {
		t.Errorf("got %d calls, want 3", got)
	}
}

// The budget comes from the table, not from a field: 500 allows 4 attempts,
// and the last response is what the caller sees.
func TestRoundTrip_GivesUpAfterTheTableBudget(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 500}, {statusCode: 500}, {statusCode: 500}, {statusCode: 500},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 500 {
		t.Errorf("got status %d, want 500 (last response surfaced)", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 4 {
		t.Errorf("got %d calls, want exactly 4 (capped by the table)", got)
	}
}

func TestRoundTrip_RetriesOnNetworkErrorThenSucceeds(t *testing.T) {
	netErr := errors.New("connection refused")
	stub := &fakeTransport{scripted: []roundTripResult{
		{err: netErr},
		{err: netErr},
		{statusCode: 200, body: "ok"},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Errorf("got status %d, want 200", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 3 {
		t.Errorf("got %d calls, want 3", got)
	}
}

func TestRoundTrip_DoesNotRetryOn4xx(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 404, body: "not found"},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 404 {
		t.Errorf("got status %d, want 404", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 1 {
		t.Errorf("got %d calls, want 1 (4xx must not retry)", got)
	}
}

func TestRoundTrip_HonorsContextCancellation(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 500}, {statusCode: 500}, {statusCode: 500}, {statusCode: 500},
	}}
	tr := &Transport{
		Base:           stub,
		InitialBackoff: 200 * time.Millisecond, // long enough to observe cancel
		MaxBackoff:     200 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	resp, err := tr.RoundTrip(newRequest(ctx, t))
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	// Fewer than 4 calls, because ctx was canceled mid-backoff.
	if got := stub.calls.Load(); got >= 4 {
		t.Errorf("got %d calls, want fewer than 4 (context cancellation should short-circuit)", got)
	}
}

func TestRoundTrip_PerAttemptTimeoutRetriesAfterSlowAttempt(t *testing.T) {
	// First attempt sleeps past the per-attempt timeout; second attempt
	// returns immediately. The retry loop should give the second attempt
	// its own clock and succeed.
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
				return
			}
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	client := &http.Client{Transport: &Transport{
		Base:              http.DefaultTransport,
		InitialBackoff:    1 * time.Millisecond,
		MaxBackoff:        5 * time.Millisecond,
		PerAttemptTimeout: 50 * time.Millisecond,
	}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Errorf("body = %q, want ok", body)
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Errorf("elapsed = %v, want <300ms (per-attempt timeout failed to scope)", elapsed)
	}
	if got := n.Load(); got != 2 {
		t.Errorf("server saw %d calls, want 2 (1 slow + 1 fast)", got)
	}
}

// A per-attempt deadline surfaces as a network error, which the table gives
// 4 attempts.
func TestRoundTrip_PerAttemptTimeoutGivesUpAfterTheBudget(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := &http.Client{Transport: &Transport{
		Base:              http.DefaultTransport,
		InitialBackoff:    1 * time.Millisecond,
		MaxBackoff:        5 * time.Millisecond,
		PerAttemptTimeout: 30 * time.Millisecond,
	}}
	// Backstop: the client has no Timeout by design, so a regression in the
	// per-attempt deadline would hang until go test's own timeout. The
	// backstop is WithCancel plus AfterFunc, NOT WithTimeout: a deadline here
	// would surface as context.DeadlineExceeded and satisfy the assertion
	// below, turning the regression into a false pass. Cancellation surfaces
	// as context.Canceled, which fails it.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer time.AfterFunc(20*time.Second, cancel).Stop()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err == nil {
		t.Fatal("got no error, want one after all attempts time out")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
	if got := requests.Load(); got != 4 {
		t.Errorf("server saw %d requests, want 4 (the table gives a network error four attempts)", got)
	}
}

func TestRoundTrip_PerAttemptTimeoutBodyReadableAfterReturn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Larger than any socket buffer: a body that fits in one is already
		// in the client's memory when RoundTrip returns, so cancelling the
		// per-attempt context early could not truncate it.
		_, _ = w.Write(bytes.Repeat([]byte("x"), 1<<20))
	}))
	defer srv.Close()

	tr := &Transport{
		Base:              http.DefaultTransport,
		InitialBackoff:    1 * time.Millisecond,
		MaxBackoff:        5 * time.Millisecond,
		PerAttemptTimeout: 1 * time.Second,
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(body) != 1<<20 {
		t.Errorf("read %d bytes, want %d", len(body), 1<<20)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestRoundTrip_ParentCancelStopsRetriesNotPerAttempt(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 500}, {statusCode: 500}, {statusCode: 500}, {statusCode: 500},
	}}
	tr := &Transport{
		Base:              stub,
		InitialBackoff:    200 * time.Millisecond,
		MaxBackoff:        200 * time.Millisecond,
		PerAttemptTimeout: 1 * time.Second,
	}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	resp, err := tr.RoundTrip(newRequest(ctx, t))
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// End-to-end against a real httptest server: EOF, then 500, then success.
func TestRoundTrip_EndToEndRecoversAlternatingFailures(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch n.Add(1) {
		case 1:
			// Simulate EOF mid-response: hijack the conn and close it.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("server: hijacker not available")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
		case 2:
			http.Error(w, "internal", http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	client := &http.Client{
		Transport: &Transport{
			Base:           http.DefaultTransport,
			InitialBackoff: 1 * time.Millisecond,
			MaxBackoff:     5 * time.Millisecond,
		},
		Timeout: 2 * time.Second,
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Errorf("got body %q, want %q", body, "ok")
	}
	if got := n.Load(); got != 3 {
		t.Errorf("got %d server calls, want 3 (1 EOF + 1 500 + 1 success)", got)
	}
}

// roundTripFunc adapts a function to http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// http.NoBody must reach the base transport as http.NoBody. Buffering it
// would hand net/http a non-nil body with no GetBody, which switches off the
// standard library's transparent retry on a stale keep-alive connection and
// spends one of this transport's attempts instead.
func TestRoundTrip_NoBodyIsNotBuffered(t *testing.T) {
	var seen io.ReadCloser
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Body
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("ok")),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})
	resp, err := fast(base).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if seen != http.NoBody {
		t.Errorf("base transport saw body %T, want http.NoBody untouched", seen)
	}
}

// closedErrBody is an empty body whose Read fails once it has been closed.
type closedErrBody struct{ closed bool }

func (b *closedErrBody) Read([]byte) (int, error) {
	if b.closed {
		return 0, errors.New("read after close")
	}
	return 0, io.EOF
}

func (b *closedErrBody) Close() error { b.closed = true; return nil }

// bodyReadingTransport reads the request body, as a real base transport does.
type bodyReadingTransport struct{}

func (bodyReadingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		if _, err := io.ReadAll(req.Body); err != nil {
			return nil, err
		}
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       http.NoBody,
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

func TestEmptyNonNoBodyIsReplayed(t *testing.T) {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://example.test/x", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Body = &closedErrBody{}
	resp, err := fast(bodyReadingTransport{}).RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip with an empty, present body: %v", err)
	}
	_ = resp.Body.Close()
}

// With Attempts nil the transport keeps the design's §6.2 table: 500 gets 4
// attempts and 503 gets 2, exactly as before the hook existed.
func TestAttemptsNilKeepsDefaultTable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   int32
	}{
		{"500_gets_four", 500, 4},
		{"503_gets_two", 503, 2},
		{"404_gets_one", 404, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &fakeTransport{}
			for range 4 {
				stub.scripted = append(stub.scripted, roundTripResult{statusCode: tc.status})
			}
			tr := fast(stub)
			if tr.Attempts != nil {
				t.Fatal("fast() must leave Attempts nil")
			}
			resp, err := tr.RoundTrip(newRequest(t.Context(), t))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			_ = resp.Body.Close()
			if got := stub.calls.Load(); got != tc.want {
				t.Errorf("calls = %d, want %d", got, tc.want)
			}
		})
	}
}

// A non-nil Attempts replaces the table.
func TestAttemptsOverridesTable(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{{statusCode: 404}, {statusCode: 404}, {statusCode: 200}}}
	tr := fast(stub)
	tr.Attempts = func(resp *http.Response, _ error) int {
		if resp != nil && resp.StatusCode == 404 {
			return 3
		}
		return 1
	}
	resp, err := tr.RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || stub.calls.Load() != 3 {
		t.Errorf("status %d after %d calls, want 200 after 3", resp.StatusCode, stub.calls.Load())
	}
}

func TestIsSchemeMismatch(t *testing.T) {
	plain := tls.RecordHeaderError{RecordHeader: [5]byte{'H', 'T', 'T', 'P', '/'}}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"network_error", errors.New("connection refused"), false},
		{"http_answer_to_https", plain, true},
		{"errschememismatch", http.ErrSchemeMismatch, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsSchemeMismatch(tc.err); got != tc.want {
				t.Errorf("IsSchemeMismatch(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
