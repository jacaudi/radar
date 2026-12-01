package render

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"
)

const refDir = "../../testdata/reference"

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(refDir, path))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(path) == ".gz" {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if b, err = io.ReadAll(zr); err != nil {
			t.Fatal(err)
		}
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func nwsrefEntry(t *testing.T, i int) color.RGBA {
	t.Helper()
	var hexes []string
	readJSON(t, "nwsref_hex.json", &hexes)
	if len(hexes) != 256 {
		t.Fatalf("nwsref_hex.json has %d entries, want 256", len(hexes))
	}
	var r, g, b uint8
	if _, err := fmt.Sscanf(hexes[i], "#%02x%02x%02x", &r, &g, &b); err != nil {
		t.Fatal(err)
	}
	return color.RGBA{R: r, G: g, B: b, A: 255}
}

func TestColorForIndexes(t *testing.T) {
	cases := []struct {
		name  string
		v     float64
		entry int
	}{
		{"vmin", 5, 0},
		{"twenty", 20, 54},
		{"midrange", 37.5, 118},
		{"vmax", 75, 255},
		{"over_range", 80, 255},
		{"under_range", -30, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, want := ColorFor(tc.v, 5, 75), nwsrefEntry(t, tc.entry)
			if got != want {
				t.Errorf("ColorFor(%v) = %v, want entry %d = %v", tc.v, got, tc.entry, want)
			}
		})
	}
}

// matplotlib masks NaN as "bad", which NWSRef maps to transparent black.
func TestColorForNaNIsTransparent(t *testing.T) {
	if got := ColorFor(math.NaN(), 5, 75); got != (color.RGBA{}) {
		t.Errorf("ColorFor(NaN) = %v, want transparent black", got)
	}
}

// 20-30 dBZ reads green, 35-40 yellow and 50-55 red on the 5-75 scale
// (ported from the Python service's test_colorscale.py, removed after v0.1.0).
func TestScaleReadsLikeNWS(t *testing.T) {
	for _, dbz := range []float64{20, 25, 30} {
		t.Run(fmt.Sprintf("green_%v", dbz), func(t *testing.T) {
			c := ColorFor(dbz, 5, 75)
			if c.G <= 120 || c.R >= 120 {
				t.Errorf("%v dBZ should be green, got %v", dbz, c)
			}
		})
	}
	for _, dbz := range []float64{35, 40} {
		t.Run(fmt.Sprintf("yellow_%v", dbz), func(t *testing.T) {
			c := ColorFor(dbz, 5, 75)
			if c.R <= 180 || c.G <= 140 || c.B >= 100 {
				t.Errorf("%v dBZ should be yellow, got %v", dbz, c)
			}
		})
	}
	for _, dbz := range []float64{50, 55} {
		t.Run(fmt.Sprintf("red_%v", dbz), func(t *testing.T) {
			c := ColorFor(dbz, 5, 75)
			if c.R <= 150 || c.G >= 90 {
				t.Errorf("%v dBZ should be red, got %v", dbz, c)
			}
		})
	}
}

// to_hex rounds the float table where the bytes table truncates; every entry
// must come out as Python's to_hex says.
func TestBandFillRoundsEveryEntry(t *testing.T) {
	var hexes []string
	readJSON(t, "nwsref_hex.json", &hexes)
	if len(hexes) != 256 {
		t.Fatalf("nwsref_hex.json has %d entries, want 256", len(hexes))
	}
	for i, want := range hexes {
		mid := 5 + (float64(i)+0.5)*70/256
		if got := BandFill(mid, mid, 5, 75); got != want {
			t.Errorf("entry %d: BandFill = %s, want %s", i, got, want)
		}
	}
}

func TestBandFillMatchesPython(t *testing.T) {
	type collection struct {
		Features []struct {
			Properties struct {
				DbzMin float64 `json:"dbz_min"`
				DbzMax float64 `json:"dbz_max"`
				Fill   string  `json:"fill"`
			} `json:"properties"`
		} `json:"features"`
	}
	ids := []string{"katx", "ktlx-smoke", "l2-storm", "l2-progress", "tlx-n0b", "n0q-2022"}
	total := 0
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			var fc collection
			readJSON(t, filepath.Join(id, "python.geojson.gz"), &fc)
			for i, f := range fc.Features {
				p := f.Properties
				if got := BandFill(p.DbzMin, p.DbzMax, 5, 75); got != p.Fill {
					t.Errorf("feature %d band %v-%v: fill %s, want %s", i, p.DbzMin, p.DbzMax, got, p.Fill)
				}
			}
			total += len(fc.Features)
			t.Logf("%s: compared %d features", id, len(fc.Features))
		})
	}
	if total == 0 {
		t.Fatal("no features compared")
	}
	t.Logf("compared %d features in total", total)
}
