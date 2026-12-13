package main

import (
	"context"
	"log/slog"
	"net/http"
	"unicode/utf8"

	"github.com/jacaudi/radar/internal/server"
)

// clipBytes bounds every client-supplied string in the access line, the
// method included, since Go accepts any token as one (OWASP Logging Cheat
// Sheet, event data sanitization). Real values are far shorter: a site is 3-4
// letters and a product at most 32.
const clipBytes = 128

// accessLog turns each request's record into one line (design
// 2026-12-03-scan-access-log §5.2): WARN when the service failed or a scan
// answered a 5xx other than a client hang-up, INFO for every other scan, and
// DEBUG for everything else, so probes stay out of INFO.
func accessLog(logger *slog.Logger) func(context.Context, server.AccessRecord) {
	return func(ctx context.Context, rec server.AccessRecord) {
		level := accessLevel(rec)
		if !logger.Enabled(ctx, level) {
			return
		}
		attrs := accessAttrs(rec)
		if rec.Scan != nil {
			logger.Log(ctx, level, "scan", attrs...)
			return
		}
		logger.Log(ctx, level, "request", attrs...)
	}
}

func accessLevel(rec server.AccessRecord) slog.Level {
	switch {
	case rec.Cause != nil:
		return slog.LevelWarn
	case rec.Scan == nil:
		return slog.LevelDebug
	case rec.Status >= http.StatusInternalServerError && !rec.ClientGone:
		return slog.LevelWarn
	default:
		return slog.LevelInfo
	}
}

// accessAttrs are the line's attributes in the documented order. Blank
// strings are left out; numbers and booleans always stay (issue #67).
func accessAttrs(rec server.AccessRecord) []any {
	attrs := appendStrings(nil, "method", clip(rec.Method), "path", clip(rec.Path))
	attrs = append(attrs, "status", rec.Status)
	attrs = appendStrings(attrs, "error", string(rec.Code))
	attrs = append(attrs, "duration_ms", rec.Duration.Milliseconds(), "bytes", rec.Bytes)
	if sc := rec.Scan; sc != nil {
		product := sc.Product
		if sc.Served != nil {
			product = sc.Served.Product
		}
		attrs = appendStrings(attrs, "site", clip(sc.Site), "source", clip(sc.Source), "format", clip(sc.Format),
			"product", clip(product), "require", clip(sc.Require))
		if m := sc.Served; m != nil {
			attrs = append(attrs, "scan_time", m.ScanTime.String(), "data_age_seconds", m.DataAgeSeconds, "complete", m.Complete)
		}
	}
	if rec.ClientGone {
		attrs = append(attrs, "client_gone", true)
	}
	if rec.Cause != nil {
		attrs = append(attrs, "cause", rec.Cause)
		attrs = append(attrs, s3Attrs(rec.Cause)...)
	}
	return attrs
}

// appendStrings appends each key/value pair of kv to attrs, skipping a pair
// whose value is "": a blank string says nothing a missing key does not, and
// VictoriaLogs drops it on ingest anyway (issue #67).
func appendStrings(attrs []any, kv ...string) []any {
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			attrs = append(attrs, kv[i], kv[i+1])
		}
	}
	return attrs
}

// clip cuts s to clipBytes on a rune boundary and marks the cut with "…".
func clip(s string) string {
	if len(s) <= clipBytes {
		return s
	}
	n := clipBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
