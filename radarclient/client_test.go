package radarclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testEnvelope = `{"site":"TLX","icao":"KTLX","source":"l2","product":"base_reflectivity",` +
	`"requested_product":"base_reflectivity","format":"png","scan_time":"2026-09-22T17:04:31Z",` +
	`"elevation_deg":0.5,"vcp":212,"bbox":null,"data_age_seconds":12.5,"complete":true,` +
	`"service_version":"test"}`

var testPayload = []byte("\x89PNG\r\n\x1a\nnot-really-a-png")

// recorder captures what the handler saw. The handler runs on the server's
// goroutine and the assertions run on the test's, so every field is behind
// the mutex — without it `go test -race` reports a data race the moment
// anyone adds the flag.
type recorder struct {
	mu    sync.Mutex
	calls int
	query string
	ua    string
	path  string
}

func (r *recorder) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.query = req.URL.RawQuery
	r.ua = req.Header.Get("User-Agent")
	r.path = req.URL.Path
}

func (r *recorder) snapshot() (calls int, query, ua, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, r.query, r.ua, r.path
}

// payloadServer answers /v1/scan/* under whichever encoding was asked for,
// with the same payload bytes either way.
func payloadServer(t *testing.T, rec *recorder) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.Header().Set("X-Radar-Metadata", testEnvelope)
		if r.URL.Query().Get("encoding") == "base64" {
			w.Header().Set("Content-Type", "application/json")
			body := map[string]any{
				"data":     base64.StdEncoding.EncodeToString(testPayload),
				"metadata": json.RawMessage(testEnvelope),
			}
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testPayload)
	}))
}

func newTestClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: baseURL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestNew_RejectsAnEmptyBaseURL(t *testing.T) {
	_, err := New(Config{})
	if err == nil {
		t.Fatal("New accepted an empty BaseURL")
	}
	if !strings.Contains(err.Error(), "BaseURL is required") {
		t.Errorf("err = %v, want it to say BaseURL is required", err)
	}
}

func TestNew_RejectsAnUnparseableBaseURL(t *testing.T) {
	_, err := New(Config{BaseURL: "http://[::1"})
	if err == nil {
		t.Fatal("New accepted an unparseable BaseURL")
	}
	if !strings.Contains(err.Error(), "parse BaseURL") {
		t.Errorf("err = %v, want it to mention parsing BaseURL", err)
	}
}

func TestNew_RejectsANonHTTPScheme(t *testing.T) {
	_, err := New(Config{BaseURL: "ftp://radar:8080"})
	if err == nil {
		t.Fatal("New accepted a non-http scheme")
	}
	if !strings.Contains(err.Error(), "scheme must be http or https") {
		t.Errorf("err = %v, want it to name the scheme requirement", err)
	}
	// A scheme with no host parses cleanly and would otherwise build
	// requests to nowhere.
	if _, err := New(Config{BaseURL: "http:///"}); err == nil {
		t.Error("New accepted a BaseURL with no host")
	} else if !strings.Contains(err.Error(), "no host") {
		t.Errorf("err = %v, want it to say the BaseURL has no host", err)
	}
}

// The request URL is baseURL + path + "?" + query, so a "?" or "#" in BaseURL
// swallows the path: after "?" the path becomes part of the query, after "#"
// it is dropped as a fragment, and either way the request goes to "/" and
// comes back 404. That holds for a bare trailing "?" or "#" too, which
// url.Parse reports as an empty RawQuery and an empty Fragment, so the check
// has to be on the string and not on the parsed fields.
func TestNew_RejectsAQueryOrFragmentEvenAnEmptyOne(t *testing.T) {
	for _, raw := range []string{
		"http://radar:8080?x=1",
		"http://radar:8080#frag",
		"http://radar:8080?",
		"http://radar:8080#",
		"http://radar:8080/?",
		"http://radar:8080/#",
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := New(Config{BaseURL: raw})
			if err == nil {
				t.Fatalf("New accepted %q", raw)
			}
			if !strings.Contains(err.Error(), "must not carry a query or fragment") {
				t.Errorf("err = %v, want it to say the BaseURL must not carry a query or fragment", err)
			}
		})
	}
}

