package readiness

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/render/geojson"
	"github.com/jacaudi/radar/internal/render/png"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
)

// ports test_readiness_checks.py (sites_table, timed), test_readiness_monitor.py
// (bucket checks) and test_readiness_smoke.py.

// errHas reports whether err's text contains want. The text is the contract
// under test: it is what /ready shows an operator.
func errHas(err error, want string) bool {
	return err != nil && strings.Contains(err.Error(), want) //nolint:tricorder // errstrcmp: the failure detail text is the contract under test
}

func detailOf(t *testing.T, c Check) (string, error) {
	t.Helper()
	return c.run(t.Context())
}

func TestSitesTablePassesAndIsRequiredStatic(t *testing.T) {
	c := SitesTable()
	if c.Name != "sites_table" || c.Kind != KindStatic || !c.Required {
		t.Fatalf("got %+v", c)
	}
	if _, err := detailOf(t, c); err != nil {
		t.Fatal(err)
	}
}

func TestBasemapDataPassesAndReportsLayers(t *testing.T) {
	c := BasemapData()
	if c.Name != "basemap_data" || c.Kind != KindStatic || !c.Required {
		t.Fatalf("got %+v", c)
	}
	detail, err := detailOf(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d+ land polygons, \d+ places`).MatchString(detail) {
		t.Fatalf("detail = %q", detail)
	}
}

func s3Fixture(t *testing.T, status int) *s3.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchBucket</Code></Error>`))
			return
		}
		_, _ = w.Write([]byte(`<ListBucketResult></ListBucketResult>`))
	}))
	t.Cleanup(srv.Close)
	return s3.New("a-bucket", "us-east-1", s3.WithBaseURL(srv.URL))
}

func TestS3CheckPassesAgainstAReachableBucket(t *testing.T) {
	c := S3("s3_l3", s3Fixture(t, http.StatusOK), true)
	if c.Name != "s3_l3" || c.Kind != KindNetwork || !c.Required {
		t.Fatalf("got %+v", c)
	}
	if _, err := detailOf(t, c); err != nil {
		t.Fatal(err)
	}
}

func TestS3CheckFailsAndSaysWhy(t *testing.T) {
	c := S3("s3_l2", s3Fixture(t, http.StatusNotFound), false)
	if c.Required {
		t.Fatal("required flag not carried")
	}
	_, err := detailOf(t, c)
	if !errHas(err, "NoSuchBucket") {
		t.Fatalf("err = %v, want the S3 code named", err)
	}
	if errHas(err, "a-bucket") {
		t.Fatalf("the bucket name leaked: %v", err)
	}
}

func TestRunMatchesRunDetail(t *testing.T) {
	c := S3("s3_l2", s3Fixture(t, http.StatusNotFound), true)
	if err := c.Run(t.Context()); err == nil {
		t.Fatal("Run must report the same failure as RunDetail")
	}
}

// ---- smoke_decode_l2

