package png

import (
	"bytes"
	"image"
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

// testTracks are three cells around d's radar, both tracks drawn: A0 with a
// past track and four forecasts, B0 a NEW cell, and C0 300 km out, off a
// 150 km map.
func testTracks(d *scan.DecodedScan) *scan.StormTracks {
	return &scan.StormTracks{
		VolumeTime: time.Date(2026, 12, 11, 20, 13, 40, 0, time.UTC),
		Forecast:   true, History: true,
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
	t.Parallel()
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
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, bareStyle())
	opts := withTracks(testTracks(d))
	l, err := newLayout(opts, bareStyle())
	if err != nil {
		t.Fatal(err)
	}
	v := newView(l, opts, d.RadarLat, d.RadarLon)
	plain, _ := sharedReport(t, bareStyle(), "l2-storm", true, scan.DefaultRenderOptions())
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
	t.Parallel()
	d := loadScan(t, "tlx-n0b")
	r := mustRenderer(t, fullStyle())
	small := smallOptions(t)
	want, _, err := r.Render(t.Context(), d, maskFor(t, d), small)
	if err != nil {
		t.Fatal(err)
	}
	opts := withTracks(&scan.StormTracks{})
	opts.Width, opts.Height = small.Width, small.Height
	got, _, err := r.Render(t.Context(), d, maskFor(t, d), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("a volume with no cells changed the PNG")
	}
}

// changedNear reports, for each [lon, lat], whether any pixel within 2 px of
// it differs between plain and drawn.
func changedNear(l layout, v view, plain, drawn *image.RGBA, pt [2]float64) bool {
	x, y, _ := v.project(pt[0], pt[1])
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

// TestStormTracksDrawOnlyTheNamedTracks: storm_tracks draws the forecast
// and no past track, storm_track_history the past track and no forecast;
// both draw the current position (owner, issue #49, 2026-12-12).
func TestStormTracksDrawOnlyTheNamedTracks(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, bareStyle())
	plain, _ := sharedReport(t, bareStyle(), "l2-storm", true, scan.DefaultRenderOptions())
	for _, c := range []struct{ forecast, history bool }{{true, false}, {false, true}} {
		st := testTracks(d)
		st.Forecast, st.History = c.forecast, c.history
		opts := withTracks(st)
		l, err := newLayout(opts, bareStyle())
		if err != nil {
			t.Fatal(err)
		}
		v := newView(l, opts, d.RadarLat, d.RadarLon)
		drawn, _ := renderReport(t, r, d, maskFor(t, d), opts)
		a := st.Cells[0]
		if !changedNear(l, v, plain, drawn, a.Current) {
			t.Errorf("forecast %v history %v: no current position", c.forecast, c.history)
		}
		for i, pt := range a.Past {
			if changedNear(l, v, plain, drawn, pt) != c.history {
				t.Errorf("forecast %v history %v: past position %d drawn %v", c.forecast, c.history, i, !c.history)
			}
		}
		// The last forecast is the one clear of the circle.
		if changedNear(l, v, plain, drawn, a.Forecast[3]) != c.forecast {
			t.Errorf("forecast %v history %v: forecast drawn %v", c.forecast, c.history, !c.forecast)
		}
	}
}

// inkAlong is the share of pixels on the straight track from a to b, between
// 20% and 80% of its length, that are dark ink.
func inkAlong(l layout, v view, img *image.RGBA, a, b [2]float64) float64 {
	ax, ay, _ := v.project(a[0], a[1])
	bx, by, _ := v.project(b[0], b[1])
	dark, n := 0, 0
	for k := 20; k <= 80; k++ {
		f := float64(k) / 100
		px, py := l.ax.Min.X+int(math.Round(ax+(bx-ax)*f)), l.ax.Min.Y+int(math.Round(ay+(by-ay)*f))
		c := img.RGBAAt(px, py)
		if int(c.R)+int(c.G)+int(c.B) < 3*96 {
			dark++
		}
		n++
	}
	return float64(dark) / float64(n)
}

// TestStormTrackLineStyles: the past track is dashed and the forecast track
// solid (owner, issue #49, 2026-12-12): along a dashed line the ink breaks.
func TestStormTrackLineStyles(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, bareStyle())
	// One cell north of the radar: its past track runs 40 km east, its
	// forecast 40 km west, both over the land fill.
	cur := offset(d, 0, 100)
	east, west := geoOffset(cur, 90, 40), geoOffset(cur, 270, 40)
	st := &scan.StormTracks{Forecast: true, History: true, Cells: []scan.StormCell{
		{ID: "A0", Current: cur, Past: [][2]float64{east}, Forecast: [][2]float64{west}},
	}}
	opts := withTracks(st)
	l, err := newLayout(opts, bareStyle())
	if err != nil {
		t.Fatal(err)
	}
	v := newView(l, opts, d.RadarLat, d.RadarLon)
	img, _ := renderReport(t, r, d, maskFor(t, d), opts)
	past, forecast := inkAlong(l, v, img, cur, east), inkAlong(l, v, img, cur, west)
	if forecast < 0.9 {
		t.Errorf("forecast track is %.0f%% ink, want a solid line", 100*forecast)
	}
	if past > 0.8 || past < 0.3 {
		t.Errorf("past track is %.0f%% ink, want a dashed line", 100*past)
	}
}

