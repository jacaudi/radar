package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

// A served scan is one record with what was asked and what was served.
func TestAccessRecordServed(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX?source=l2")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	r := only(t, e)
	if r.Method != http.MethodGet || r.Path != "/v1/scan/ATX" {
		t.Errorf("request = %s %s", r.Method, r.Path)
	}
	if r.Status != http.StatusOK || r.Code != "" || r.Cause != nil || r.ClientGone {
		t.Errorf("outcome = status %d code %q cause %v gone %v", r.Status, r.Code, r.Cause, r.ClientGone)
	}
	if r.Bytes != int64(rec.Body.Len()) {
		t.Errorf("bytes = %d, want %d", r.Bytes, rec.Body.Len())
	}
	if r.Duration <= 0 {
		t.Errorf("duration = %v", r.Duration)
	}
	if r.Scan == nil {
		t.Fatal("no scan record")
	}
	if got := *r.Scan; got.Site != "ATX" || got.Source != "l2" || got.Format != "png" || got.Product != "" || got.Require != "" {
		t.Errorf("scan = %+v", got)
	}
	if r.Scan.Served == nil || r.Scan.Served.Product != testProduct {
		t.Errorf("served = %+v", r.Scan.Served)
	}
}

// An unknown site keeps the site as sent and the code that went out.
func TestAccessRecordUnknownSite(t *testing.T) {
	e := newEnv(t)
	wantEnvelope(t, e.get(t, "/v1/scan/NOPE"), http.StatusBadRequest, "unknown_site")
	r := only(t, e)
	if r.Status != http.StatusBadRequest || r.Code != scan.UnknownSite {
		t.Errorf("outcome = %d %q", r.Status, r.Code)
	}
	if r.Scan == nil || r.Scan.Site != "NOPE" || r.Scan.Served != nil {
		t.Errorf("scan = %+v", r.Scan)
	}
}

// A request Huma rejects before the handler runs still has its request fields
// and the code Huma's envelope carried.
func TestAccessRecordValidationFailure(t *testing.T) {
	e := newEnv(t)
	wantEnvelope(t, e.get(t, "/v1/scan/ATX?width=abc&source=l3&require=sweep"), http.StatusBadRequest, "unsupported")
	r := only(t, e)
	if r.Status != http.StatusBadRequest || r.Code != scan.Unsupported {
		t.Errorf("outcome = %d %q", r.Status, r.Code)
	}
	if r.Scan == nil {
		t.Fatal("no scan record")
	}
	if got := *r.Scan; got.Site != "ATX" || got.Source != "l3" || got.Format != "png" || got.Require != "sweep" {
		t.Errorf("scan = %+v", got)
	}
}

// Requests that never reach the scan operation have no scan record; the
// router's own answers carry the envelope's code.
func TestAccessRecordOffTheScanOperation(t *testing.T) {
	for _, tc := range []struct {
		method, target string
		status         int
		code           scan.ErrorCode
	}{
		{http.MethodGet, "/health", http.StatusOK, ""},
		{http.MethodGet, "/ready", http.StatusOK, ""},
		{http.MethodGet, "/nope", http.StatusNotFound, scan.Unsupported},
		{http.MethodPost, "/v1/scan/ATX", http.StatusMethodNotAllowed, scan.Unsupported},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			e := newEnv(t, func(c *envCfg) { c.ready = &readyStub{status: http.StatusOK, body: readyDoc} })
			do(t, e.h, tc.method, tc.target)
			r := only(t, e)
			if r.Scan != nil {
				t.Errorf("scan = %+v, want nil", r.Scan)
			}
			if r.Status != tc.status || r.Code != tc.code || r.Method != tc.method {
				t.Errorf("record = %s %d %q, want %s %d %q", r.Method, r.Status, r.Code, tc.method, tc.status, tc.code)
			}
		})
	}
}

// HEAD reaches the scan operation through its GET pattern.
func TestAccessRecordHead(t *testing.T) {
	e := newEnv(t)
	do(t, e.h, http.MethodHead, "/v1/scan/NOPE")
	r := only(t, e)
	if r.Method != http.MethodHead || r.Scan == nil || r.Status != http.StatusBadRequest || r.Code != scan.UnknownSite {
		t.Errorf("record = %+v", r)
	}
}

