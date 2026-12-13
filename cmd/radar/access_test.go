package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/server"
)

// logLines runs one record through accessLog at level and returns the JSON
// lines it wrote.
func logLines(t *testing.T, level slog.Level, rec server.AccessRecord) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	accessLog(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level})))(t.Context(), rec)
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		lines = append(lines, m)
	}
	return lines
}

func oneLine(t *testing.T, level slog.Level, rec server.AccessRecord) map[string]any {
	t.Helper()
	lines := logLines(t, level, rec)
	if len(lines) != 1 {
		t.Fatalf("lines = %d, want 1: %v", len(lines), lines)
	}
	return lines[0]
}

func servedRecord() server.AccessRecord {
	return server.AccessRecord{
		Method: http.MethodGet, Path: "/v1/scan/KATX", Status: http.StatusOK,
		Bytes: 518364, Duration: 1853 * time.Millisecond,
		Scan: &server.ScanRecord{
			Site: "KATX", Source: "l2", Format: "png",
			Served: &scan.Metadata{
				Product:        "N0B",
				ScanTime:       scan.Timestamp(time.Date(2026, 12, 3, 20, 1, 2, 0, time.UTC)),
				DataAgeSeconds: 50.7, Complete: true,
			},
		},
	}
}

func TestAccessLogServed(t *testing.T) {
	l := oneLine(t, slog.LevelInfo, servedRecord())
	want := map[string]any{
		"level": "INFO", "msg": "scan", "method": "GET", "path": "/v1/scan/KATX",
		"status": 200.0, "duration_ms": 1853.0, "bytes": 518364.0,
		"site": "KATX", "source": "l2", "format": "png", "product": "N0B",
		"scan_time": "2026-12-03T20:01:02Z", "data_age_seconds": 50.7, "complete": true,
	}
	for k, v := range want {
		if l[k] != v {
			t.Errorf("%s = %#v, want %#v", k, l[k], v)
		}
	}
	for _, k := range []string{"error", "require", "client_gone", "cause", "s3_code", "s3_status", "code"} {
		if _, ok := l[k]; ok {
			t.Errorf("unexpected key %s", k)
		}
	}
}

// absent fails t for each of keys that l carries.
func absent(t *testing.T, l map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if v, ok := l[k]; ok {
			t.Errorf("key %s = %#v, want it left out", k, v)
		}
	}
}

// Owner decision 2026-12-13: a blank string is left out of the line, while a
// zero number or false is a value and stays.
func TestAccessLogSuccessKeepsZerosOmitsBlankStrings(t *testing.T) {
	rec := servedRecord()
	rec.Bytes, rec.Duration = 0, 0
	rec.Scan.Served.DataAgeSeconds, rec.Scan.Served.Complete = 0, false
	l := oneLine(t, slog.LevelInfo, rec)
	absent(t, l, "error", "require")
	want := map[string]any{"status": 200.0, "duration_ms": 0.0, "bytes": 0.0, "data_age_seconds": 0.0, "complete": false}
	for k, v := range want {
		if got, ok := l[k]; !ok || got != v {
			t.Errorf("%s = %#v (present %v), want %#v", k, got, ok, v)
		}
	}
}

func TestAccessLogErrorOmitsBlankStrings(t *testing.T) {
	l := oneLine(t, slog.LevelInfo, server.AccessRecord{
		Method: http.MethodGet, Path: "/v1/scan/NOPE", Status: http.StatusBadRequest, Code: scan.Unsupported,
		Scan: &server.ScanRecord{Site: "NOPE"},
	})
	if l["error"] != "unsupported" || l["status"] != 400.0 || l["bytes"] != 0.0 || l["site"] != "NOPE" {
		t.Errorf("line = %v", l)
	}
	absent(t, l, "source", "format", "product", "require", "scan_time")
}

// An S3 error without a <Code> logs s3_status alone.
func TestAccessLogOmitsBlankS3Code(t *testing.T) {
	cause := &scan.Error{Code: scan.Internal, Detail: "internal error", Err: &s3.ResponseError{Status: 503}}
	l := oneLine(t, slog.LevelDebug, server.AccessRecord{
		Method: http.MethodGet, Path: "/v1/scan/KATX", Status: http.StatusInternalServerError, Code: scan.Internal, Cause: cause,
		Scan: &server.ScanRecord{Site: "KATX", Source: "l2", Format: "png"},
	})
	if l["s3_status"] != 503.0 {
		t.Errorf("s3_status = %v", l["s3_status"])
	}
	absent(t, l, "s3_code")
}

