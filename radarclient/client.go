package radarclient

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/jacaudi/radar/internal/httpretry"
)

// DefaultTimeout is the per-attempt deadline when Config.Timeout is zero or
// negative. The deadline covers the response body as well as the headers, and
// a timeout during the body read is returned to the caller and not retried.
//
// Not 30s. A PNG render takes 10-16s native and ~40s under Rosetta, on top
// of up to RENDER_QUEUE_TIMEOUT=10s of queue wait and a 10-20 MB Level II
// download; the route handler is synchronous in a threadpool, so a client
// disconnect does not cancel an in-flight render; and there is no render
// coalescing. At 30s one slow-but-healthy render becomes up to four renders
// of the same scan from a single caller, each holding a worker.
const DefaultTimeout = 60 * time.Second

// maxErrorBodyBytes caps how much of a non-2xx body is read before decoding.
// An ingress can answer with an arbitrarily large HTML page.
const maxErrorBodyBytes = 64 << 10

// Config configures a Client. The zero value is not usable: BaseURL is
// required.
type Config struct {
	// BaseURL is the service root, e.g. "http://radar:8080". Required.
	// Trailing slashes are trimmed; a query or fragment is rejected.
	//
	// It must be the address that answers. The client does not follow
	// redirects: a 3xx is returned as an *APIError carrying that status.
	//
	// Plain http:// is accepted because the service is deployed as an
	// in-cluster sidecar, where TLS terminates elsewhere or not at all
	// (go-standards §15 asks for that justification to be written down).
	BaseURL string

	// Timeout is the PER-ATTEMPT deadline, not a deadline for the whole
	// call. It covers the response body as well as the headers, so it must be
	// long enough to download a payload; a timeout during the body read is
	// returned to the caller and not retried. Zero or negative means
	// DefaultTimeout. A caller who genuinely wants no per-attempt deadline
	// sets a very large value.
	Timeout time.Duration

	// UserAgent is sent when non-empty.
	UserAgent string

	// Transport is the BASE round tripper; nil means the package default.
	// Retry and otel ALWAYS wrap it.
	//
	// This is deliberately not an *http.Client seam. Setting an
	// *http.Client would silently discard the retry policy, the otel
	// wrapping and Timeout, so a consumer injecting a client merely to set
	// a proxy would lose retries with no signal.
	//
	// This departs from go-standards' SDK row ("stdlib net/http only;
	// consumers inject *http.Client") on purpose, and takes one direct
	// dependency: otelhttp has to sit outside the retry layer for one span
	// and one traceparent per call, which a consumer cannot arrange from
	// outside.
	Transport http.RoundTripper
}

// Client talks to one radar service. It is safe for concurrent use.
type Client struct {
	baseURL   string
	userAgent string
	http      *http.Client
}

// Scan is one rendered scan: the decoded payload plus the parsed metadata
// envelope. Data is always the decoded payload, whichever encoding was
// requested.
//
// Data is []byte for both formats. json.RawMessage IS []byte, so one field
// serves a PNG and a GeoJSON document alike.
type Scan struct {
	Data     []byte
	Metadata Metadata
}

// New validates cfg and builds a Client.
//
// It returns an error where DRAS's renderer.New panics (client.go:53-55): a
// panic in a library constructor takes the consumer's process down at wiring
// time with a stack trace instead of a message it can log.
func New(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		return nil, errors.New("radarclient.New: BaseURL is required")
	}
	parsed, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("radarclient.New: parse BaseURL %q: %w", cfg.BaseURL, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("radarclient.New: BaseURL scheme must be http or https, got %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("radarclient.New: BaseURL has no host: %q", cfg.BaseURL)
	}
	// On the string, not on parsed.RawQuery and parsed.Fragment: a bare
	// trailing "?" or "#" leaves both of those empty and would get through.
	// In a URL with a host, a literal "?" or "#" can only start a query or a
	// fragment, so this is the same rule with no gap.
	if strings.ContainsAny(cfg.BaseURL, "?#") {
		return nil, fmt.Errorf("radarclient.New: BaseURL must not carry a query or fragment: %q", cfg.BaseURL)
	}

	perAttempt := cfg.Timeout
	if perAttempt <= 0 {
		perAttempt = DefaultTimeout
	}
	base := cfg.Transport
	if base == nil {
		base = defaultBaseTransport()
	}

	// otelhttp on the OUTSIDE: every attempt then carries the same
	// traceparent and exactly one client span is produced per call.
	stack := otelhttp.NewTransport(noRedirectTransport{base: &httpretry.Transport{
		Base:              base,
		InitialBackoff:    1 * time.Second,
		MaxBackoff:        30 * time.Second,
		PerAttemptTimeout: perAttempt,
	}})

	return &Client{
		baseURL:   strings.TrimRight(cfg.BaseURL, "/"),
		userAgent: cfg.UserAgent,
		// http.Client.Timeout is deliberately ZERO. A single deadline
		// shared across retries lets one slow attempt starve the whole
		// budget; the per-attempt deadline is the bound.
		http: &http.Client{Transport: stack}, //nolint:tricorder // httptimeout: one deadline shared across retries would let a slow attempt starve the budget; httpretry.PerAttemptTimeout bounds each attempt
	}, nil
}

