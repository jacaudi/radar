package server

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jacaudi/radar/internal/scan"
)

// AccessRecord is one request as the API handler saw it: what was asked, what
// was answered, and why it failed. The access hook gets exactly one per
// request, after the response.
type AccessRecord struct {
	Method, Path string
	Status       int            // the first status written; 200 when only the body was written; 0 when nothing was (an aborted handler)
	Bytes        int64          // body bytes the handler wrote (a HEAD response sends none of them)
	Duration     time.Duration  // from the handler's entry to its exit
	Code         scan.ErrorCode // the envelope's code; "" on success; internal after any recovered panic
	Cause        error          // an internal outcome's cause or a recovered panic; nil otherwise
	ClientGone   bool           // the scan failed because the client hung up (its own context was cancelled); not set on other paths
	Scan         *ScanRecord    // nil unless the request reached the scan operation
}

// ScanRecord is what a scan request asked for and, when it succeeded, what it
// was served. The strings are as the client sent them; Source and Format fall
// back to their defaults when not sent.
type ScanRecord struct {
	Site, Source, Format, Product, Require string
	Served                                 *scan.Metadata // nil unless a scan was served
}

// WithAccessHook registers a function called once per request, after its
// response, with the request's record. The library logs nothing above Debug;
// cmd/radar logs through this hook.
func WithAccessHook(h func(ctx context.Context, rec AccessRecord)) Option {
	return func(s *settings) { s.hook = h }
}

// recordOf is the request's record, which the guard put in the context; nil
// outside a guarded request.
func recordOf(ctx context.Context) *AccessRecord {
	rec, _ := ctx.Value(requestKey{}).(*AccessRecord)
	return rec
}

// recordCode is a Huma transformer: it notes the code of every envelope Huma
// writes (handler errors and validation failures) and passes the body on.
func recordCode(ctx huma.Context, _ string, v any) (any, error) {
	if e, ok := v.(*apiError); ok {
		if rec := recordOf(ctx.Context()); rec != nil {
			rec.Code = e.Code
		}
	}
	return v, nil
}