// The readiness and prewarm WARN lines follow the same rule through errAttrs.
func TestErrAttrsOmitBlankStrings(t *testing.T) {
	var buf bytes.Buffer
	err := &scan.Error{Detail: "boom", Err: &s3.ResponseError{Status: 503}}
	slog.New(slog.NewJSONHandler(&buf, nil)).Warn("readiness check failed", errAttrs(err)...)
	var l map[string]any
	if e := json.Unmarshal(buf.Bytes(), &l); e != nil {
		t.Fatalf("line %q: %v", buf.String(), e)
	}
	if l["error"] != err.Error() || l["s3_status"] != 503.0 {
		t.Errorf("line = %v", l)
	}
	absent(t, l, "s3_code", "code")
}

func TestAccessLogUnknownSite(t *testing.T) {
	l := oneLine(t, slog.LevelInfo, server.AccessRecord{
		Method: http.MethodGet, Path: "/v1/scan/NOPE", Status: http.StatusBadRequest, Code: scan.UnknownSite, Bytes: 55,
		Scan: &server.ScanRecord{Site: "NOPE", Source: "l2", Format: "png"},
	})
	if l["level"] != "INFO" || l["status"] != 400.0 || l["error"] != "unknown_site" || l["site"] != "NOPE" {
		t.Errorf("line = %v", l)
	}
	if _, ok := l["scan_time"]; ok {
		t.Error("a failed request logged scan_time")
	}
}

func TestAccessLogProbesAreDebug(t *testing.T) {
	for _, rec := range []server.AccessRecord{
		{Method: http.MethodGet, Path: "/health", Status: http.StatusOK},
		{Method: http.MethodGet, Path: "/ready", Status: http.StatusServiceUnavailable},
	} {
		if lines := logLines(t, slog.LevelInfo, rec); len(lines) != 0 {
			t.Errorf("%s at INFO wrote %v", rec.Path, lines)
		}
		l := oneLine(t, slog.LevelDebug, rec)
		if l["level"] != "DEBUG" || l["msg"] != "request" || l["path"] != rec.Path {
			t.Errorf("%s at DEBUG = %v", rec.Path, l)
		}
	}
}

func TestAccessLogWarningLevel(t *testing.T) {
	if lines := logLines(t, slog.LevelWarn, servedRecord()); len(lines) != 0 {
		t.Errorf("a served scan at WARNING wrote %v", lines)
	}
	full := server.AccessRecord{
		Method: http.MethodGet, Path: "/v1/scan/KATX", Status: http.StatusServiceUnavailable, Code: scan.QueueFull,
		Scan: &server.ScanRecord{Site: "KATX", Source: "l2", Format: "png"},
	}
	if l := oneLine(t, slog.LevelWarn, full); l["level"] != "WARN" || l["msg"] != "scan" || l["error"] != "queue_full" {
		t.Errorf("queue_full = %v", l)
	}
	gone := server.AccessRecord{
		Method: http.MethodGet, Path: "/v1/scan/KATX", Status: http.StatusInternalServerError, Code: scan.Internal, ClientGone: true,
		Scan: &server.ScanRecord{Site: "KATX", Source: "l2", Format: "png"},
	}
	if lines := logLines(t, slog.LevelWarn, gone); len(lines) != 0 {
		t.Errorf("a client hang-up at WARNING wrote %v", lines)
	}
	if l := oneLine(t, slog.LevelInfo, gone); l["level"] != "INFO" || l["client_gone"] != true {
		t.Errorf("hang-up at INFO = %v", l)
	}
}

func TestAccessLogCause(t *testing.T) {
	cause := &scan.Error{Code: scan.Internal, Detail: "internal error", Err: &s3.ResponseError{Status: 403, Code: "AccessDenied"}}
	rec := server.AccessRecord{
		Method: http.MethodGet, Path: "/v1/scan/KATX", Status: http.StatusInternalServerError, Code: scan.Internal, Cause: cause,
		Scan: &server.ScanRecord{Site: "KATX", Source: "l2", Format: "png"},
	}
	l := oneLine(t, slog.LevelDebug, rec)
	if l["level"] != "WARN" || l["msg"] != "scan" || l["error"] != "internal" {
		t.Errorf("line = %v", l)
	}
	if l["cause"] != cause.Error() || l["s3_code"] != "AccessDenied" || l["s3_status"] != 403.0 {
		t.Errorf("cause fields = %v %v %v", l["cause"], l["s3_code"], l["s3_status"])
	}
	if _, ok := l["code"]; ok {
		t.Error("the line repeats the code under code")
	}
	off := server.AccessRecord{Method: http.MethodGet, Path: "/ready", Status: http.StatusInternalServerError, Code: scan.Internal, Cause: errors.New("panic")}
	if l := oneLine(t, slog.LevelDebug, off); l["level"] != "WARN" || l["msg"] != "request" {
		t.Errorf("off-route cause = %v", l)
	}
}