func TestNew_TrimsATrailingSlashAndLeavesClientTimeoutZero(t *testing.T) {
	c, err := New(Config{BaseURL: "http://radar:8080/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.baseURL != "http://radar:8080" {
		t.Errorf("baseURL = %q, want the trailing slash trimmed", c.baseURL)
	}
	// Every trailing slash goes, as DRAS does: one left behind makes every
	// request path start with "//" and the service answers 404.
	multi, err := New(Config{BaseURL: "http://radar:8080//"})
	if err != nil {
		t.Fatalf("New with a double trailing slash: %v", err)
	}
	if multi.baseURL != "http://radar:8080" {
		t.Errorf("baseURL = %q, want every trailing slash trimmed", multi.baseURL)
	}
	// http.Client.Timeout stays ZERO: one deadline shared across retries
	// would let a single slow attempt starve the whole budget.
	if c.http.Timeout != 0 {
		t.Errorf("http.Client.Timeout = %v, want 0", c.http.Timeout)
	}
	if DefaultTimeout != 60*time.Second {
		t.Errorf("DefaultTimeout = %v, want 60s", DefaultTimeout)
	}
	// go-standards §15.1's template sets ResponseHeaderTimeout to 10s. Here a
	// PNG render takes 10-16s before the first response byte, so that value
	// would abort every render; the per-attempt deadline is the bound instead.
	// This pins the departure so a well-meant "align with §15.1" cannot land
	// silently.
	base, ok := defaultBaseTransport().(*http.Transport)
	if !ok {
		t.Fatalf("defaultBaseTransport() is %T, want *http.Transport", defaultBaseTransport())
	}
	if base.ResponseHeaderTimeout != 0 {
		t.Errorf("ResponseHeaderTimeout = %v, want 0", base.ResponseHeaderTimeout)
	}
}

func TestTimeout_BoundsEachAttemptRatherThanTheCall(t *testing.T) {
	// Config.Timeout must reach httpretry.Transport.PerAttemptTimeout.
	// Asserting a copy of the value on the Client would only prove the copy,
	// so assert the behaviour: a server that never answers must fail fast at
	// the configured deadline, not hang for DefaultTimeout.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, Timeout: 40 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// The context deadline is load-bearing, not belt-and-braces. If the
	// regression this test targets is "PerAttemptTimeout never gets set",
	// there is NO deadline anywhere — http.Client.Timeout is zero by design
	// — so c.PNG would never return, and the elapsed-time assertion below
	// would never run. Without this, that regression hangs `task go:test`
	// for go test's 10-minute default and then panics, instead of failing
	// here in a few seconds with a message that says what broke.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	start := time.Now()
	if _, err := c.PNG(ctx, "TLX"); err == nil {
		t.Fatal("got no error, want one once every attempt timed out")
	}
	// 4 attempts at 40ms, plus backoff. Far under DefaultTimeout, and far
	// over a single 40ms attempt — which is what proves it is PER-attempt.
	// At the ceiling this is the context deadline firing, which is the
	// failure, not the pass.
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("elapsed = %v; Timeout did not reach PerAttemptTimeout", elapsed)
	}
}

func TestPNG_RawEncodingReadsTheHeaderAndTheBody(t *testing.T) {
	rec := &recorder{}
	srv := payloadServer(t, rec)
	defer srv.Close()

	scan, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX",
		WithSource(SourceL2), WithRangeKM(230), WithWidth(1200))
	if err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if !bytes.Equal(scan.Data, testPayload) {
		t.Errorf("Data = %q, want the payload bytes", scan.Data)
	}
	if scan.Metadata.Site != "TLX" || scan.Metadata.VCP != 212 {
		t.Errorf("Metadata = %+v, want the decoded envelope", scan.Metadata)
	}
	_, query, _, _ := rec.snapshot()
	if !strings.Contains(query, "format=png") {
		t.Errorf("query = %q, want format=png", query)
	}
	for _, want := range []string{"source=l2", "range_km=230", "width=1200"} {
		if !strings.Contains(query, want) {
			t.Errorf("query = %q, want it to contain %q", query, want)
		}
	}
	if strings.Contains(query, "min_dbz") {
		t.Errorf("query = %q, must not carry min_dbz on a PNG request", query)
	}
}

