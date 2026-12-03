package metrics

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/cache"
	"github.com/jacaudi/radar/internal/queue"
)

func scrape(t *testing.T, h http.Handler) (string, http.Header) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status = %d", rec.Code)
	}
	return rec.Body.String(), rec.Header()
}

func newMetrics(t *testing.T) (*Instruments, http.Handler) {
	t.Helper()
	inst, h, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return inst, h
}

func TestRecordedValuesAppearInTheExposition(t *testing.T) {
	inst, h := newMetrics(t)
	inst.Request("l2", "png", "ok")
	body, _ := scrape(t, h)
	if !strings.Contains(body, "radar_requests_total") || !strings.Contains(body, `source="l2"`) {
		t.Fatalf("exposition lacks the recorded counter:\n%s", body)
	}
}

func TestDefaultCollectorsAreAbsent(t *testing.T) {
	_, h := newMetrics(t)
	body, _ := scrape(t, h)
	for _, bad := range []string{"go_gc_duration_seconds", "go_goroutines", "process_cpu_seconds_total", "go_info"} {
		if strings.Contains(body, bad) {
			t.Errorf("exposition contains default collector %q", bad)
		}
	}
}

func TestRenderDurationBucketsCoverARealRender(t *testing.T) {
	inst, h := newMetrics(t)
	inst.RenderDuration("l2", "png", 14*time.Second)
	body, _ := scrape(t, h)
	for _, le := range []string{"0.5", "1", "2", "5", "10", "15", "20", "30", "45", "60", "90", "120"} {
		if !strings.Contains(body, `le="`+le+`"`) {
			t.Errorf("missing bucket le=%q", le)
		}
	}
	if !strings.Contains(body, `radar_render_duration_seconds_bucket{`) {
		t.Error("histogram family not named radar_render_duration_seconds")
	}
}

func TestEndpointServesTextExpositionUncached(t *testing.T) {
	_, h := newMetrics(t)
	_, hdr := scrape(t, h)
	ct := hdr.Get("Content-Type")
	if !strings.HasPrefix(ct, "text/plain") || !strings.Contains(ct, "version=0.0.4") {
		t.Errorf("Content-Type = %q", ct)
	}
	if got := hdr.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestInstancesDoNotCollide(t *testing.T) {
	a, ha := newMetrics(t)
	_, hb := newMetrics(t)
	a.Request("l2", "png", "ok")
	if body, _ := scrape(t, hb); strings.Contains(body, "radar_requests_total") {
		t.Error("second instance sees the first's counter")
	}
	if body, _ := scrape(t, ha); !strings.Contains(body, "radar_requests_total") {
		t.Error("first instance lost its counter")
	}
}

var sampleName = regexp.MustCompile(`(?m)^([a-zA-Z_:][a-zA-Z0-9_:]*)[{ ]`)

// families returns the sorted metric family names of an exposition's samples,
// histogram suffixes folded into their family.
func families(body string) []string {
	set := map[string]bool{}
	for _, m := range sampleName.FindAllStringSubmatch(body, -1) {
		n := m[1]
		for _, s := range []string{"_bucket", "_sum", "_count"} {
			n = strings.TrimSuffix(n, s)
		}
		set[n] = true
	}
	return slices.Sorted(maps.Keys(set))
}

func radarOnly(names []string) []string {
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, "radar_") {
			out = append(out, n)
		}
	}
	return out
}

