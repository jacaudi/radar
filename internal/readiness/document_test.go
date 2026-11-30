package readiness

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// ports test_readiness_model.py: the /ready document is a wire contract.

var when = time.Date(2026, 9, 18, 14, 31, 2, 0, time.UTC)

func result(name, status string, required bool) CheckResult {
	return CheckResult{
		Name: name, Kind: KindStatic, Required: required, Status: status,
		Detail: "ok", LatencyMS: 0.1, CheckedAt: scan.Timestamp(when),
	}
}

func TestCheckSerializesEveryDocumentedField(t *testing.T) {
	c := result("sites_table", statusPass, true)
	c.Detail = "163 sites loaded"
	got, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	// monitor.py model.py:34-45: this key order, checked_at as ...Z, no stale.
	want := `{"name":"sites_table","kind":"static","required":true,"status":"pass",` +
		`"detail":"163 sites loaded","latency_ms":0.1,"checked_at":"2026-09-18T14:31:02Z"}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestAStaleCheckSaysSo(t *testing.T) {
	c := result("s3_l2", statusPass, true)
	c.Kind, c.Stale = KindNetwork, true
	got, _ := json.Marshal(c)
	if !strings.HasSuffix(string(got), `"checked_at":"2026-09-18T14:31:02Z","stale":true}`) {
		t.Fatalf("stale missing or misplaced: %s", got)
	}
}

func TestDocumentReadiness(t *testing.T) {
	stale := result("s3_l2", statusPass, true)
	stale.Stale = true
	tests := []struct {
		name   string
		checks []CheckResult
		want   bool
	}{
		{"every_required_passes", []CheckResult{result("a", statusPass, true), result("b", statusPass, true)}, true},
		{"failed_required", []CheckResult{result("a", statusPass, true), result("b", statusFail, true)}, false},
		{"failed_optional_is_ignored", []CheckResult{result("a", statusPass, true), result("s3_l3", statusFail, false)}, true},
		{"stale_counts_as_failing", []CheckResult{stale}, false},
		{"empty_is_never_ready", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDocument("1.4.0", tc.checks)
			if d.Ready() != tc.want {
				t.Fatalf("Ready() = %v, want %v", d.Ready(), tc.want)
			}
			wantStatus := map[bool]string{true: "ready", false: "not_ready"}[tc.want]
			if d.Status != wantStatus {
				t.Fatalf("Status = %q, want %q", d.Status, wantStatus)
			}
		})
	}
}

func TestOptionalCheckIsStillReported(t *testing.T) {
	d := newDocument("1.4.0", []CheckResult{result("a", statusPass, true), result("s3_l3", statusFail, false)})
	raw, _ := json.Marshal(d)
	if !strings.Contains(string(raw), `"name":"s3_l3"`) {
		t.Fatalf("optional check missing: %s", raw)
	}
}

func TestDocumentCarriesStatusVersionAndChecksInOrder(t *testing.T) {
	d := newDocument("1.4.0", []CheckResult{result("first", statusPass, true), result("second", statusPass, true)})
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	iStatus, iVersion, iChecks := strings.Index(s, `"status"`), strings.Index(s, `"version"`), strings.Index(s, `"checks"`)
	if iStatus != 1 || iVersion < iStatus || iChecks < iVersion {
		t.Fatalf("key order wrong: %s", s)
	}
	if strings.Index(s, `"first"`) > strings.Index(s, `"second"`) {
		t.Fatalf("check order wrong: %s", s)
	}
	if !strings.Contains(s, `"version":"1.4.0"`) {
		t.Fatalf("version missing: %s", s)
	}
}

func TestEmptyChecksMarshalAsArray(t *testing.T) {
	raw, _ := json.Marshal(newDocument("v", nil))
	if !strings.Contains(string(raw), `"checks":[]`) {
		t.Fatalf("empty checks must be [], not null: %s", raw)
	}
}
