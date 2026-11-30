package readiness

import (
	"math"

	"github.com/jacaudi/radar/internal/scan"
)

// The check kinds (model.py CheckKind, plus the inline live kind).
const (
	// KindStatic checks are evaluated at boot and latched; a failed one is retried.
	KindStatic = "static"
	// KindStartup checks are evaluated once at boot and latched pass or fail.
	KindStartup = "startup"
	// KindNetwork checks are refreshed on the READY_CACHE_SECONDS interval.
	KindNetwork = "network"
	// KindLive is the render queue, evaluated inline on every probe.
	KindLive = "live"
)

const (
	statusPass = "pass"
	statusFail = "fail"
)

// CheckResult is one dependency, its verdict, and enough detail to act on it
// (model.py CheckResult.to_dict: this key order). Stale is a network result
// older than three TTLs; it is reported and counts as failing.
type CheckResult struct {
	Name      string         `json:"name"`
	Kind      string         `json:"kind"`
	Required  bool           `json:"required"`
	Status    string         `json:"status"`
	Detail    string         `json:"detail"`
	LatencyMS float64        `json:"latency_ms"`
	CheckedAt scan.Timestamp `json:"checked_at"`
	// Only when true: a healthy document carries no field whose every value
	// is false.
	Stale bool `json:"stale,omitzero"`
}

// Passing reports whether the check passed and is not stale.
func (c CheckResult) Passing() bool { return c.Status == statusPass && !c.Stale }

// Document is the /ready body (model.py ReadinessSnapshot.to_dict).
type Document struct {
	Status  string        `json:"status"`
	Version string        `json:"version"`
	Checks  []CheckResult `json:"checks"`
}

// newDocument builds the document and its verdict from the checks.
func newDocument(version string, checks []CheckResult) Document {
	if len(checks) == 0 {
		checks = []CheckResult{} //nolint:revive // a non-nil empty slice marshals as [], a nil one as null
	}
	d := Document{Status: "not_ready", Version: version, Checks: checks}
	if ready(checks) {
		d.Status = "ready"
	}
	return d
}

// ready is true when there ARE checks and every required one passes. The
// emptiness guard is load-bearing: all-of-nothing is true, and a document that
// has looked at nothing must not claim health. Optional checks are reported
// and ignored (service design §7.3).
func ready(checks []CheckResult) bool {
	if len(checks) == 0 {
		return false
	}
	for _, c := range checks {
		if c.Required && !c.Passing() {
			return false
		}
	}
	return true
}

// Ready reports whether the document's verdict is ready.
func (d Document) Ready() bool { return d.Status == "ready" }

// roundMS rounds a millisecond figure to three places, as checks.py timed().
func roundMS(ms float64) float64 { return math.Round(ms*1000) / 1000 }