func fullObservables(t *testing.T) Observables {
	t.Helper()
	q, err := queue.New(1, 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c, err := cache.New(1<<20, 10)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	return Observables{
		Checks: func() []CheckSample {
			return []CheckSample{
				{Name: "sites_table", Kind: "static", Up: true, Latency: 12 * time.Microsecond, LastPass: now},
				{Name: "s3_l2", Kind: "network", Up: false, Latency: 300 * time.Millisecond, LastPass: now.Add(-time.Minute)},
				{Name: "never_passed", Kind: "static"},
			}
		},
		Queue:         q,
		Cache:         c,
		LabelsDropped: func() int64 { return 3 },
		PublishedAge: func(time.Time) map[[3]string]float64 {
			return map[[3]string]float64{{"KTLX", "l2", "png"}: 42}
		},
	}
}

var designAdditions = []string{
	"radar_cache_bytes", "radar_cache_entries", "radar_prewarm_total",
	"radar_prewarm_published_age_seconds", "radar_discovery_duration_seconds",
	"radar_discovery_fallback_total", "radar_labels_dropped_total",
	"radar_require_served_total",
}

func TestExpositionNamesMatchPython(t *testing.T) {
	ref, err := os.ReadFile("../../testdata/reference/metrics_python.txt")
	if err != nil {
		t.Fatal(err)
	}
	inst, h := newMetrics(t)
	if err := inst.RegisterObservables(fullObservables(t)); err != nil {
		t.Fatal(err)
	}
	inst.Request("l2", "png", "ok")
	inst.RenderDuration("l2", "png", time.Second)
	body, _ := scrape(t, h)

	got := families(body)
	t.Logf("go families: %v", got)
	t.Logf("python families: %v", families(string(ref)))
	var goRadar []string
	for _, n := range radarOnly(got) {
		if !slices.Contains(designAdditions, n) {
			goRadar = append(goRadar, n)
		}
	}
	want := radarOnly(families(string(ref)))
	if !slices.Equal(goRadar, want) {
		t.Errorf("radar_* families\n got  %v\n want %v", goRadar, want)
	}
}

func TestNewMetricsPresent(t *testing.T) {
	inst, h := newMetrics(t)
	if err := inst.RegisterObservables(fullObservables(t)); err != nil {
		t.Fatal(err)
	}
	inst.Prewarm("KTLX", "l2", "png", "ok")
	inst.DiscoveryDuration("l2", time.Second)
	inst.DiscoveryFallback("l2", "rotation")
	inst.RequireServed("l2", "sweep", "newest")
	body, _ := scrape(t, h)
	got := families(body)
	// The exporter puts otel_scope_* labels first, so find the line by prefix
	// and check each label and the value separately.
	var served bool
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, "radar_require_served_total{") &&
			strings.Contains(line, `require="sweep"`) &&
			strings.Contains(line, `rung="newest"`) &&
			strings.Contains(line, `source="l2"`) &&
			strings.HasSuffix(line, " 1") {
			served = true
		}
	}
	if !served {
		t.Error("exposition lacks a radar_require_served_total line for l2/sweep/newest with value 1")
	}
	for _, n := range designAdditions {
		if !slices.Contains(got, n) {
			t.Errorf("missing %s", n)
		}
	}
	for _, line := range []string{
		`radar_dependency_up{kind="network",name="s3_l2"`,
		`radar_prewarm_published_age_seconds{`,
		`radar_labels_dropped_total{`,
	} {
		if !strings.Contains(body, line) {
			t.Errorf("exposition lacks %q", line)
		}
	}
	if strings.Contains(body, `last_success_timestamp_seconds{name="never_passed"`) {
		t.Error("a check that never passed exports a last-success timestamp")
	}
}

func TestScrapeRacesRequests(t *testing.T) {
	inst, h := newMetrics(t)
	o := fullObservables(t)
	if err := inst.RegisterObservables(o); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				inst.Request("l2", "png", "ok")
				inst.RenderDuration("l2", "png", time.Millisecond)
				release, err := o.Queue.Admit(t.Context())
				if err == nil {
					release()
				}
				o.Cache.Len()
			}
		})
	}
	for range 50 {
		scrape(t, h)
	}
	wg.Wait()
}

func TestDiscoveryDurationBucketsAreSecondScale(t *testing.T) {
	inst, h := newMetrics(t)
	inst.DiscoveryDuration("l2", 300*time.Millisecond)
	body, _ := scrape(t, h)
	for _, le := range []string{"0.05", "0.1", "0.25", "0.5", "1", "2", "5", "10", "30"} {
		hasFamily := strings.Contains(body, `radar_discovery_duration_seconds_bucket{`)
		if !hasFamily || !strings.Contains(body, `le="`+le+`"`) {
			t.Errorf("discovery histogram lacks bucket le=%q", le)
		}
	}
}

var labelSet = regexp.MustCompile(`(?m)^(radar_[a-zA-Z0-9_]+)\{([^}]*)\}`)
var labelKey = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="`)

// labelKeys maps each radar_* family to its sorted label keys, ignoring le
// and the otel_scope_* labels.
func labelKeys(body string) map[string][]string {
	sets := map[string]map[string]bool{}
	for _, m := range labelSet.FindAllStringSubmatch(body, -1) {
		fam := m[1]
		for _, s := range []string{"_bucket", "_sum", "_count"} {
			fam = strings.TrimSuffix(fam, s)
		}
		if sets[fam] == nil {
			sets[fam] = map[string]bool{}
		}
		for _, k := range labelKey.FindAllStringSubmatch(m[2], -1) {
			if k[1] != "le" && !strings.HasPrefix(k[1], "otel_scope_") {
				sets[fam][k[1]] = true
			}
		}
	}
	out := map[string][]string{}
	for fam, set := range sets {
		out[fam] = slices.Sorted(maps.Keys(set))
	}
	return out
}

func TestLabelKeysMatchPython(t *testing.T) {
	ref, err := os.ReadFile("../../testdata/reference/metrics_python.txt")
	if err != nil {
		t.Fatal(err)
	}
	inst, h := newMetrics(t)
	if err := inst.RegisterObservables(fullObservables(t)); err != nil {
		t.Fatal(err)
	}
	inst.Request("l2", "png", "ok")
	inst.RenderDuration("l2", "png", time.Second)
	body, _ := scrape(t, h)
	got := labelKeys(body)
	for fam, want := range labelKeys(string(ref)) {
		if !slices.Equal(got[fam], want) {
			t.Errorf("%s label keys = %v, want %v", fam, got[fam], want)
		}
	}
}