func TestBothEncodings_YieldByteIdenticalData(t *testing.T) {
	// The assertion that Encoding really is only a transport detail.
	srv := payloadServer(t, &recorder{})
	defer srv.Close()
	c := newTestClient(t, srv.URL)

	raw, err := c.GeoJSON(t.Context(), "TLX")
	if err != nil {
		t.Fatalf("GeoJSON raw: %v", err)
	}
	b64, err := c.GeoJSON(t.Context(), "TLX", WithEncoding(EncodingBase64))
	if err != nil {
		t.Fatalf("GeoJSON base64: %v", err)
	}
	if !bytes.Equal(raw.Data, b64.Data) {
		t.Errorf("raw Data %q != base64 Data %q", raw.Data, b64.Data)
	}
	// reflect.DeepEqual, not !=: Metadata carries a []float64 and is
	// therefore not a comparable type.
	if !reflect.DeepEqual(raw.Metadata, b64.Metadata) {
		t.Errorf("raw Metadata %+v != base64 Metadata %+v", raw.Metadata, b64.Metadata)
	}
}

func TestErrors_EveryShapeOnANon2xx(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		body         string
		wantCode     string
		wantSentinel error
	}{
		{"unknown_site", 400, `{"error":"unknown_site","detail":"unknown radar site"}`, "unknown_site", ErrUnknownSite},
		{"unsupported", 400, `{"error":"unsupported","detail":"invalid width"}`, "unsupported", ErrUnsupported},
		{"no_recent_scan", 404, `{"error":"no_recent_scan","detail":"no scan in 30m"}`, "no_recent_scan", ErrNoRecentScan},
		{"decode_failed", 502, `{"error":"decode_failed","detail":"bad volume"}`, "decode_failed", ErrDecodeFailed},
		{"queue_full", 503, `{"error":"queue_full","detail":"render queue is full"}`, "queue_full", ErrQueueFull},
		{"internal", 500, `{"error":"internal","detail":"internal error"}`, "internal", ErrInternal},
		// An unrecognized code keeps its Code and unwraps to ErrInternal.
		{"seventh_code", 400, `{"error":"teapot","detail":"nope"}`, "teapot", ErrInternal},
		// A router 405: the envelope says unsupported at a status that is
		// NOT STATUS_FOR_CODE["unsupported"]. This is what Status is for.
		{"router_405", 405, `{"error":"unsupported","detail":"Method Not Allowed"}`, "unsupported", ErrUnsupported},
		// Not the envelope at all: an ingress's HTML, and an empty body.
		{"ingress_html", 502, `<html><body>502 Bad Gateway</body></html>`, "internal", ErrInternal},
		{"empty_body", 503, ``, "internal", ErrInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// Retry-After: 0 keeps a retried row fast.
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX")
			if err == nil {
				t.Fatal("got no error, want one")
			}
			if !errors.Is(err, tc.wantSentinel) {
				t.Errorf("errors.Is(err, %v) = false; err = %v", tc.wantSentinel, err)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("errors.As did not yield *APIError; err = %v", err)
			}
			if apiErr.Code != tc.wantCode {
				t.Errorf("Code = %q, want %q", apiErr.Code, tc.wantCode)
			}
			if apiErr.Status != tc.status {
				t.Errorf("Status = %d, want %d", apiErr.Status, tc.status)
			}
			// An ingress error page is not a short human string and must
			// never be echoed into Detail.
			if strings.Contains(apiErr.Detail, "<html>") {
				t.Errorf("Detail echoed the body: %q", apiErr.Detail)
			}
		})
	}
}

