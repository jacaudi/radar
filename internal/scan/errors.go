package scan

import (
	"errors"
	"net/http"
)

// ErrorCode is one of the six stable codes the service reports.
type ErrorCode string

// The closed set of error codes.
const (
	UnknownSite  ErrorCode = "unknown_site"
	Unsupported  ErrorCode = "unsupported"
	NoRecentScan ErrorCode = "no_recent_scan"
	DecodeFailed ErrorCode = "decode_failed"
	QueueFull    ErrorCode = "queue_full"
	Internal     ErrorCode = "internal"
)

// Status is the HTTP status for the code. A deterministic failure is never in
// the client's retryable set: no_recent_scan is 404 so a permanently absent
// object is not retried.
func (c ErrorCode) Status() int {
	switch c {
	case UnknownSite, Unsupported:
		return http.StatusBadRequest
	case NoRecentScan:
		return http.StatusNotFound
	case DecodeFailed:
		return http.StatusBadGateway
	case QueueFull:
		return http.StatusServiceUnavailable
	case Internal:
		return http.StatusInternalServerError
	}
	return http.StatusInternalServerError
}

// ErrTiltNotScanned is the cause of a no_recent_scan for a tilt the scan
// pattern has but the decoded volume does not carry: the volume stopped
// before it, still being written or ended early, so an earlier volume may
// have it (issue #47).
var ErrTiltNotScanned = errors.New("tilt not scanned")

// Error is a failure with a stable code. Error returns Detail only: it is
// what crosses HTTP, so the cause (an S3 code, a key) never reaches the wire
// through it. Err is reachable with errors.Is and errors.As.
type Error struct {
	Code   ErrorCode
	Detail string
	Err    error
}

// Error returns the short human detail, never the cause.
func (e *Error) Error() string { return e.Detail }

// Unwrap returns the underlying cause, if any.
func (e *Error) Unwrap() error { return e.Err }

// ErrorCodes returns the six codes, in the order the API documents them.
func ErrorCodes() []ErrorCode {
	return []ErrorCode{UnknownSite, Unsupported, NoRecentScan, DecodeFailed, QueueFull, Internal}
}
