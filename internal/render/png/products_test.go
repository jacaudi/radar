package png

import (
	"bytes"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jacaudi/radar/internal/catalog"
	"github.com/jacaudi/radar/internal/clutter"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/source/level2"
	"github.com/jacaudi/radar/internal/source/level3"
)

const fixturesDir = "../../../testdata/fixtures"

// productScan decodes a real fixture as product p through its source, as the
// service does.
func productScan(tb testing.TB, source, file, key, p string) *scan.DecodedScan {
	tb.Helper()
	raw, err := os.ReadFile(filepath.Join(fixturesDir, file))
	if err != nil {
		tb.Fatal(err)
	}
	ref := scan.Ref{Source: source, Product: key, RequestedProduct: p, Complete: true}
	var d *scan.DecodedScan
	if source == scan.SourceL3 {
		ref.Site = scan.Site{Code: "HGX", ICAO: "KHGX"}
		d, err = level3.New(nil).Decode(tb.Context(), raw, ref)
	} else {
		ref.Site = scan.Site{Code: "IND", ICAO: "KIND"}
		d, err = level2.New(nil).Decode(tb.Context(), raw, ref)
	}
	if err != nil {
		tb.Fatal(err)
	}
	return d
}

// invalidOnly is the mask the pipeline builds for a product beyond
// reflectivity: gates with no data.
func invalidOnly(tb testing.TB, d *scan.DecodedScan) []bool {
	tb.Helper()
	m, err := clutter.Mask(tb.Context(), d, 0, 0, 0, false)
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

// productNames are the catalogue's products.
var productNames = []string{catalog.Velocity, catalog.CorrelationCoefficient, catalog.DifferentialReflectivity}

var goldenProducts = []struct {
	id, source, file, key, product string
}{
	{"hgx-velocity", scan.SourceL3, "hgx_n0g.nids", "N0G", catalog.Velocity},
	{"hgx-correlation-coefficient", scan.SourceL3, "hgx_n0c.nids", "N0C", catalog.CorrelationCoefficient},
	{"hgx-differential-reflectivity", scan.SourceL3, "hgx_n0x.nids", "N0X", catalog.DifferentialReflectivity},
	// Level II velocity comes from another cut than reflectivity (the Doppler
	// cut); its dual-pol products share reflectivity's, and are checked
	// against Py-ART in internal/source/level2.
	{"ind-velocity", scan.SourceL2, "l2_storm.bin", "velocity", catalog.Velocity},
}

// TestGoldenProducts renders one real fixture per new product and
// compares it with the committed image, as TestGolden does for reflectivity.
// RADAR_UPDATE_GOLDEN=1 rewrites the images.
func TestGoldenProducts(t *testing.T) {
	t.Parallel()
	update := os.Getenv("RADAR_UPDATE_GOLDEN") == "1"
	for _, g := range goldenProducts {
		t.Run(g.id, func(t *testing.T) {
			t.Parallel()
			d := productScan(t, g.source, g.file, g.key, g.product)
			got, _, err := mustRenderer(t, fullStyle()).Render(t.Context(), d, invalidOnly(t, d), scan.DefaultRenderOptions())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", "golden", g.id+".png")
			if update {
				if err := os.WriteFile(path, got, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want, err := png.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			have, err := png.Decode(bytes.NewReader(got))
			if err != nil {
				t.Fatal(err)
			}
			if have.Bounds() != want.Bounds() {
				t.Fatalf("size %v, golden %v", have.Bounds(), want.Bounds())
			}
			var differ int
			b := want.Bounds()
			for y := b.Min.Y; y < b.Max.Y; y++ {
				for x := b.Min.X; x < b.Max.X; x++ {
					if have.At(x, y) != want.At(x, y) {
						differ++
					}
				}
			}
			if limit := b.Dx() * b.Dy() / 1000; differ > limit {
				t.Errorf("%d pixels differ from %s, at most %d (0.1%%) allowed", differ, path, limit)
			}
		})
	}
}

// uniformScan is a full circle of 360 rays whose gates all read v, out to
// 100 km.
func uniformScan(v float32, requested string) *scan.DecodedScan {
	const rays, gates = 360, 400
	d := &scan.DecodedScan{
		Site: scan.Site{Code: "TLX", ICAO: "KTLX"}, Source: scan.SourceL3, Product: "N0G", RequestedProduct: requested,
		ElevationDeg: 0.5, RadarLat: 35.333, RadarLon: -97.278,
		FirstGateM: 0, GateSpacingM: 250, NGates: gates, REF: make([]float32, rays*gates),
	}
	for i := range rays {
		d.Azimuth = append(d.Azimuth, float64(i))
		d.Elevation = append(d.Elevation, 0.5)
	}
	for i := range d.REF {
		d.REF[i] = v
	}
	return d
}

func TestGatesTakeTheProductsColour(t *testing.T) {
	t.Parallel()
	spec, _ := catalog.Lookup(catalog.Velocity)
	// -30 kt: below every dBZ floor, so a reflectivity scale would not draw it.
	d := uniformScan(-30, catalog.Velocity)
	opts := scan.DefaultRenderOptions()
	img := renderImage(t, defaultStyle(), d, nil, opts)
	l, _ := newLayout(opts, defaultStyle())
	c := l.ax.Min.Add(l.ax.Size().Div(2)).Add(image.Pt(5, 5)) // near the radar, off the marker
	if got, want := img.RGBAAt(c.X, c.Y), spec.Color(-30); got != want {
		t.Errorf("gate pixel %v, want velocity's colour %v", got, want)
	}
}

// The bar is the product's scale, each interval between its stops the same
// width, with the product's label at its right end.
func TestColourBarIsTheProductsScale(t *testing.T) {
	t.Parallel()
	for _, name := range productNames {
		spec, _ := catalog.Lookup(name)
		opts := scan.DefaultRenderOptions()
		img := renderImage(t, defaultStyle(), uniformScan(float32(math.NaN()), name), nil, opts)
		l, _ := newLayout(opts, defaultStyle())
		top := l.title + opts.Height
		mid := top + 2 + 13
		for _, pos := range []float64{0.1, 0.37, 0.5, 0.81, 0.95} {
			x := l.ax.Min.X + int(pos*float64(l.ax.Dx()))
			v := spec.ValueAt((float64(x-l.ax.Min.X) + 0.5) / float64(l.ax.Dx()))
			if got, want := img.RGBAAt(x, mid), spec.Color(v); got != want {
				t.Errorf("%s: bar at %.2f is %v, want %v", name, pos, got, want)
			}
		}
		box, ok := darkIn(img, image.Rect(l.ax.Max.X-60, top+36, l.width, top+50))
		if !ok || box.Max.X > l.ax.Max.X+1 || box.Max.X < l.ax.Max.X-4 {
			t.Errorf("%s: unit label %v, want flush with the bar's right end %d", name, box, l.ax.Max.X)
		}
	}
}

func TestFooterNamesTheProduct(t *testing.T) {
	t.Parallel()
	for _, name := range productNames {
		spec, _ := catalog.Lookup(name)
		lines := scanLines(uniformScan(0, name), "test")
		if !strings.Contains(lines[0], "0.5° "+spec.Title+"  •") {
			t.Errorf("%s: footer %q, want %q", name, lines[0], spec.Title)
		}
		if slices.ContainsFunc(lines, func(s string) bool {
			return strings.Contains(s, "reflectivity") && name != catalog.DifferentialReflectivity
		}) {
			t.Errorf("%s: footer still says reflectivity: %q", name, lines)
		}
	}
}

func TestProductTickLabels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want []string
	}{
		{catalog.Velocity, []string{"−80", "−60", "−40", "−20", "0", "20", "40", "60", "80"}},
		{catalog.CorrelationCoefficient, []string{"0.45", "0.6", "0.7", "0.8", "0.85", "0.9", "0.93", "0.95", "0.97", "0.98", "0.99", "1"}},
		{catalog.DifferentialReflectivity, []string{"−2", "−0.5", "0", "0.5", "1", "1.5", "2", "2.5", "3", "4", "5", "6"}},
	} {
		spec, _ := catalog.Lookup(tc.name)
		var got []string
		for _, tk := range spec.Ticks {
			got = append(got, tickLabel(tk))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s ticks %q, want %q", tc.name, got, tc.want)
		}
	}
}

// On a narrow image the bar keeps only the ticks whose labels fit: none
// overlaps the next, none runs past the bar's left end or into the unit.
func TestProductTicksThinOutOnANarrowBar(t *testing.T) {
	t.Parallel()
	fonts, err := loadFonts()
	if err != nil {
		t.Fatal(err)
	}
	face := newFace(fonts.regular, tickLabelPt, 100)
	defer face.Close()
	for _, name := range productNames {
		spec, _ := catalog.Lookup(name)
		for _, width := range []float64{170, 970} {
			const x0, gap = 15.0, 5.0
			unitLeft := x0 + width - 20
			ticks := productTicks(spec, face, x0, width, unitLeft, gap)
			if len(ticks) == 0 {
				t.Errorf("%s at %v px: no ticks", name, width)
			}
			right := x0 - gap
			for _, tk := range ticks {
				half := measure(face, tk.label) / 2
				if tk.x-half < right+gap || tk.x+half > unitLeft-gap {
					t.Errorf("%s at %v px: label %q at %.0f crowds its neighbours", name, width, tk.label, tk.x)
				}
				right = tk.x + half
			}
			if width == 970 && len(ticks) != len(spec.Ticks) {
				t.Errorf("%s at full width keeps %d of %d ticks", name, len(ticks), len(spec.Ticks))
			}
		}
	}
}