// The envelope's two members are decoded independently. A detail the client
// cannot use — the wrong JSON type, empty, or absent — costs the detail and
// nothing else: the code still selects its sentinel, and Detail falls back to
// the status text. A code the client cannot use still means "internal".
func TestErrors_AnUnusableDetailDoesNotCostTheCode(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		body         string
		wantCode     string
		wantDetail   string
		wantSentinel error
	}{
		{"a_string_detail_is_kept_as_sent", 400, `{"error":"unsupported","detail":"invalid width"}`,
			"unsupported", "invalid width", ErrUnsupported},
		{"a_number_detail", 404, `{"error":"no_recent_scan","detail":123}`,
			"no_recent_scan", "Not Found", ErrNoRecentScan},
		{"an_object_detail", 503, `{"error":"queue_full","detail":{"a":1}}`,
			"queue_full", "Service Unavailable", ErrQueueFull},
		{"a_mistyped_detail_ahead_of_the_code", 400, `{"detail":[1],"error":"unsupported"}`,
			"unsupported", "Bad Request", ErrUnsupported},
		{"an_empty_detail", 404, `{"error":"no_recent_scan","detail":""}`,
			"no_recent_scan", "Not Found", ErrNoRecentScan},
		{"no_detail_member", 502, `{"error":"decode_failed"}`,
			"decode_failed", "Bad Gateway", ErrDecodeFailed},
		{"a_mistyped_code_is_not_a_code", 404, `{"error":7,"detail":"x"}`,
			"internal", "Not Found", ErrInternal},
		{"a_syntax_error_after_a_valid_code", 404, `{"error":"no_recent_scan","detail":}`,
			"internal", "Not Found", ErrInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// Retry-After: 0 keeps the retried 503 row fast.
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX")
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("errors.As did not yield *APIError; err = %v", err)
			}
			if apiErr.Code != tc.wantCode {
				t.Errorf("Code = %q, want %q", apiErr.Code, tc.wantCode)
			}
			if apiErr.Detail != tc.wantDetail {
				t.Errorf("Detail = %q, want %q", apiErr.Detail, tc.wantDetail)
			}
			if !errors.Is(err, tc.wantSentinel) {
				t.Errorf("errors.Is(err, %v) = false; err = %v", tc.wantSentinel, err)
			}
		})
	}
}

func TestTransportFaults_AreNotMappedOntoTheSixCodes(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		opts    []PNGOption
	}{
		{"absent_metadata_header", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(testPayload)
		}, nil},
		{"malformed_metadata_header", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Radar-Metadata", "{not json")
			_, _ = w.Write(testPayload)
		}, nil},
		{"non-RFC3339_scan_time", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Radar-Metadata", strings.Replace(testEnvelope,
				`"scan_time":"2026-09-22T17:04:31Z"`, `"scan_time":"22 Sep 2026"`, 1))
			_, _ = w.Write(testPayload)
		}, nil},
		{"base64_body_that_is_not_base64", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Radar-Metadata", testEnvelope)
			_, _ = w.Write([]byte(`{"data":"!!!not base64!!!","metadata":` + testEnvelope + `}`))
		}, []PNGOption{WithEncoding(EncodingBase64)}},
		{"base64_envelope_with_no_metadata_member", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Radar-Metadata", testEnvelope)
			_, _ = w.Write([]byte(`{"data":""}`))
		}, []PNGOption{WithEncoding(EncodingBase64)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX", tc.opts...)
			if err == nil {
				t.Fatal("got no error, want one")
			}
			// A client-side or transport fault must not tell the caller the
			// SERVICE failed.
			if errors.Is(err, ErrInternal) {
				t.Errorf("err was flattened into ErrInternal: %v", err)
			}
			if apiErr, ok := errors.AsType[*APIError](err); ok {
				t.Errorf("err became an *APIError: %+v", apiErr)
			}
		})
	}
}

func TestUnknownSite_ShortCircuitsWithZeroRequests(t *testing.T) {
	rec := &recorder{}
	srv := payloadServer(t, rec)
	defer srv.Close()

	_, err := newTestClient(t, srv.URL).PNG(t.Context(), "ZZZ")
	if !errors.Is(err, ErrUnknownSite) {
		t.Errorf("err = %v, want ErrUnknownSite", err)
	}
	if calls, _, _, _ := rec.snapshot(); calls != 0 {
		t.Errorf("server saw %d requests, want 0 (the allowlist guard runs first)", calls)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("errors.As did not yield *APIError; err = %v", err)
	}
	if apiErr.Status != 400 {
		t.Errorf(`Status = %d, want 400 (STATUS_FOR_CODE["unknown_site"])`, apiErr.Status)
	}
}

func TestSiteIsNormalizedIntoThePath(t *testing.T) {
	rec := &recorder{}
	srv := payloadServer(t, rec)
	defer srv.Close()

	if _, err := newTestClient(t, srv.URL).PNG(t.Context(), "  ktlx  "); err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if _, _, _, path := rec.snapshot(); path != "/v1/scan/KTLX" {
		t.Errorf("path = %q, want /v1/scan/KTLX (normalized form)", path)
	}
}

