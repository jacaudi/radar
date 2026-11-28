package radarclient

import (
	"errors"
	"fmt"
)

// The closed set. Every failure the service reports is one of these six
// (errors.py:22-31). Branch on them with errors.Is; read the detail with
// errors.As against *APIError.
var (
	ErrUnknownSite  = errors.New("unknown site")
	ErrNoRecentScan = errors.New("no recent scan")
	ErrDecodeFailed = errors.New("decode failed")
	ErrUnsupported  = errors.New("unsupported")
	ErrQueueFull    = errors.New("queue full")
	ErrInternal     = errors.New("internal error")
)

// codeUnknownSite is the wire code the service answers an unlisted site with,
// and the one this client raises locally for the same condition.
const codeUnknownSite = "unknown_site"

// sentinelFor maps the wire error code onto its sentinel. It mirrors
// errors.py:22-31 and is closed: a code outside the set maps to ErrInternal
// rather than becoming a seventh sentinel invented at runtime.
func sentinelFor(code string) error {
	switch code {
	case codeUnknownSite:
		return ErrUnknownSite
	case "unsupported":
		return ErrUnsupported
	case "no_recent_scan":
		return ErrNoRecentScan
	case "decode_failed":
		return ErrDecodeFailed
	case "queue_full":
		return ErrQueueFull
	default:
		return ErrInternal
	}
}

// APIError is a structured error the service reported: the {"error", "detail"}
// envelope plus the status it arrived with.
//
// Status is NOT redundant with Code. For every error the service layer
// raises it is STATUS_FOR_CODE[Code], but the router is the exception:
// app.py:86-103 passes the transport status through verbatim while labelling
// the body "unsupported", so a POST to a valid path arrives as 405 with
// error "unsupported", where STATUS_FOR_CODE["unsupported"] is 400. The same
// router labels a status of 500 or above "internal" while passing the status
// through, so Code "internal" can arrive with any 5xx, not only 500.
type APIError struct {
	Code   string // one of errors.py:22-31's six, or whatever the wire sent
	Detail string // the service's short human string, or the HTTP status text when it sent none
	Status int    // the HTTP status it arrived with
}

// Error renders the code, the status and the detail on one line.
func (e *APIError) Error() string {
	return fmt.Sprintf("radar: %s (HTTP %d): %s", e.Code, e.Status, e.Detail)
}

// Unwrap returns the sentinel matching Code, or ErrInternal for a code
// outside the closed set. It never returns nil: a caller's errors.Is against
// any sentinel must give a defined answer.
func (e *APIError) Unwrap() error { return sentinelFor(e.Code) }