func TestAccessLogClipsClientStrings(t *testing.T) {
	rec := servedRecord()
	long := strings.Repeat("K", 1024)
	rec.Path, rec.Scan.Site, rec.Scan.Product = "/v1/scan/"+long, long, long
	l := oneLine(t, slog.LevelInfo, rec)
	for _, k := range []string{"path", "site"} {
		if s, _ := l[k].(string); len(s) > clipBytes+len("…") {
			t.Errorf("%s logged %d bytes", k, len(s))
		}
	}
	if l["product"] != "N0B" {
		t.Errorf("product = %v, want the served product", l["product"])
	}
}

// Go accepts any token as a method, so the method is a client string too.
func TestAccessLogClipsMethod(t *testing.T) {
	rec := server.AccessRecord{Method: strings.Repeat("A", 1024), Path: "/x", Status: http.StatusNotFound, Code: scan.Unsupported}
	l := oneLine(t, slog.LevelDebug, rec)
	if s, _ := l["method"].(string); len(s) > clipBytes+len("…") {
		t.Errorf("method logged %d bytes", len(s))
	}
}

func TestClipKeepsUTF8(t *testing.T) {
	if got := clip("KATX"); got != "KATX" {
		t.Errorf("clip(KATX) = %q", got)
	}
	got := clip(strings.Repeat("a", clipBytes-1) + "é" + "zzz")
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || len(got) > clipBytes+len("…") {
		t.Errorf("clip = %q (%d bytes)", got, len(got))
	}
	if exact := strings.Repeat("a", clipBytes); clip(exact) != exact {
		t.Error("a string of exactly clipBytes was cut")
	}
}

// build wires the access line: an unknown site writes one INFO scan line and
// a probe writes nothing at INFO (issue #32's acceptance, end to end through
// the API handler; no network: the site is rejected before any S3 call).
func TestBuildLogsScanRequests(t *testing.T) {
	cfg, err := loadConfig(lookupFrom(nil), 2)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	p, err := build(t.Context(), cfg, slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err != nil {
		t.Fatal(err)
	}
	if got := status(t, p.API, "/health"); got != http.StatusOK {
		t.Fatalf("/health = %d", got)
	}
	if got := status(t, p.API, "/v1/scan/NOPE"); got != http.StatusBadRequest {
		t.Fatalf("/v1/scan/NOPE = %d", got)
	}
	var scans []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		if m["path"] == "/health" {
			t.Errorf("/health logged at INFO: %v", m)
		}
		if m["msg"] == "scan" {
			scans = append(scans, m)
		}
	}
	if len(scans) != 1 || scans[0]["error"] != "unknown_site" || scans[0]["status"] != 400.0 || scans[0]["level"] != "INFO" {
		t.Errorf("scan lines = %v", scans)
	}
}

// The scan line's keys come in the documented order. error and the served
// fields never appear together, so a failed and a served line each check
// their own keys.
func TestAccessLogKeyOrder(t *testing.T) {
	served := servedRecord()
	served.Scan.Require = "sweep"
	failed := server.AccessRecord{
		Method: http.MethodGet, Path: "/v1/scan/NOPE", Status: http.StatusBadRequest, Code: scan.UnknownSite, Bytes: 55,
		Scan: &server.ScanRecord{Site: "NOPE", Source: "l2", Format: "png", Product: "velocity", Require: "sweep"},
	}
	for name, tc := range map[string]struct {
		rec   server.AccessRecord
		order []string
	}{
		"served": {served, []string{"method", "path", "status", "duration_ms", "bytes", "site", "source", "format", "product", "require", "scan_time", "data_age_seconds", "complete"}},
		"failed": {failed, []string{"method", "path", "status", "error", "duration_ms", "bytes", "site", "source", "format", "product", "require"}},
	} {
		var buf bytes.Buffer
		accessLog(slog.New(slog.NewJSONHandler(&buf, nil)))(t.Context(), tc.rec)
		var pos []int
		for _, k := range tc.order {
			pos = append(pos, strings.Index(buf.String(), `"`+k+`":`))
		}
		if slices.Contains(pos, -1) || !slices.IsSorted(pos) {
			t.Errorf("%s: key positions %v in %s", name, pos, buf.String())
		}
	}
}