// noRedirectTransport stops http.Client following redirects, by removing the
// Location header from every 3xx response before the client sees it. The
// client then returns the 3xx as it stands, and do reports it as a non-2xx.
//
// The service never redirects, so a 3xx means BaseURL names something that is
// not the service: an ingress upgrading http to https, or an auth proxy
// bouncing to a login page whose 200 would otherwise surface as a missing
// metadata header.
//
// It is a transport and not http.Client.CheckRedirect because CheckRedirect
// runs too late. net/http parses Location first and puts an unparseable value
// into its error verbatim, userinfo and query included, so returning
// http.ErrUseLastResponse still lets a redirect target reach error text.
// With no Location there is nothing to parse.
type noRedirectTransport struct {
	base http.RoundTripper
}

func (t noRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	// resp is nil on an error, and also when a consumer's Config.Transport
	// breaks the contract by returning neither; net/http reports that case.
	if resp != nil && resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		resp.Header.Del("Location")
	}
	return resp, err
}

// defaultBaseTransport clones http.DefaultTransport rather than using it, so
// the connection pool is not shared with every other DefaultClient user in
// the consumer's process, and raises the TLS floor to 1.3.
//
// ResponseHeaderTimeout is deliberately left at ZERO despite go-standards
// §15.1 showing 10s: a PNG render takes 10-16s native and ~40s under Rosetta
// BEFORE the first response byte, so any response-header timeout short
// enough to be useful would abort every render. The per-attempt deadline
// (DefaultTimeout) is the bound §15.1's field exists to provide.
//
// The DIAL and HANDSHAKE timeouts are a different matter and DO take §15.1's
// values. A clone of http.DefaultTransport inherits a 30s dial and a 10s
// handshake, so a black-holed SYN would burn two thirds of a 60s attempt
// before the first retry — and unlike a slow render, nothing legitimate
// takes 30s to connect.
func defaultBaseTransport() http.RoundTripper {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	c := t.Clone()
	c.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	c.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	c.TLSHandshakeTimeout = 5 * time.Second
	c.MaxIdleConnsPerHost = 10
	c.MaxConnsPerHost = 25
	return c
}

// PNG renders the site's most recent scan as a Cartopy PPI image.
func (c *Client) PNG(ctx context.Context, site string, opts ...PNGOption) (*Scan, error) {
	q := url.Values{"format": []string{"png"}}
	for _, o := range opts {
		o.applyPNG(q)
	}
	return c.do(ctx, site, q)
}

// GeoJSON renders the site's most recent scan as reflectivity isobands.
func (c *Client) GeoJSON(ctx context.Context, site string, opts ...GeoJSONOption) (*Scan, error) {
	q := url.Values{"format": []string{"geojson"}}
	for _, o := range opts {
		o.applyGeoJSON(q)
	}
	return c.do(ctx, site, q)
}

func (c *Client) do(ctx context.Context, site string, q url.Values) (*Scan, error) {
	// The allowlist guard runs BEFORE any request is built: an unknown site
	// costs zero round trips, mirroring the service's own ordering
	// (service.py:116 resolves the site before any S3 call). The NORMALIZED
	// form is what goes into the path, and NormalizeSite is the one place
	// that rule lives — never a second inline ToUpper/TrimSpace here.
	normalized := NormalizeSite(site)
	if !IsValidSite(normalized) {
		return nil, &APIError{
			Code:   codeUnknownSite,
			Detail: fmt.Sprintf("unknown site: %q", site),
			Status: http.StatusBadRequest,
		}
	}

	path := "/v1/scan/" + url.PathEscape(normalized)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path+"?"+q.Encode(), http.NoBody)
	if err != nil {
		return nil, wrapTransport(path, err)
	}
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, wrapTransport(path, err)
	}
	defer func() {
		// Bounded: the drain exists only to let the connection return to
		// the pool, so there is no reason to read an unbounded body the
		// decoders below already consumed. The PAYLOAD read is deliberately
		// unbounded — its size is the service's own MAX_PAYLOAD_BYTES
		// contract, and a second limit here would be that constant copied
		// across a network boundary (Global Constraint 11).
		io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes)) //nolint:errcheck // best-effort drain; only connection reuse depends on it
		resp.Body.Close()                                                 //nolint:errcheck // read-only
	}()

	// Status FIRST. Error responses carry no X-Radar-Metadata — _error()
	// sets only Retry-After (app.py:286-294) and the router handler sets no
	// headers at all — so parsing the header before branching on status
	// would turn every 400 into a malformed-header transport error.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, decodeAPIError(resp)
	}

	if q.Get("encoding") == string(EncodingBase64) {
		return decodeBase64Scan(path, resp)
	}
	return decodeRawScan(path, resp)
}