func TestUserAgent_SentOnlyWhenNonEmpty(t *testing.T) {
	rec := &recorder{}
	srv := payloadServer(t, rec)
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, UserAgent: "dras/1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.PNG(t.Context(), "TLX"); err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if _, _, ua, _ := rec.snapshot(); ua != "dras/1.2.3" {
		t.Errorf("User-Agent = %q, want dras/1.2.3", ua)
	}

	if _, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX"); err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if _, _, ua, _ := rec.snapshot(); !strings.HasPrefix(ua, "Go-http-client/") {
		t.Errorf("User-Agent = %q, want net/http's default: an empty Config.UserAgent must leave the header alone", ua)
	}
}

// TestNoConditionalHeaders pins issue #51: the service answers 304 to a
// matching If-None-Match, and the client reports any non-2xx as an error, so
// it must send no conditional header.
func TestNoConditionalHeaders(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		for _, h := range []string{"If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since", "If-Range"} {
			if v := r.Header.Get(h); v != "" {
				seen = append(seen, h+": "+v)
			}
		}
		mu.Unlock()
		w.Header().Set("X-Radar-Metadata", testEnvelope)
		w.Header().Set("ETag", `W/"abc"`)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testPayload)
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	for range 2 {
		if _, err := c.PNG(t.Context(), "TLX"); err != nil {
			t.Fatalf("PNG: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) > 0 {
		t.Errorf("the client sent conditional headers: %v", seen)
	}
}

func TestTransportError_DoesNotLeakTheRequestURL(t *testing.T) {
	// *url.Error embeds the full scheme://host/path?query. This must go, per
	// design §5.3 and Global Constraint 10.
	//
	// A stub transport is not enough to prove that — a bare sentinel carries
	// no address, so the assertion would hold even if wrapTransport did
	// nothing. So: dial a port with nothing listening, through the real
	// stack, and read the error that actually comes back.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	addr := listener.Addr().String()
	_ = listener.Close() // now nothing is listening on addr

	c, err := New(Config{BaseURL: "http://" + addr, Timeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.PNG(t.Context(), "TLX", WithSource(SourceL2), WithRangeKM(230))
	if err == nil {
		t.Fatal("got no error, want a dial failure")
	}
	text := err.Error()
	for _, leak := range []string{"http://", "?", "format=png", "source=l2", "range_km"} {
		if strings.Contains(text, leak) {
			t.Errorf("error text leaks %q: %s", leak, text)
		}
	}
	if !strings.Contains(text, "radar GET /v1/scan/TLX") {
		t.Errorf("error text = %q, want it to name the method and path", text)
	}
	// The inner error is kept on purpose — see the ruling in the plan
	// header. Callers must still be able to branch on it.
	if errors.Is(err, ErrInternal) {
		t.Errorf("a transport error was flattened into ErrInternal: %v", err)
	}
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		t.Errorf("a transport error became an *APIError: %+v", apiErr)
	}
}

func TestTransportError_UnwrapsToTheStdlibError(t *testing.T) {
	// The other half of the same ruling: scrubbing must not destroy the
	// chain. A per-attempt deadline has to stay visible as
	// context.DeadlineExceeded.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, Timeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// The handler blocks until the request context is done, so the ONLY
	// thing that can end this call is the per-attempt deadline. If that
	// deadline is ever dropped, PNG never returns — http.Client.Timeout is
	// zero by design — and `task go:test` hangs for go test's 10-minute
	// default and then panics.
	//
	// The backstop is WithCancel plus AfterFunc, NOT WithTimeout: a
	// deadline here would surface as context.DeadlineExceeded and satisfy
	// the assertion below, turning the regression into a false pass.
	// Cancellation surfaces as context.Canceled, which fails it.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer time.AfterFunc(20*time.Second, cancel).Stop()

	if _, err := c.PNG(ctx, "TLX"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want it to unwrap to context.DeadlineExceeded", err)
	}
}

// The client does not follow redirects. The service never sends one, so a 3xx
// means BaseURL points at something that is not the service, and it comes back
// as the non-envelope *APIError carrying its status.
//
// The last row is the reason the policy exists. net/http echoes an unparseable
// Location into its error verbatim, and it parses the header BEFORE it
// consults CheckRedirect, so nothing in http.Client can keep it out of the
// error text.
func TestRedirects_AreNotFollowedAndLocationNeverReachesTheError(t *testing.T) {
	const malformed = "http://user:hunter2@internal.example:8443/%zz?token=abc"
	cases := []struct {
		name     string
		status   int
		location string
	}{
		{"301", http.StatusMovedPermanently, "/elsewhere"},
		{"302", http.StatusFound, "/elsewhere"},
		{"303", http.StatusSeeOther, "/elsewhere"},
		{"307", http.StatusTemporaryRedirect, "/elsewhere"},
		{"308", http.StatusPermanentRedirect, "/elsewhere"},
		{"302_with_an_unparseable_Location", http.StatusFound, malformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec.record(r)
				if r.URL.Path == "/elsewhere" {
					// A followed redirect lands here and the call SUCCEEDS,
					// which is what makes following visible to the test.
					w.Header().Set("X-Radar-Metadata", testEnvelope)
					_, _ = w.Write(testPayload)
					return
				}
				w.Header().Set("Location", tc.location)
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX")
			if err == nil {
				t.Fatal("PNG succeeded; the redirect was followed")
			}
			if calls, _, _, _ := rec.snapshot(); calls != 1 {
				t.Errorf("server saw %d requests, want 1 (the redirect target must not be requested)", calls)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("errors.As did not yield *APIError; err = %v", err)
			}
			if apiErr.Status != tc.status {
				t.Errorf("Status = %d, want %d", apiErr.Status, tc.status)
			}
			if !errors.Is(err, ErrInternal) {
				t.Errorf("errors.Is(err, ErrInternal) = false; err = %v", err)
			}
			for _, leak := range []string{"hunter2", "internal.example", "token=abc", "elsewhere"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error text leaks %q from the Location header: %v", leak, err)
				}
			}
		})
	}
}