// queue_full is a 503 the service did not fail on: no cause.
func TestAccessRecordQueueFull(t *testing.T) {
	e := newEnv(t)
	e.png.set(func(r *fakeRenderer) { r.err = &scan.Error{Code: scan.QueueFull, Detail: "busy"} })
	e.get(t, "/v1/scan/ATX")
	r := only(t, e)
	if r.Status != http.StatusServiceUnavailable || r.Code != scan.QueueFull || r.Cause != nil || r.ClientGone {
		t.Errorf("record = %+v", r)
	}
}

// A panic before the response is an internal 500 with its cause.
func TestAccessRecordPanicBeforeWrite(t *testing.T) {
	e := newEnv(t, func(c *envCfg) { c.ready = &readyStub{panicv: "boom"} })
	e.get(t, "/ready")
	r := only(t, e)
	if r.Status != http.StatusInternalServerError || r.Code != scan.Internal || r.Cause == nil {
		t.Errorf("record = %+v", r)
	}
}

// A panic's cause does not repeat the request path: the path is client input,
// and the access line already carries it, cut to size.
func TestAccessRecordPanicCauseOmitsPath(t *testing.T) {
	e := newEnv(t, func(c *envCfg) { c.ready = &readyStub{panicv: "boom"} })
	e.get(t, "/ready")
	r := only(t, e)
	if r.Cause == nil || strings.Contains(r.Cause.Error(), "/ready") {
		t.Errorf("cause = %v, want one without the path", r.Cause)
	}
	if !strings.Contains(r.Cause.Error(), "boom") {
		t.Errorf("cause = %v, want the panic value", r.Cause)
	}
}

// A panic inside the scan operation keeps the scan record and its cause, so
// cmd/radar logs it as a WARN scan line.
func TestAccessRecordPanicInScan(t *testing.T) {
	e := newEnv(t)
	e.png.set(func(r *fakeRenderer) { r.panicv = "render exploded" })
	wantEnvelope(t, e.get(t, "/v1/scan/ATX"), http.StatusInternalServerError, "internal")
	r := only(t, e)
	if r.Scan == nil || r.Scan.Site != "ATX" || r.Scan.Served != nil {
		t.Errorf("scan = %+v, want the request fields and nothing served", r.Scan)
	}
	if r.Cause == nil || r.Code != scan.Internal || r.Status != http.StatusInternalServerError {
		t.Errorf("record = %+v", r)
	}
}

// A panic after the response started keeps the status the client saw, but the
// record says the request failed; no second envelope is written.
func TestAccessRecordPanicAfterWrite(t *testing.T) {
	e := newEnv(t, func(c *envCfg) {
		c.ready = &readyStub{status: http.StatusOK, body: readyDoc, panicv: "boom", writeFirst: true}
	})
	rec := e.get(t, "/ready")
	if rec.Body.String() != readyDoc {
		t.Errorf("body = %q, want only the ready document", rec.Body.String())
	}
	r := only(t, e)
	if r.Status != http.StatusOK || r.Code != scan.Internal || r.Cause == nil {
		t.Errorf("record = %+v", r)
	}
	if r.Bytes != int64(len(readyDoc)) {
		t.Errorf("bytes = %d, want %d", r.Bytes, len(readyDoc))
	}
}

// http.ErrAbortHandler is recorded once and then re-raised, so net/http still
// aborts the response.
func TestAccessRecordAbortHandler(t *testing.T) {
	e := newEnv(t, func(c *envCfg) { c.ready = &readyStub{panicv: http.ErrAbortHandler} })
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler { //nolint:errorlint // the sentinel is compared by identity, as net/http does
				t.Errorf("recovered %v, want http.ErrAbortHandler", v)
			}
		}()
		e.get(t, "/ready")
	}()
	r := only(t, e)
	if r.Cause != nil {
		t.Errorf("an abort carried a cause: %v", r.Cause)
	}
}
