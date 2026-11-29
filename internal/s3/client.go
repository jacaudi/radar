package s3

import (
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/jacaudi/radar/internal/httpretry"
	"github.com/jacaudi/radar/internal/scan"
)

const (
	listFailed     = "object listing failed"
	downloadFailed = "object download failed"

	maxListBody   = 32 << 20  // one ListObjectsV2 page is at most 1000 keys
	maxObjectBody = 512 << 20 // far above any real volume or product file
	maxErrorBody  = 64 << 10
)

// Client reads one bucket anonymously.
type Client struct {
	base string
	http *http.Client
}

// Option configures New.
type Option func(*Client)

// WithBaseURL replaces the bucket endpoint, for tests against httptest.
func WithBaseURL(u string) Option { return func(c *Client) { c.base = u } }

// ResponseError is S3 answering with a non-success status. Code is the XML
// <Code> element, empty when the body had none.
type ResponseError struct {
	Status int
	Code   string
}

// Error describes the response.
func (e *ResponseError) Error() string {
	return fmt.Sprintf("s3 responded %d %s", e.Status, e.Code)
}

// TransportError is a request that failed before S3 answered. The underlying
// error is dropped on purpose: net/http and the resolver embed the bucket host
// and the key in their text, and this error is logged by cmd/radar.
type TransportError struct {
	Timeout bool
}

// Error describes the failure without naming where it happened.
func (e *TransportError) Error() string {
	if e.Timeout {
		return "s3 transport timeout"
	}
	return "s3 transport error"
}

// sanitize turns a transport error into one that carries no location. A
// cancelled or expired ctx is returned as ctx.Err() so errors.Is still finds
// context.Canceled and context.DeadlineExceeded.
func sanitize(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	var ne net.Error
	return &TransportError{Timeout: errors.As(err, &ne) && ne.Timeout()}
}

// New returns a client for bucket in region at
// https://{bucket}.s3.{region}.amazonaws.com.
func New(bucket, region string, opts ...Option) *Client {
	c := &Client{base: "https://" + bucket + ".s3." + region + ".amazonaws.com"}
	for _, o := range opts {
		o(c)
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	}
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = 5 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.MaxConnsPerHost = 64
	tr.MaxIdleConnsPerHost = 64
	tr.ForceAttemptHTTP2 = false
	c.http = &http.Client{Transport: &httpretry.Transport{ //nolint:tricorder // httptimeout: one deadline shared across retries would let a slow attempt starve the budget; httpretry.PerAttemptTimeout bounds each attempt
		Base:              tr,
		Attempts:          s3Attempts,
		InitialBackoff:    200 * time.Millisecond,
		MaxBackoff:        2 * time.Second,
		PerAttemptTimeout: 60 * time.Second,
	}}
	return c
}

// s3Attempts is the S3 retry table: 3 attempts for 500, 502, 503, 504 and for
// network errors other than a scheme mismatch; everything else gets 1.
func s3Attempts(resp *http.Response, err error) int {
	if err != nil {
		if httpretry.IsSchemeMismatch(err) {
			return 1
		}
		return 3
	}
	if resp == nil {
		return 1
	}
	switch resp.StatusCode {
	case http.StatusInternalServerError:
		return 3
	case http.StatusBadGateway:
		return 3
	case http.StatusServiceUnavailable:
		return 3
	case http.StatusGatewayTimeout:
		return 3
	}
	return 1
}

// Probe issues one ListObjectsV2 with max-keys=1 to check that the bucket
// answers.
func (c *Client) Probe(ctx context.Context) error {
	q := url.Values{"list-type": {"2"}, "max-keys": {"1"}}
	if _, err := c.fetch(ctx, "/", q, maxListBody); err != nil {
		return &scan.Error{Code: scan.Internal, Detail: listFailed, Err: err}
	}
	return nil
}

// Get downloads one object.
func (c *Client) Get(ctx context.Context, key string) ([]byte, error) {
	body, err := c.fetch(ctx, "/"+key, nil, maxObjectBody)
	if err != nil {
		return nil, &scan.Error{Code: scan.Internal, Detail: downloadFailed, Err: err}
	}
	return body, nil
}

// fetch performs one GET and returns the body of a 200 response. Any other
// status is a *ResponseError carrying the S3 <Code>.
func (c *Client) fetch(ctx context.Context, path string, query url.Values, limit int64) ([]byte, error) {
	u, err := url.Parse(c.base)
	if err != nil {
		return nil, &TransportError{}
	}
	u.Path = path
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, &TransportError{}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, sanitize(ctx, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody)) //nolint:errcheck // best effort: only the optional <Code> is lost
		respErr := &ResponseError{Status: resp.StatusCode}
		if code, ok := errorCode(b); ok {
			respErr.Code = code
		}
		return nil, respErr
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, sanitize(ctx, err)
	}
	if int64(len(b)) > limit {
		return nil, errors.New("s3 response exceeds the size limit")
	}
	return b, nil
}

// errorCode returns the <Code> of an S3 error document; ok is false when data
// is not an XML document.
func errorCode(data []byte) (code string, ok bool) {
	var doc struct {
		Code string `xml:"Code"`
	}
	if xml.Unmarshal(data, &doc) != nil {
		return "", false
	}
	return doc.Code, true
}