// countingTransport records attempts and serves a scripted status sequence.
type countingTransport struct {
	calls    atomic.Int32
	statuses []int
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	i := int(c.calls.Add(1)) - 1
	status := c.statuses[len(c.statuses)-1]
	if i < len(c.statuses) {
		status = c.statuses[i]
	}
	h := http.Header{}
	h.Set("Retry-After", "0") // keep the backoff at zero
	body := `{"error":"internal","detail":"internal error"}`
	if status == 200 {
		h.Set("X-Radar-Metadata", testEnvelope)
		body = string(testPayload)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}

func TestConfigTransport_IsWrappedByRetryNotBypassedByIt(t *testing.T) {
	// The seam is the BASE transport, so retry and otel always wrap it.
	// An HTTPClient seam would have discarded both silently.
	base := &countingTransport{statuses: []int{500, 500, 200}}
	c, err := New(Config{BaseURL: "http://radar.internal:8080", Transport: base})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	scan, err := c.PNG(t.Context(), "TLX")
	if err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if got := base.calls.Load(); got != 3 {
		t.Errorf("base transport saw %d calls, want 3 (retry must wrap it)", got)
	}
	if !bytes.Equal(scan.Data, testPayload) {
		t.Errorf("Data = %q, want the payload", scan.Data)
	}
}

// brokenTransport breaks the RoundTripper contract: no response and no error.
type brokenTransport struct{}

func (brokenTransport) RoundTrip(*http.Request) (*http.Response, error) {
	var none *http.Response
	return none, nil
}

// Config.Transport is the consumer's code. One that returns neither a
// response nor an error is a bug, and net/http reports it as an error; the
// transports this client wraps around it must hand that through rather than
// dereference the missing response first.
func TestConfigTransport_ANilResponseWithNoErrorIsAnErrorNotAPanic(t *testing.T) {
	c, err := New(Config{BaseURL: "http://radar.internal:8080", Transport: brokenTransport{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.PNG(t.Context(), "TLX"); err == nil {
		t.Fatal("PNG succeeded with a transport that returned no response")
	}
}

func TestReExports_MatchTheRootPackage(t *testing.T) {
	if !IsValidSite("KTLX") {
		t.Error(`IsValidSite("KTLX") = false`)
	}
	if got := NormalizeSite("  ktlx  "); got != "KTLX" {
		t.Errorf("NormalizeSite = %q, want KTLX", got)
	}
	code, distance := NearestSite(35.34, -97.28)
	if code != "TLX" || distance <= 0 {
		t.Errorf("NearestSite = (%q, %v), want (TLX, >0)", code, distance)
	}
}
