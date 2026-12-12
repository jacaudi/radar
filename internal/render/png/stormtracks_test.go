package png

import (
	"bytes"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/scan"
)

// offset is the [lon, lat] dist km from d's radar along the bearing az°.
func offset(d *scan.DecodedScan, az, km float64) [2]float64 {
	lat, lon := geo.Direct(d.RadarLat, d.RadarLon, az*math.Pi/180, km*1000)
	return [2]float64{lon, lat}
}

// testTracks are three cells around d's radar: A0 with a past track and four
// forecasts, B0 a NEW cell, and C0 300 km out, off a 150 km map.
func testTracks(d *scan.DecodedScan) *scan.StormTracks {
	return &scan.StormTracks{
		VolumeTime: time.Date(2026, 12, 11, 20, 13, 40, 0, time.UTC),
		Cells: []scan.StormCell{
			{
				ID: "A0", Current: offset(d, 200, 60),
				Past:     [][2]float64{offset(d, 205, 64), offset(d, 210, 68)},
				Forecast: [][2]float64{offset(d, 195, 55), offset(d, 190, 50), offset(d, 185, 46), offset(d, 180, 43)},
			},
			{ID: "B0", Current: offset(d, 90, 40)},
			{ID: "C0", Current: offset(d, 0, 300), Past: [][2]float64{offset(d, 0, 310)}},
		},
	}
}

func withTracks(st *scan.StormTracks) scan.RenderOptions {
	opts := scan.DefaultRenderOptions()
	opts.Overlays.StormTracks = st
	return opts
}

func labelTexts(rep *report, kind string) []string {
	var out []string
	for i := range rep.labels {
		if rep.labels[i].kind == kind {
			out = append(out, rep.labels[i].text)
		}
	}
	slices.Sort(out)
	return out
}

// TestStormTracksDrawAMarkerAndALabelPerCellOnTheMap: every cell whose
// current position is on the map gets a marker and its storm-ID label, a NEW
// cell included; a cell off the map gets neither (issue #49).
func TestStormTracksDrawAMarkerAndALabelPerCellOnTheMap(t *testing.T) {
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, fullStyle())
	_, rep := renderReport(t, r, d, maskFor(t, d), withTracks(testTracks(d)))
	if got := labelTexts(rep, kindStorm); !slices.Equal(got, []string{"A0", "B0"}) {
		t.Errorf("storm labels = %v, want [A0 B0]", got)
	}
	if _, markers := count(rep, kindStorm); markers != 2 {
		t.Errorf("storm markers = %d, want 2", markers)
	}
	// Storm labels keep clear of every marker, as the others do.
	for _, lb := range rep.labels {
		for _, m := range rep.markers {
			if lb.box.overlaps(m.box) {
				t.Errorf("label %q overlaps a %s marker", lb.text, m.kind)
			}
		}
	}
}

// TestStormTracksAreDrawnAlongTheTrack: the pixels along the past track,
// at the current position and at each forecast position change; far from
// every cell nothing does.
func TestStormTracksAreDrawnAlongTheTrack(t *testing.T) {
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, bareStyle())
	opts := withTracks(testTracks(d))
	l, err := newLayout(opts, bareStyle())
	if err != nil {
		t.Fatal(err)
	}
	v := newView(l, opts, d.RadarLat, d.RadarLon)
	plain, _ := renderReport(t, r, d, maskFor(t, d), scan.DefaultRenderOptions())
	drawn, _ := renderReport(t, r, d, maskFor(t, d), opts)
	changed := func(pt [2]float64) bool {
		x, y, _ := v.project(pt[0], pt[1])
		// Any pixel within 2 px of the point.
		for dy := -2; dy <= 2; dy++ {
			for dx := -2; dx <= 2; dx++ {
				px, py := l.ax.Min.X+int(x)+dx, l.ax.Min.Y+int(y)+dy
				if plain.RGBAAt(px, py) != drawn.RGBAAt(px, py) {
					return true
				}
			}
		}
		return false
	}
	a := testTracks(d).Cells[0]
	for i, pt := range append(append([][2]float64{a.Current}, a.Past...), a.Forecast...) {
		if !changed(pt) {
			t.Errorf("nothing drawn at A0 position %d", i)
		}
	}
	if changed(offset(d, 315, 100)) {
		t.Error("pixels changed far from every cell")
	}
}

// TestNoStormTracksDrawNothing: a nil overlay and a volume with no cells
// both leave the render exactly as it is without overlays.
func TestNoStormTracksDrawNothing(t *testing.T) {
	d := loadScan(t, "tlx-n0b")
	r := mustRenderer(t, fullStyle())
	want, _, err := r.Render(t.Context(), d, maskFor(t, d), scan.DefaultRenderOptions())
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := r.Render(t.Context(), d, maskFor(t, d), withTracks(&scan.StormTracks{}))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("a volume with no cells changed the PNG")
	}
}