func TestSmokeDecodeL2PassesAndReportsARealRayCount(t *testing.T) {
	c := SmokeDecodeL2(true)
	if c.Name != "smoke_decode_l2" || c.Kind != KindStartup || !c.Required {
		t.Fatalf("got %+v", c)
	}
	detail, err := detailOf(t, c)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(\d+) rays`).FindStringSubmatch(detail)
	if m == nil {
		t.Fatalf("detail = %q", detail)
	}
	if rays, _ := strconv.Atoi(m[1]); rays < 1 {
		t.Fatalf("rays = %d", rays)
	}
}

// §7.3: a Level III-only deployment must not be held out by a decode path it
// never uses. The check still runs and is still reported.
func TestSmokeDecodeL2IsRequiredOnlyWhenLevelIIIs(t *testing.T) {
	if SmokeDecodeL2(false).Required {
		t.Fatal("required flag not carried")
	}
}

func TestSmokeDecodeL2FailsClosedWhenTheFixtureIsMissing(t *testing.T) {
	c := smokeDecodeL2(true, func(string) ([]byte, error) { return nil, errors.New("l2 fixture missing") })
	if _, err := detailOf(t, c); !errHas(err, "l2 fixture missing") {
		t.Fatalf("err = %v", err)
	}
}

func TestSmokeDecodeL2FailsOnGarbage(t *testing.T) {
	c := smokeDecodeL2(true, func(string) ([]byte, error) { return []byte("not a volume"), nil })
	if _, err := detailOf(t, c); err == nil {
		t.Fatal("a fixture that does not decode must fail the check")
	}
}

// ---- smoke_render

// recorder is a renderer that records what it was asked to draw.
type recorder struct {
	opts    scan.RenderOptions
	excl    []bool
	scan    *scan.DecodedScan
	payload []byte
	err     error
	calls   int
}

func (r *recorder) Render(_ context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error) {
	r.calls++
	r.opts, r.excl, r.scan = opts, slices.Clone(excluded), d
	return r.payload, nil, r.err
}

func fakeFormats(t *testing.T, cfg config.Config) (formats []smokeFormat, pngR, geoR *recorder) {
	t.Helper()
	pngR = &recorder{payload: []byte("png-bytes")}
	geoR = &recorder{payload: []byte("geojson-bytes!")}
	return []smokeFormat{
		{name: "png", floor: cfg.Style.ClutterMinDBZ, r: pngR},
		{name: "geojson", floor: cfg.GeoJSONMinDBZ, r: geoR},
	}, pngR, geoR
}

func embeddedRead(name string) ([]byte, error) { return smokeFS.ReadFile("smokedata/" + name) }

// Task 22's note: without Floors the GeoJSON renderer silently falls back to
// contouring whole quads, and the smoke render would pass anyway.
func TestSmokeRenderSetsFloorsForEveryFormat(t *testing.T) {
	cfg := testConfig(t)
	cfg.Style.ClutterMinDBZ = 7
	cfg.GeoJSONMinDBZ = 33
	formats, pngR, geoR := fakeFormats(t, cfg)
	if _, err := detailOf(t, smokeRender(cfg, formats, embeddedRead)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		rec  *recorder
		want float64
	}{{"png", pngR, 7}, {"geojson", geoR, 33}} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.rec.calls != 1 {
				t.Fatalf("rendered %d times", tc.rec.calls)
			}
			f := tc.rec.opts.Floors
			if f == nil {
				t.Fatal("opts.Floors not set: the GeoJSON renderer would fall back to whole-quad contouring")
			}
			if f.MinDBZ != tc.want || f.MinRHO != cfg.Style.ClutterMinRhoHV {
				t.Fatalf("floors = %+v, want MinDBZ %v MinRHO %v", *f, tc.want, cfg.Style.ClutterMinRhoHV)
			}
			if len(tc.rec.excl) != tc.rec.scan.NRays()*tc.rec.scan.NGates {
				t.Fatalf("mask has %d gates for a %dx%d sweep", len(tc.rec.excl), tc.rec.scan.NRays(), tc.rec.scan.NGates)
			}
		})
	}
}

func TestSmokeRenderAppliesTheRangeClipBeforeRendering(t *testing.T) {
	cfg := testConfig(t)
	cfg.RangeLimitKM = 50
	formats, pngR, _ := fakeFormats(t, cfg)
	if _, err := detailOf(t, smokeRender(cfg, formats, embeddedRead)); err != nil {
		t.Fatal(err)
	}
	d := pngR.scan
	// Beyond the clip every gate is NaN: the sweep is 230 km otherwise.
	farGate := int(60_000/d.GateSpacingM) + 1
	unclipped := 0
	for i := range d.NRays() {
		if !math.IsNaN(float64(d.REF[i*d.NGates+farGate])) {
			unclipped++
		}
	}
	if unclipped != 0 {
		t.Errorf("%d rays still hold data at gate %d (beyond 50 km): the range clip did not run", unclipped, farGate)
	}
}

func TestSmokeRenderPassesAndNamesBothFormats(t *testing.T) {
	cfg := testConfig(t)
	formats, _, _ := fakeFormats(t, cfg)
	c := smokeRender(cfg, formats, embeddedRead)
	if c.Name != "smoke_render" || c.Kind != KindStartup || !c.Required {
		t.Fatalf("got %+v", c)
	}
	detail, err := detailOf(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if want := "png+geojson rendered from fixture (9B png, 14B geojson)"; detail != want {
		t.Fatalf("detail = %q, want %q", detail, want)
	}
}

func TestSmokeRenderNamesTheFormatThatFailed(t *testing.T) {
	for _, failing := range []string{"png", "geojson"} {
		t.Run(failing, func(t *testing.T) {
			cfg := testConfig(t)
			formats, pngR, geoR := fakeFormats(t, cfg)
			rec := map[string]*recorder{"png": pngR, "geojson": geoR}[failing]
			rec.err = errors.New("linker failure")
			if _, err := detailOf(t, smokeRender(cfg, formats, embeddedRead)); !errHas(err, failing) || !errHas(err, "linker failure") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestSmokeRenderRejectsAnEmptyPayload(t *testing.T) {
	cfg := testConfig(t)
	formats, _, geoR := fakeFormats(t, cfg)
	geoR.payload = nil
	if _, err := detailOf(t, smokeRender(cfg, formats, embeddedRead)); !errHas(err, "geojson renderer returned an empty payload") {
		t.Fatalf("err = %v", err)
	}
}

func TestSmokeRenderFailsClosedWhenTheFixtureIsMissing(t *testing.T) {
	cfg := testConfig(t)
	formats, _, _ := fakeFormats(t, cfg)
	c := smokeRender(cfg, formats, func(string) ([]byte, error) { return nil, errors.New("smoke fixture missing") })
	if _, err := detailOf(t, c); !errHas(err, "smoke fixture missing") {
		t.Fatalf("err = %v", err)
	}
}

func TestSmokeRenderStopsOnACancelledContext(t *testing.T) {
	cfg := testConfig(t)
	formats, _, _ := fakeFormats(t, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := smokeRender(cfg, formats, embeddedRead).run(ctx); err == nil {
		t.Fatal("a cancelled context must fail the render")
	}
}

// The real renderers, end to end: a PNG render is milliseconds or more, never
// microseconds, and GeoJSON has bands to draw.
func TestSmokeRenderWithTheRealRenderers(t *testing.T) {
	cfg := testConfig(t)
	p, err := png.New(cfg.Style, "test")
	if err != nil {
		t.Fatal(err)
	}
	var levels []float64
	for _, v := range cfg.DBZLevelValues() {
		levels = append(levels, float64(v))
	}
	g := geojson.New(levels, cfg.GeoJSONDecimate, cfg.Style.VMin, cfg.Style.VMax)
	c := SmokeRender(cfg, p, g)
	detail, err := detailOf(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^png\+geojson rendered from fixture \(\d+B png, \d+B geojson\)$`).MatchString(detail) {
		t.Fatalf("detail = %q", detail)
	}
}
