package png

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"image"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/clutter"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

const refDir = "../../../testdata/reference"

func readRef(tb testing.TB, path string) []byte {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join(refDir, path))
	if err != nil {
		tb.Fatal(err)
	}
	if filepath.Ext(path) == ".gz" {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			tb.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(zr); err != nil {
			tb.Fatal(err)
		}
		b = buf.Bytes()
	}
	return b
}

func f32s(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

func f64s(b []byte) []float64 {
	v := make([]float64, len(b)/8)
	for i := range v {
		v[i] = math.Float64frombits(binary.LittleEndian.Uint64(b[i*8:]))
	}
	return v
}

// refSite is the site a reference id's scan came from; "" when unknown.
func refSite(id string) string {
	return map[string]string{"katx": "KATX", "ktlx-smoke": "KTLX", "l2-storm": "KIND", "tlx-n0b": "KTLX"}[id]
}

// loadScan rebuilds the decoded sweep Python produced for a reference id and
// applies the range clip the service applies between decode and render.
func loadScan(tb testing.TB, id string) *scan.DecodedScan {
	tb.Helper()
	var raw struct {
		FixedAngle   float64 `json:"fixed_angle"`
		NRays        int     `json:"nrays"`
		NGates       int     `json:"ngates"`
		FirstGateM   float64 `json:"first_gate_m"`
		GateSpacingM float64 `json:"gate_spacing_m"`
		ScanTime     string  `json:"scan_time"`
		VCP          int     `json:"vcp"`
		Lat          float64 `json:"lat"`
		Lon          float64 `json:"lon"`
		Complete     bool    `json:"complete"`
	}
	if err := json.Unmarshal(readRef(tb, id+"/decoded.json"), &raw); err != nil {
		tb.Fatal(err)
	}
	when, err := time.Parse(time.RFC3339, raw.ScanTime)
	if err != nil {
		tb.Fatal(err)
	}
	site, ok := sites.Lookup(refSite(id))
	if !ok {
		// l2-progress's site is not named in the reference; the renderer
		// only needs a code for the footer.
		site = sites.Site{Code: "XXX", ICAO: "KXXX", Lat: raw.Lat, Lon: raw.Lon}
	}
	d := &scan.DecodedScan{
		Site: site, Source: "l2", Product: "base_reflectivity", RequestedProduct: "base_reflectivity",
		ScanTime: when, UploadedAt: when, ElevationDeg: raw.FixedAngle, VCP: raw.VCP, Complete: raw.Complete,
		RadarLat: raw.Lat, RadarLon: raw.Lon,
		Azimuth:    f64s(readRef(tb, id+"/az.f64")),
		Elevation:  f64s(readRef(tb, id+"/el.f64")),
		FirstGateM: raw.FirstGateM, GateSpacingM: raw.GateSpacingM, NGates: raw.NGates,
		REF: f32s(readRef(tb, id+"/ref.f32.gz")),
	}
	if _, err := os.Stat(filepath.Join(refDir, id, "rho.f32.gz")); err == nil {
		d.RHO = f32s(readRef(tb, id+"/rho.f32.gz"))
	}
	if len(d.Azimuth) != raw.NRays || len(d.Elevation) != raw.NRays || len(d.REF) != raw.NRays*raw.NGates {
		tb.Fatalf("%s: %d rays, %d REF values, want %d x %d", id, len(d.Azimuth), len(d.REF), raw.NRays, raw.NGates)
	}
	render.ClipToRange(d, 230)
	return d
}

// maskFor is the PNG clutter mask the service builds for d.
func maskFor(tb testing.TB, d *scan.DecodedScan) []bool {
	tb.Helper()
	m, err := clutter.Mask(tb.Context(), d, 15, 0.85, 10, true)
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

// fullSizeEnv, set to 1, makes smallOptions return the real default size:
// `task test TEST_FULL_SIZE=true` (or `task ci TEST_FULL_SIZE=true`) sets it,
// to run the size-reduced tests at 1000×1100 (owner, 2026-12-13).
const fullSizeEnv = "RADAR_TEST_FULL_SIZE"

// smallOptions are the default render options at 400×440, the default's
// aspect ratio, so the map covers the same ground at 0.4 of the width and
// height. A render costs its pixel area under -race (2.6 s at 1000×1100,
// 0.8 s here). It is for tests whose assertions do not depend on the image
// size: what they check holds at any size, and the code under test is the
// same. With fullSizeEnv=1 it is the default options, 1000×1100. It logs the
// size it gives. A test of anything sized in pixels (goldens, label layout,
// pixel positions, the furniture, the track limit's map-area scaling)
// renders at its real size. docs/testing.md has the rule.
func smallOptions(tb testing.TB) scan.RenderOptions {
	tb.Helper()
	opts := scan.DefaultRenderOptions()
	if os.Getenv(fullSizeEnv) != "1" {
		opts.Width, opts.Height = 400, 440
	}
	tb.Logf("render size %d×%d (%s=%q)", opts.Width, opts.Height, fullSizeEnv, os.Getenv(fullSizeEnv))
	return opts
}

// sharedKey names one render: the renderer's style, the reference scan,
// whether the service's clutter mask (maskFor) applies or nothing is
// excluded, and the options.
type sharedKey struct {
	style  config.Style
	id     string
	masked bool
	opts   scan.RenderOptions
}

// sharedRender is one render's image and report, drawn once.
type sharedRender struct {
	once sync.Once
	img  *image.RGBA
	rep  *report
}

// shared holds the renders sharedReport has drawn, by key.
var shared sync.Map // sharedKey -> *sharedRender

// sharedReport is renderReport(tb, mustRenderer(tb, style), loadScan(tb, id),
// mask, opts), with mask maskFor's when masked and nil otherwise, drawn once
// per key and shared read-only by every test that asks for the same key. The
// code under test is the same; tests that draw the same render simply do not
// draw it again. A test must never write to the image or the report, read a
// renderer's counters from it, or ask for options with an overlay (the
// renderer writes the overlay's counts); those render their own.
// docs/testing.md has the rule.
func sharedReport(tb testing.TB, style config.Style, id string, masked bool, opts scan.RenderOptions) (*image.RGBA, *report) {
	tb.Helper()
	if opts.Overlays != (scan.Overlays{}) {
		tb.Fatal("sharedReport: an overlay is written by the render; render it in the test")
	}
	v, _ := shared.LoadOrStore(sharedKey{style, id, masked, opts}, new(sharedRender))
	s, _ := v.(*sharedRender)
	s.once.Do(func() {
		d := loadScan(tb, id)
		var mask []bool
		if masked {
			mask = maskFor(tb, d)
		}
		s.img, s.rep = renderReport(tb, mustRenderer(tb, style), d, mask, opts)
	})
	if s.img == nil {
		tb.Fatalf("sharedReport %s %+v: the render failed in the test that drew it", id, opts)
	}
	return s.img, s.rep
}

func defaultStyle() config.Style {
	return config.Style{
		DPI: 100, BorderPX: 15, VMin: 5, VMax: 75, CMap: "NWSRef",
		ShowLakes: true, ShowColorbar: true, ShowFooter: true,
	}
}

// renderImage draws d and returns the image before PNG encoding.
func renderImage(tb testing.TB, style config.Style, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) *image.RGBA {
	tb.Helper()
	r, err := New(style, "test")
	if err != nil {
		tb.Fatal(err)
	}
	img, _, err := r.draw(tb.Context(), d, excluded, opts)
	if err != nil {
		tb.Fatal(err)
	}
	return img
}

// TestSharedReportIsTheRenderItStandsFor: sharedReport gives the image and
// report a fresh renderReport of the same style, scan, mask and options
// gives, draws a key once however often it is asked for, and keeps keys that
// differ apart.
func TestSharedReportIsTheRenderItStandsFor(t *testing.T) {
	t.Parallel()
	opts := smallOptions(t)
	d := loadScan(t, "katx")
	freshImg, freshRep := renderReport(t, mustRenderer(t, fullStyle()), d, maskFor(t, d), opts)
	img, rep := sharedReport(t, fullStyle(), "katx", true, opts)
	if !bytes.Equal(img.Pix, freshImg.Pix) || img.Rect != freshImg.Rect {
		t.Error("the shared image differs from a fresh render")
	}
	if !reflect.DeepEqual(rep, freshRep) {
		t.Errorf("the shared report differs from a fresh render: %+v, want %+v", rep, freshRep)
	}
	if again, againRep := sharedReport(t, fullStyle(), "katx", true, opts); again != img || againRep != rep {
		t.Error("a second call drew the render again")
	}
	if unmasked, _ := sharedReport(t, fullStyle(), "katx", false, opts); unmasked == img {
		t.Error("the masked and unmasked renders share an entry")
	}
}

// TestSmallOptionsSwitch: smallOptions renders at 400×440 by default and at
// the real default size when RADAR_TEST_FULL_SIZE=1 (task test
// TEST_FULL_SIZE=true), with the default's range and centre either way.
func TestSmallOptionsSwitch(t *testing.T) {
	t.Setenv(fullSizeEnv, "")
	if o := smallOptions(t); o.Width != 400 || o.Height != 440 || o.RangeKM != scan.DefaultRenderOptions().RangeKM {
		t.Errorf("default: %+v, want 400×440", o)
	}
	t.Setenv(fullSizeEnv, "1")
	if o := smallOptions(t); o != scan.DefaultRenderOptions() {
		t.Errorf("%s=1: %+v, want the default options", fullSizeEnv, o)
	}
}
