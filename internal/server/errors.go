package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jacaudi/radar/internal/scan"
)

// retryAfterQueueFull is in seconds: a saturated queue drains in seconds, and
// the Go client honours integer Retry-After only (app.py:46).
const retryAfterQueueFull = "2"

// internalDetail is the only text an unexpected failure shows a client.
const internalDetail = "internal error"

// apiError is the error envelope: {"error": <code>, "detail": <text>}. It is
// Huma's StatusError and HeadersError, so returning it from a handler writes
// the status, the headers and the body.
type apiError struct {
	Code    scan.ErrorCode `json:"error" doc:"One of the six stable error codes" enum:"unknown_site,unsupported,no_recent_scan,decode_failed,queue_full,internal"`
	Detail  string         `json:"detail" doc:"A short human-readable explanation"`
	status  int
	headers http.Header
}

func (e *apiError) Error() string { return e.Detail }

// GetStatus implements huma.StatusError.
func (e *apiError) GetStatus() int { return e.status }

// GetHeaders implements huma.HeadersError.
func (e *apiError) GetHeaders() http.Header { return e.headers }

// newAPIError builds the envelope for code. A queue_full carries Retry-After.
func newAPIError(code scan.ErrorCode, detail string) *apiError {
	e := &apiError{Code: code, Detail: detail, status: code.Status()}
	if code == scan.QueueFull {
		e.headers = http.Header{"Retry-After": []string{retryAfterQueueFull}}
	}
	return e
}

// classify turns any error a handler met into the envelope. Only a
// *scan.Error carries text for a client; anything else is internal without its
// message, which can hold bucket names and keys.
func classify(err error) *apiError {
	if se, ok := errors.AsType[*scan.Error](err); ok && se != nil && validCode(se.Code) {
		return newAPIError(se.Code, se.Detail)
	}
	return newAPIError(scan.Internal, internalDetail)
}

func validCode(c scan.ErrorCode) bool {
	return slices.Contains([]scan.ErrorCode{
		scan.UnknownSite, scan.Unsupported, scan.NoRecentScan, scan.DecodeFailed, scan.QueueFull, scan.Internal,
	}, c)
}

// installOverrides replaces Huma's error constructor with the envelope's, once
// per process: huma.NewError is a package variable, so it cannot be set per
// API.
//
//nolint:gochecknoglobals // installs the process-wide huma.NewError exactly once; a pure var expression (go-standards §5.4)
var installOverrides = sync.OnceFunc(func() { huma.NewError = newError })

// newError is huma.NewError. Huma calls it for a failed parameter validation
// (status 422, with one huma.ErrorDetail per failure), and for the statuses it
// raises itself. A validation failure becomes 400 unsupported with the detail
// "invalid <field>: <msg>" (app.py:80-84); the submitted value is never in it.
// Another 4xx is unsupported with its own status and text, and a 5xx is
// internal.
//
//nolint:ireturn // huma.NewError's signature returns the huma.StatusError interface
func newError(status int, msg string, errs ...error) huma.StatusError {
	if status == http.StatusUnprocessableEntity {
		field, text := "request", "bad value"
		for _, err := range errs {
			if d, ok := err.(huma.ErrorDetailer); ok {
				if det := d.ErrorDetail(); det != nil {
					field, text = fieldOf(det.Location), det.Message
					break
				}
			}
		}
		return newAPIError(scan.Unsupported, fmt.Sprintf("invalid %s: %s", field, text))
	}
	if status >= http.StatusInternalServerError {
		e := newAPIError(scan.Internal, internalDetail)
		e.status = status
		return e
	}
	e := newAPIError(scan.Unsupported, msg)
	e.status = status
	return e
}

// fieldOf names the parameter a huma location points at: "query.width" is
// "width", "path.site" is "site".
func fieldOf(location string) string {
	_, field, ok := strings.Cut(location, ".")
	if !ok || field == "" {
		return "request"
	}
	return field
}

// writeEnvelope writes the envelope outside Huma, for panics and for the
// router's own 404 and 405.
func writeEnvelope(w http.ResponseWriter, e *apiError) {
	body, err := json.Marshal(e)
	if err != nil { // two strings and a code cannot fail to marshal
		body = []byte(`{"error":"internal","detail":"internal error"}`)
	}
	maps.Copy(w.Header(), e.headers)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.status)
	_, _ = w.Write(body) //nolint:errcheck // the client may be gone; there is nothing to do with a failed write
}