// wrapTransport wraps a transport-layer failure, stripping the *url.Error
// shell so the request URL — scheme, host, path and query — never reaches
// the error text.
//
// The inner error is KEPT, with %w. A *net.OpError underneath may still name
// host:port, which is deliberate: this is a library, and discarding the
// chain the way Stormglass's app-level scrubber does would take
// errors.Is(err, context.DeadlineExceeded) and every other transport
// predicate away from both consumers.
func wrapTransport(path string, err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		err = urlErr.Err
	}
	return pathError(path, err)
}

// pathError is the one place the "radar GET <path>: " lead is spelled. Every
// failure that is not an *APIError carries it: the method and the path, and
// never the request URL (design §5.3).
func pathError(path string, err error) error {
	return fmt.Errorf("radar %s %s: %w", http.MethodGet, path, err)
}

// decodeAPIError turns a non-2xx response into an *APIError, in the order
// design §5.2 states.
func decodeAPIError(resp *http.Response) error {
	var envelope struct {
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	// A body that cannot be read is handled exactly like one that is not the
	// envelope: both leave envelope.Error empty.
	if body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes)); err == nil {
		// A member of the wrong JSON type is skipped and the rest still
		// decodes, so a mistyped detail costs the detail and not the code.
		// Any other failure means the body is not JSON, and whatever was
		// decoded before it stopped is not trusted.
		typeErr := new(*json.UnmarshalTypeError)
		if err := json.Unmarshal(body, &envelope); err != nil && !errors.As(err, typeErr) {
			envelope.Error = ""
		}
	}
	if envelope.Error == "" {
		// Not the envelope at all: an ingress's HTML on a 502/503/504, or
		// an empty body. The body is NOT echoed into Detail — an ingress
		// error page is not a short human string. This matches what
		// Stormglass already does (proxy.go:206-210).
		return &APIError{
			Code:   "internal",
			Detail: statusText(resp.StatusCode),
			Status: resp.StatusCode,
		}
	}
	// A code outside the closed set keeps its Code and unwraps to
	// ErrInternal (APIError.Unwrap). Never a nil error, never a seventh
	// sentinel invented at runtime. A detail that is empty, absent or of the
	// wrong type falls back to the status text, as the branch above does.
	return &APIError{
		Code:   envelope.Error,
		Detail: cmp.Or(envelope.Detail, statusText(resp.StatusCode)),
		Status: resp.StatusCode,
	}
}

func statusText(status int) string {
	return cmp.Or(http.StatusText(status), "HTTP "+strconv.Itoa(status))
}

func decodeRawScan(path string, resp *http.Response) (*Scan, error) {
	raw := resp.Header.Get("X-Radar-Metadata")
	if raw == "" {
		return nil, pathError(path, errors.New("response carries no X-Radar-Metadata header"))
	}
	md, err := decodeMetadata([]byte(raw))
	if err != nil {
		return nil, pathError(path, err)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, pathError(path, fmt.Errorf("read body: %w", err))
	}
	return &Scan{Data: data, Metadata: md}, nil
}

func decodeBase64Scan(path string, resp *http.Response) (*Scan, error) {
	var envelope struct {
		Data     string          `json:"data"`
		Metadata json.RawMessage `json:"metadata"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, pathError(path, fmt.Errorf("decode base64 envelope: %w", err))
	}
	if len(envelope.Metadata) == 0 {
		return nil, pathError(path, errors.New("base64 envelope carries no metadata member"))
	}
	md, err := decodeMetadata(envelope.Metadata)
	if err != nil {
		return nil, pathError(path, err)
	}
	data, err := base64.StdEncoding.DecodeString(envelope.Data)
	if err != nil {
		return nil, pathError(path, fmt.Errorf("decode base64 data: %w", err))
	}
	return &Scan{Data: data, Metadata: md}, nil
}
