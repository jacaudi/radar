package httpretry

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// Transport wraps a base http.RoundTripper with bounded retry-with-backoff
// for transient failures. Retries are GET-safe. How many attempts a response
// gets comes from attemptsFor unless Attempts is set, in which case Attempts
// decides. attemptsFor is keyed on status alone: a network error, 500,
// 408 and 429 get four attempts, 503 gets two, and everything else (every
// success, 502, 504, 501, 505 and the rest) gets one and is returned
// immediately. The one network error that is not retried is a server
// answering an HTTPS request in plain HTTP, which is deterministic.
type Transport struct {
	// Base is the underlying transport. Defaults to http.DefaultTransport.
	Base http.RoundTripper

	// InitialBackoff is the upper bound of the wait before the first retry; the
	// wait itself is jittered. Subsequent retries double the bound up to
	// MaxBackoff. An integer Retry-After header on the response replaces this
	// wait altogether: its seconds are honoured as sent, up to MaxBackoff, and
	// may exceed InitialBackoff. Defaults to 1s.
	InitialBackoff time.Duration

	// MaxBackoff caps the per-retry wait. Defaults to 30s.
	MaxBackoff time.Duration

	// PerAttemptTimeout, if > 0, bounds each individual request attempt.
	// Each attempt's context is derived from the parent request context
	// with this deadline. If it expires while waiting for the response
	// headers the attempt fails with context.DeadlineExceeded and the retry
	// loop tries again. The deadline keeps running over the body read, because
	// the context is released only when the body is closed, and a timeout
	// during the body read is returned to the caller and NOT retried: the
	// value must therefore cover headers plus body. The overall
	// budget is PerAttemptTimeout * attemptsFor(...) + total backoff,
	// rather than one shared deadline. This is the standard fix for
	// "Client.Timeout exceeded while awaiting headers" — a single slow
	// attempt can no longer starve subsequent attempts of budget.
	//
	// Set this instead of http.Client.Timeout: the latter applies a single
	// deadline to the entire round-trip including all retries, which
	// defeats the retry loop when an individual attempt is slow.
	PerAttemptTimeout time.Duration

	// Attempts, if non-nil, replaces the status table: it returns the TOTAL
	// attempts permitted for the (resp, err) just received, including the
	// attempt that produced it (1 means do not retry). Nil keeps the table
	// above unchanged.
	Attempts func(*http.Response, error) int
}

// attemptsFor returns the attempt budget for (resp, err): the Attempts hook
// when set, otherwise the package table.
func (t *Transport) attemptsFor(resp *http.Response, err error) int {
	if t.Attempts != nil {
		return t.Attempts(resp, err)
	}
	return attemptsFor(resp, err)
}

// RoundTrip executes req with retry-on-transient-failure. The request body
// is buffered up front so it can be replayed on each attempt. Context
// cancellation aborts the retry loop immediately.
//
// When PerAttemptTimeout > 0, each attempt runs under its own derived
// context with that deadline. The returned response's Body wraps the
// per-attempt cancel so closing the body releases the timer; callers must
// close the body as usual.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := cmp.Or(t.Base, http.DefaultTransport)
	initial := t.InitialBackoff
	if initial <= 0 {
		initial = 1 * time.Second
	}
	maxBackoff := t.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = 30 * time.Second
	}

	// Buffer the body so we can reset it on each attempt.
	bodyBytes, err := bufferBody(req)
	if err != nil {
		return nil, err
	}

	for attempt := 1; ; attempt++ {
		// Bail before issuing if the parent context is already done.
		if err := req.Context().Err(); err != nil {
			return nil, err
		}

		resp, cancel, lastErr := t.attempt(base, req, bodyBytes)

		// Parent-context cancellation must not be retried — the caller
		// gave up. Per-attempt deadlines are retryable (treated as a
		// transient slow attempt) and fall through to the attempt table.
		if pErr := req.Context().Err(); pErr != nil {
			drainAndClose(resp)
			if cancel != nil {
				cancel()
			}
			return nil, pErr
		}

		// The budget is read from the response that JUST arrived: after
		// attempt n with response r, retry iff n < attemptsFor(r). A 503 at
		// attempt >= 2 therefore always terminates.
		isLast := attempt >= t.attemptsFor(resp, lastErr)
		if isLast {
			// Terminal: success, non-transient error, or out of attempts.
			// Wrap the body so closing it releases the per-attempt
			// context timer; callers already close response bodies.
			if resp != nil && cancel != nil {
				resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
			} else if cancel != nil {
				cancel()
			}
			return resp, lastErr
		}

		// Compute wait before next attempt; honor Retry-After if present.
		wait := backoffFor(attempt, initial, maxBackoff, resp)

		// Drain and close any previous response body so the connection
		// can be reused, then release the per-attempt context.
		drainAndClose(resp)
		if cancel != nil {
			cancel()
		}

		if err := sleep(req.Context(), wait); err != nil {
			return nil, err
		}
	}
}

// attempt issues one request. When PerAttemptTimeout is set the attempt gets
// its own deadline, derived from the parent request context; otherwise the
// parent context is reused and the returned cancel func is nil.
func (t *Transport) attempt(base http.RoundTripper, req *http.Request, bodyBytes []byte) (*http.Response, context.CancelFunc, error) {
	attemptReq := req
	var cancel context.CancelFunc
	if t.PerAttemptTimeout > 0 {
		var attemptCtx context.Context
		attemptCtx, cancel = context.WithTimeout(req.Context(), t.PerAttemptTimeout)
		attemptReq = req.WithContext(attemptCtx)
	}
	if bodyBytes != nil { //nolint:tricorder // emptyslice: nil means "no body" (bufferBody contract); an empty buffered body must still be replayed
		attemptReq.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}
	resp, err := base.RoundTrip(attemptReq)
	return resp, cancel, err
}