// geoOffset is the [lon, lat] km from pt along the bearing az°.
func geoOffset(pt [2]float64, az, km float64) [2]float64 {
	lat, lon := geo.Direct(pt[1], pt[0], az*math.Pi/180, km*1000)
	return [2]float64{lon, lat}
}

// gridCells are n cells on a grid around d's radar, 30 km apart (about 100
// px at the default view), the first strongest: cell k has max dBZ 70-k.
func gridCells(d *scan.DecodedScan, n int) []scan.StormCell {
	var cells []scan.StormCell
	for k := range n {
		x, y := float64(k%5-2)*30, float64(k/5-2)*30
		lat, lon := geo.Direct(d.RadarLat, d.RadarLon, math.Atan2(x, y), math.Hypot(x, y)*1000)
		cells = append(cells, scan.StormCell{ID: string(rune('A'+k)) + "0", MaxDBZ: 70 - k, Current: [2]float64{lon, lat}})
	}
	return cells
}

// renderLimited draws cells under limit at size w x h and returns the storm
// labels placed and the overlay's Shown.
func renderLimited(t *testing.T, d *scan.DecodedScan, cells []scan.StormCell, limit scan.TrackLimit, w, h int) ([]string, int) {
	t.Helper()
	st := &scan.StormTracks{Forecast: true, Cells: cells}
	opts := withTracks(st)
	opts.Width, opts.Height, opts.TrackLimit = w, h, limit
	_, rep := renderReport(t, mustRenderer(t, bareStyle()), d, maskFor(t, d), opts)
	return labelTexts(rep, kindStorm), st.Shown
}

// TestTrackLimitAutoKeepsTheTwelveStrongest: at the default size auto keeps
// the 12 strongest cells on the map (owner, issue #49).
func TestTrackLimitAutoKeepsTheTwelveStrongest(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	cells := gridCells(d, 20)
	got, shown := renderLimited(t, d, cells, scan.TrackLimit{}, 1000, 1100)
	var want []string
	for _, c := range cells[:12] {
		want = append(want, c.ID)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) || shown != 12 {
		t.Errorf("auto drew %v (shown %d), want %v", got, shown, want)
	}
}

// TestTrackLimitAutoScalesWithTheMap: the cap is 12 at the default map,
// scaled by map area, never below 3.
func TestTrackLimitAutoScalesWithTheMap(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	cells := gridCells(d, 25)
	for _, c := range []struct{ w, h, want int }{{400, 400, 3}, {1400, 1540, 24}} {
		if _, shown := renderLimited(t, d, cells, scan.TrackLimit{}, c.w, c.h); shown != c.want {
			t.Errorf("%dx%d: shown %d, want %d", c.w, c.h, shown, c.want)
		}
	}
}

// TestTrackLimitAutoSpacesCellsApart: a weaker cell within 50 px of a
// stronger kept one is dropped; off-map cells never count.
func TestTrackLimitAutoSpacesCellsApart(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	near := func(c scan.StormCell, az, km float64, id string, dbz int) scan.StormCell {
		lat, lon := geo.Direct(c.Current[1], c.Current[0], az*math.Pi/180, km*1000)
		return scan.StormCell{ID: id, MaxDBZ: dbz, Current: [2]float64{lon, lat}}
	}
	base := gridCells(d, 2)
	cells := slices.Concat(base, []scan.StormCell{
		near(base[0], 90, 10, "X0", 65),                    // about 32 px east of A0: dropped
		near(base[0], 270, 20, "Y0", 64),                   // about 65 px west of A0, clear of B0: kept
		{ID: "Z0", MaxDBZ: 80, Current: offset(d, 0, 400)}, // off the map
	})
	got, shown := renderLimited(t, d, cells, scan.TrackLimit{}, 1000, 1100)
	if want := []string{"A0", "B0", "Y0"}; !slices.Equal(got, want) || shown != 3 {
		t.Errorf("auto drew %v (shown %d), want %v", got, shown, want)
	}
}

// TestTrackLimitAllAndN: all draws every cell; n the n strongest on the
// map, however close.
func TestTrackLimitAllAndN(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	cells := gridCells(d, 20)
	cells = append(cells, scan.StormCell{ID: "Z9", MaxDBZ: 80, Current: offset(d, 0, 400)})
	if got, shown := renderLimited(t, d, cells, scan.TrackLimit{All: true}, 1000, 1100); len(got) != 20 || shown != 21 {
		t.Errorf("all: %d labels, shown %d; want 20 (Z9 is off the map) and 21", len(got), shown)
	}
	if got, shown := renderLimited(t, d, cells, scan.TrackLimit{N: 3}, 1000, 1100); !slices.Equal(got, []string{"A0", "B0", "C0"}) || shown != 3 {
		t.Errorf("3: drew %v, shown %d", got, shown)
	}
}

// TestTrackLimitTieKeepsTheListOrder: of two cells as strong, the one the
// product lists first is kept.
func TestTrackLimitTieKeepsTheListOrder(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	cells := gridCells(d, 2)
	cells[0].MaxDBZ, cells[1].MaxDBZ = 55, 55
	if got, _ := renderLimited(t, d, cells, scan.TrackLimit{N: 1}, 1000, 1100); !slices.Equal(got, []string{"A0"}) {
		t.Errorf("kept %v, want [A0]", got)
	}
}
