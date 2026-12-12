package geojson

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jacaudi/radar/internal/catalog"
	"github.com/jacaudi/radar/internal/clutter"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/source/level3"
)

// productBand is a feature's properties for a product beyond reflectivity.
type productBand struct {
	Fill     string   `json:"fill"`
	Title    string   `json:"title"`
	ValueMin float64  `json:"value_min"`
	ValueMax float64  `json:"value_max"`
	Unit     string   `json:"unit"`
	DBZMin   *float64 `json:"dbz_min"`
}

// productDoc renders a real Level III fixture of product p as the pipeline
// would: clipped, masked only where there is no data, no floors.
func productDoc(t *testing.T, file, key, p string) []productBand {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "fixtures", file))
	if err != nil {
		t.Fatal(err)
	}
	ref := scan.Ref{Source: scan.SourceL3, Site: scan.Site{Code: "HGX", ICAO: "KHGX"}, Product: key, RequestedProduct: p}
	d, err := level3.New(nil).Decode(t.Context(), raw, ref)
	if err != nil {
		t.Fatal(err)
	}
	render.ClipToRange(d, clipKM)
	ex, err := clutter.Mask(t.Context(), d, 0, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	payload, _, err := newRenderer().Render(t.Context(), d, ex, scan.DefaultRenderOptions())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Features []struct {
			Properties productBand `json:"properties"`
		} `json:"features"`
		Metadata struct {
			Product string `json:"product"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Metadata.Product != key {
		t.Errorf("metadata product %q, want the served %q", doc.Metadata.Product, key)
	}
	out := make([]productBand, len(doc.Features))
	for i, f := range doc.Features {
		out[i] = f.Properties
	}
	return out
}

// Each band is one interval of the product's own levels, in its unit and
// coloured by its own scale at the band's midpoint; no dBZ field appears.
func TestProductBandsUseTheProductsLevelsUnitAndColours(t *testing.T) {
	for _, tc := range []struct{ file, key, product string }{
		{"hgx_n0g.nids", "N0G", catalog.Velocity},
		{"hgx_n0c.nids", "N0C", catalog.CorrelationCoefficient},
		{"hgx_n0x.nids", "N0X", catalog.DifferentialReflectivity},
	} {
		t.Run(tc.product, func(t *testing.T) {
			spec, _ := catalog.Lookup(tc.product)
			bands := productDoc(t, tc.file, tc.key, tc.product)
			if len(bands) < 3 {
				t.Fatalf("%d bands from a stormy scan", len(bands))
			}
			for _, b := range bands {
				i := slices.Index(spec.Levels, b.ValueMin)
				if i < 0 || i+1 >= len(spec.Levels) || spec.Levels[i+1] != b.ValueMax {
					t.Errorf("band %v..%v is not an interval of %v", b.ValueMin, b.ValueMax, spec.Levels)
				}
				c := spec.Color((b.ValueMin + b.ValueMax) / 2)
				if want := fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B); b.Fill != want {
					t.Errorf("band %v..%v fill %s, want %s", b.ValueMin, b.ValueMax, b.Fill, want)
				}
				if b.Unit != spec.Unit || b.DBZMin != nil {
					t.Errorf("band %v..%v unit %q dbz_min %v", b.ValueMin, b.ValueMax, b.Unit, b.DBZMin)
				}
			}
		})
	}
}

// Velocity's bands reach both signs, and negative values are not floored
// away as reflectivity below 20 dBZ would be.
func TestVelocityBandsKeepInboundAndOutbound(t *testing.T) {
	bands := productDoc(t, "hgx_n0g.nids", "N0G", catalog.Velocity)
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, b := range bands {
		lo, hi = min(lo, b.ValueMin), max(hi, b.ValueMax)
	}
	if lo >= -40 || hi <= 40 {
		t.Errorf("bands span %v..%v kt, want inbound and outbound beyond 40 kt", lo, hi)
	}
}