// sleep waits out the backoff, returning ctx.Err() if the parent context
// ends first.
func sleep(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	}
}

// drainAndClose discards and closes a response body, ignoring errors. The
// drain lets the underlying connection return to the pool for reuse.
func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	io.Copy(io.Discard, resp.Body) //nolint:errcheck // best-effort drain; only connection reuse depends on it
	resp.Body.Close()              //nolint:errcheck // read-only
}

// cancelOnClose wraps a response body so that Close() also cancels the
// per-attempt context. The caller's normal "defer resp.Body.Close()" then
// releases the timer; without this the timer would leak until it fires
// (bounded by PerAttemptTimeout but still ugly).
type cancelOnClose struct {
	io.ReadCloser

	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// attemptsFor returns the TOTAL number of attempts permitted for the
// (resp, err) pair just received, INCLUDING the attempt that produced it.
// 1 means "do not retry". This is the design's §6.2 table, keyed on status
// alone so the transport never parses a body.
func attemptsFor(resp *http.Response, err error) int {
	if err != nil {
		// Network errors (connection refused, EOF, DNS failure, a
		// per-attempt deadline) all surface as non-nil err and are
		// transient. A server answering an HTTPS request in plain HTTP is
		// deterministic: ErrSchemeMismatch is what net/http reports after
		// RoundTrip returns, and isHTTPToHTTPS recognises the form a
		// RoundTripper actually sees.
		if IsSchemeMismatch(err) {
			return 1
		}
		return 4
	}
	if resp == nil {
		return 1
	}
	switch resp.StatusCode {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError:
		// 408 and 429 are transient; 500 is "internal".
		// 500 is NOT uniformly transient: "internal" also covers an
		// oversized payload (service.py:161-163) and an unparseable
		// volume stamp. 4 attempts is the parent design's settled number,
		// kept because genuinely transient S3 and render-resource
		// failures share the code and a status-only transport cannot
		// separate them without body sniffing. A cost accepted with open
		// eyes.
		return 4
	case http.StatusServiceUnavailable: // 503 queue_full
		// 2, not 4. Four attempts against RENDER_QUEUE_TIMEOUT=10 is
		// 4x10 + 3x2 ~= 46s, which defeats the service's fail-fast
		// contract. A 503 from an ingress is not queue_full and also gets
		// 2 — the conservative direction.
		return 2
	}
	// The default row. Everything not named above is deterministic from
	// this client's point of view: 400 (unknown_site, unsupported), 404
	// (no_recent_scan), 502 (decode_failed — DISCOVERY_TTL_SECONDS=30 pins
	// the same ScanRef, so an immediate retry replays the same failing
	// bytes), 504 (an ingress emits it when its upstream timeout is
	// shorter than a 10-16s render; retrying re-renders a scan that is
	// very likely still rendering), every 3xx, 401, 403, 501, 505, and
	// every 2xx.
	return 1
}

// IsSchemeMismatch reports whether err is a server answering an HTTPS request
// in plain HTTP, a deterministic failure no transport should retry.
func IsSchemeMismatch(err error) bool {
	return errors.Is(err, http.ErrSchemeMismatch) || isHTTPToHTTPS(err)
}

// isHTTPToHTTPS reports whether err is the TLS layer's view of a server that
// answered an HTTPS request in plain HTTP. net/http turns it into
// ErrSchemeMismatch only in Client.send, after RoundTrip has returned, so a
// RoundTripper sees this form instead.
func isHTTPToHTTPS(err error) bool {
	var rhe tls.RecordHeaderError
	return errors.As(err, &rhe) && string(rhe.RecordHeader[:]) == "HTTP/"
}

// backoffFor returns the wait duration before retry attempt+1. Honors a
// Retry-After response header (a non-negative integer of seconds) when
// present, up to maxBackoff. Otherwise uses exponential backoff with full
// jitter capped at maxBackoff.
func backoffFor(attempt int, initial, maxBackoff time.Duration, resp *http.Response) time.Duration {
	if resp != nil {
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs >= 0 {
				// Compare in whole seconds, before converting: the product
				// secs*time.Second overflows int64 above 9223372036 and wraps
				// negative, which a min() against maxBackoff would keep.
				if time.Duration(secs) > maxBackoff/time.Second {
					return maxBackoff
				}
				return time.Duration(secs) * time.Second
			}
		}
	}
	// Exponential: initial, 2*initial, 4*initial, ... capped at max.
	d := initial << (attempt - 1)
	if d <= 0 || d > maxBackoff {
		d = maxBackoff
	}
	// Full-jitter (AWS-style): pick uniform in [0, d). This avoids the
	// thundering-herd pattern where every client retries at exactly the
	// same multiple of the backoff base.
	jitterNs := rand.Int64N(int64(d)) //nolint:gosec // G404: backoff jitter, not crypto
	return time.Duration(jitterNs)
}

// bufferBody reads and closes the request body so it can be replayed on each
// attempt. A request with no body — nil or http.NoBody — yields nil and is
// left untouched: replacing http.NoBody with a reader would hide from
// net/http that the request is replayable. A present but empty body yields a
// non-nil empty slice, so callers must test the result against nil, not
// len: the original body is already closed and must be replaced on replay.
func bufferBody(req *http.Request) ([]byte, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	bodyBytes, err := io.ReadAll(req.Body)
	req.Body.Close() //nolint:errcheck // read-only
	if err != nil {
		return nil, err
	}
	return bodyBytes, nil
}
