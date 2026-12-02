package png

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/jacaudi/radar/internal/basemap"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// fullStyle is the deployment default: every layer on (config.go defaults).
func fullStyle() config.Style {
	s := defaultStyle()
	s.ShowBorders, s.ShowCities, s.CitiesMaxScaleRank = true, true, 8
	s.ShowCounties, s.ShowRoads, s.ShowPeaks = true, true, true
	s.ShowScaleBar, s.ShowNorthArrow, s.ShowRadarMarker = true, true, true
	s.DeconflictLabels = true
	return s
}

// bareStyle is fullStyle with every text and marker layer off, so a line
// layer is the only thing a toggle can change.
func bareStyle() config.Style {
	s := fullStyle()
	s.ShowCities, s.ShowPeaks, s.ShowRadarMarker = false, false, false
	s.ShowScaleBar, s.ShowNorthArrow = false, false
	s.ShowColorbar, s.ShowFooter = false, false
	return s
}

// renderReport draws d and returns the image with what the renderer placed.
func renderReport(tb testing.TB, r *Renderer, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) (*image.RGBA, *report) {
	tb.Helper()
	img, _, rep, err := r.drawReport(tb.Context(), d, excluded, opts)
	if err != nil {
		tb.Fatal(err)
	}
	return img, rep
}

func mustRenderer(tb testing.TB, style config.Style) *Renderer {
	tb.Helper()
	r, err := New(style, "test")
	if err != nil {
		tb.Fatal(err)
	}
	return r
}

func count(rep *report, kind string) (labels, markers int) {
	for i := range rep.labels {
		if rep.labels[i].kind == kind {
			labels++
		}
	}
	for _, m := range rep.markers {
		if m.kind == kind {
			markers++
		}
	}
	return labels, markers
}

// pythonExtent is png.py:135-164's lon/lat window, which selects the cities
// and peaks.
func pythonExtent(tb testing.TB, d *scan.DecodedScan, opts scan.RenderOptions, style config.Style) (west, east, south, north float64) {
	tb.Helper()
	l, err := newLayout(opts, style)
	if err != nil {
		tb.Fatal(err)
	}
	aspect := float64(l.ax.Dy()) / float64(l.ax.Dx())
	dLon := opts.RangeKM / (111.0 * max(math.Cos(d.RadarLat*math.Pi/180), 1e-6))
	dLat := opts.RangeKM / 111.0 * aspect
	return d.RadarLon - dLon, d.RadarLon + dLon, d.RadarLat - dLat, d.RadarLat + dLat
}

func TestNoOverlappingLabels(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"katx", "tlx-n0b", "l2-storm"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			d := loadScan(t, id)
			opts := scan.DefaultRenderOptions()
			r := mustRenderer(t, fullStyle())
			_, rep := renderReport(t, r, d, maskFor(t, d), opts)
			l, _ := newLayout(opts, fullStyle())
			mapBox := rect{0, 0, float64(l.ax.Dx()), float64(l.ax.Dy())}
			if len(rep.labels) == 0 {
				t.Fatal("no labels placed")
			}
			for i, a := range rep.labels {
				if a.box.x0 < mapBox.x0 || a.box.y0 < mapBox.y0 || a.box.x1 > mapBox.x1 || a.box.y1 > mapBox.y1 {
					t.Errorf("label %q box %v leaves the map %v", a.text, a.box, mapBox)
				}
				for _, b := range rep.labels[i+1:] {
					if a.box.overlaps(b.box) {
						t.Errorf("labels %q and %q overlap: %v %v", a.text, b.text, a.box, b.box)
					}
				}
				for _, m := range rep.markers {
					if a.box.overlaps(m.box) {
						t.Errorf("label %q overlaps a %s marker: %v %v", a.text, m.kind, a.box, m.box)
					}
				}
			}
		})
	}
}

func TestEveryKATXCityAndPeakGetsALabel(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	style := fullStyle()
	r := mustRenderer(t, style)
	_, rep := renderReport(t, r, d, maskFor(t, d), opts)

	data, err := basemap.Load()
	if err != nil {
		t.Fatal(err)
	}
	west, east, south, north := pythonExtent(t, d, opts, style)
	var want []string
	for _, p := range data.Places {
		if p.ScaleRank <= style.CitiesMaxScaleRank && p.Lon >= west && p.Lon <= east && p.Lat >= south && p.Lat <= north {
			want = append(want, p.Name)
		}
	}
	// The experiment 5 spike found 13 cities in this window.
	if len(want) != 13 {
		t.Fatalf("%d cities in KATX's default extent (%v), want 13", len(want), want)
	}
	got := map[string]bool{}
	for _, lb := range rep.labels {
		got[lb.kind+":"+lb.text] = true
	}
	for _, name := range want {
		if !got["city:"+name] {
			t.Errorf("city %q has no label", name)
		}
	}
	for _, name := range []string{"Mt Baker", "Glacier Peak", "Mt Rainier", "Mt Olympus"} {
		if !got["peak:"+name] {
			t.Errorf("peak %q has no label", name)
		}
	}
	if rep.dropped != 0 {
		t.Errorf("%d labels dropped, want 0", rep.dropped)
	}
	if n, _ := count(rep, kindRadar); n != 1 {
		t.Errorf("%d radar labels, want 1 (the site code)", n)
	}
	if n, _ := count(rep, kindScale); n != 1 {
		t.Errorf("%d scale-bar labels, want 1", n)
	}
}

func TestLabelsDroppedCountsWhatDoesNotFit(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	r := mustRenderer(t, fullStyle())
	before := r.LabelsDropped()
	// A thumbnail: the furniture alone fills it, so most labels fit nowhere.
	opts := scan.RenderOptions{Width: 200, Height: 200, RangeKM: 300}
	_, rep := renderReport(t, r, d, nil, opts)
	if rep.dropped == 0 {
		t.Fatal("nothing dropped in a 200 px map at 300 km")
	}
	if got := r.LabelsDropped() - before; got != int64(rep.dropped) {
		t.Errorf("LabelsDropped rose by %d, the render dropped %d", got, rep.dropped)
	}
	for i, a := range rep.labels {
		for _, b := range rep.labels[i+1:] {
			if a.box.overlaps(b.box) {
				t.Errorf("%q and %q overlap", a.text, b.text)
			}
		}
	}
}

func TestDeconflictOff(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.RenderOptions{Width: 1000, Height: 1100, RangeKM: 460}
	on := fullStyle()
	off := fullStyle()
	off.DeconflictLabels = false

	ron := mustRenderer(t, on)
	roff := mustRenderer(t, off)
	_, repOn := renderReport(t, ron, d, nil, opts)
	_, repOff := renderReport(t, roff, d, nil, opts)

	overlaps := func(rep *report) (n int) {
		for i, a := range rep.labels {
			for _, b := range rep.labels[i+1:] {
				if a.box.overlaps(b.box) {
					n++
				}
			}
		}
		return n
	}
	if n := overlaps(repOn); n != 0 {
		t.Errorf("deconflict on: %d overlapping pairs", n)
	}
	if n := overlaps(repOff); n == 0 {
		t.Error("deconflict off: no label overlaps at 460 km; the view is not crowded enough to show the difference")
	}
	if repOff.dropped != 0 || roff.LabelsDropped() != 0 {
		t.Errorf("deconflict off dropped %d labels (counter %d), want none", repOff.dropped, roff.LabelsDropped())
	}
	for _, l := range repOff.labels {
		if !l.atDefault {
			t.Errorf("label %q is not at its default position with deconfliction off", l.text)
		}
	}
	if len(repOff.labels) < len(repOn.labels) {
		t.Errorf("deconflict off placed %d labels, on placed %d", len(repOff.labels), len(repOn.labels))
	}
}

// layer is a RENDER_SHOW_* toggle.
type layer int

const (
	layerCounties layer = iota
	layerRoads
	layerLakes
	layerBorders
	layerCities
	layerPeaks
	layerRadarMarker
	layerScaleBar
	layerNorthArrow
)

func setLayer(s *config.Style, l layer, on bool) {
	switch l {
	case layerCounties:
		s.ShowCounties = on
	case layerRoads:
		s.ShowRoads = on
	case layerLakes:
		s.ShowLakes = on
	case layerBorders:
		s.ShowBorders = on
	case layerCities:
		s.ShowCities = on
	case layerPeaks:
		s.ShowPeaks = on
	case layerRadarMarker:
		s.ShowRadarMarker = on
	case layerScaleBar:
		s.ShowScaleBar = on
	case layerNorthArrow:
		s.ShowNorthArrow = on
	}
}

func TestToggles(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	l, err := newLayout(opts, bareStyle())
	if err != nil {
		t.Fatal(err)
	}
	mapPix := func(img *image.RGBA) *image.RGBA {
		sub, ok := img.SubImage(l.ax).(*image.RGBA)
		if !ok {
			t.Fatal("SubImage of an RGBA is not an RGBA")
		}
		return sub
	}
	tally := func(img *image.RGBA, c color.RGBA) (n int) {
		sub := mapPix(img)
		for y := sub.Rect.Min.Y; y < sub.Rect.Max.Y; y++ {
			for x := sub.Rect.Min.X; x < sub.Rect.Max.X; x++ {
				if sub.RGBAAt(x, y) == c {
					n++
				}
			}
		}
		return n
	}
	hex := func(r, g, b uint8) color.RGBA { return color.RGBA{R: r, G: g, B: b, A: 255} }

	lines := []struct {
		name  string
		layer layer
		exact []color.RGBA // colours no map pixel may have with the toggle off
		// near is for colours an antialiased blend of other layers can hit
		// exactly (the state and coast lines blend to #888888 over land): with
		// the toggle off there must be at least ten times fewer such pixels.
		near []color.RGBA
	}{
		{"counties", layerCounties, []color.RGBA{hex(0xd0, 0xd0, 0xd0)}, nil},
		{"roads", layerRoads, []color.RGBA{hex(0xb0, 0x4a, 0x3a)}, []color.RGBA{hex(0x88, 0x88, 0x88)}},
		{"lakes", layerLakes, []color.RGBA{hex(0x4a, 0x6d, 0xa7)}, nil},
		{"borders", layerBorders, nil, nil}, // gray, shared with the state lines
	}
	for _, tc := range lines {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			on, off := bareStyle(), bareStyle()
			setLayer(&on, tc.layer, true)
			setLayer(&off, tc.layer, false)
			imgOn, _ := renderReport(t, mustRenderer(t, on), d, nil, opts)
			imgOff, _ := renderReport(t, mustRenderer(t, off), d, nil, opts)
			if bytes.Equal(mapPix(imgOn).Pix, mapPix(imgOff).Pix) {
				t.Fatal("the toggle changes nothing in the map")
			}
			for _, c := range tc.exact {
				if n := tally(imgOff, c); n != 0 {
					t.Errorf("toggle off, yet %d map pixels are %v", n, c)
				}
			}
			for _, c := range tc.near {
				if off, on := tally(imgOff, c), tally(imgOn, c); off*10 > on {
					t.Errorf("colour %v: %d pixels with the toggle off, %d on", c, off, on)
				}
			}
		})
	}

	marks := []struct {
		name  string
		layer layer
		kind  string
	}{
		{"cities", layerCities, kindCity},
		{"peaks", layerPeaks, kindPeak},
		{"radar_marker", layerRadarMarker, kindRadar},
		{"scale_bar", layerScaleBar, kindScale},
		{"north_arrow", layerNorthArrow, kindNorth},
	}
	for _, tc := range marks {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			on, off := bareStyle(), bareStyle()
			setLayer(&on, tc.layer, true)
			setLayer(&off, tc.layer, false)
			imgOn, repOn := renderReport(t, mustRenderer(t, on), d, nil, opts)
			imgOff, repOff := renderReport(t, mustRenderer(t, off), d, nil, opts)
			nl, nm := count(repOn, tc.kind)
			if nl+nm == 0 {
				t.Fatalf("toggle on places no %s label or marker", tc.kind)
			}
			if nl, nm := count(repOff, tc.kind); nl != 0 || nm != 0 {
				t.Errorf("toggle off: %d labels and %d markers, want 0", nl, nm)
			}
			if len(repOff.labels) != 0 || len(repOff.markers) != 0 {
				t.Errorf("toggle off leaves %d labels, %d markers from other layers", len(repOff.labels), len(repOff.markers))
			}
			if bytes.Equal(mapPix(imgOn).Pix, mapPix(imgOff).Pix) {
				t.Error("the toggle changes nothing in the map")
			}
		})
	}

	t.Run("cities_max_scalerank", func(t *testing.T) {
		t.Parallel()
		lo, hi := fullStyle(), fullStyle()
		lo.CitiesMaxScaleRank, hi.CitiesMaxScaleRank = 2, 8
		_, repLo := renderReport(t, mustRenderer(t, lo), d, nil, opts)
		_, repHi := renderReport(t, mustRenderer(t, hi), d, nil, opts)
		a, _ := count(repLo, kindCity)
		b, _ := count(repHi, kindCity)
		if a >= b {
			t.Errorf("scalerank 2 labels %d cities, scalerank 8 labels %d; want fewer", a, b)
		}
	})
}

func TestPeaksAreKeyedOnTheICAONotTheCode(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	if d.Site.Code != "ATX" || d.Site.ICAO != "KATX" {
		t.Fatalf("fixture site %q / %q", d.Site.Code, d.Site.ICAO)
	}
	r := mustRenderer(t, fullStyle())
	opts := scan.DefaultRenderOptions()
	_, rep := renderReport(t, r, d, nil, opts)
	if _, n := count(rep, kindPeak); n != 4 {
		t.Errorf("KATX draws %d peak markers, want 4", n)
	}
	byCode := *d
	byCode.Site = sites.Site{Code: "ATX", ICAO: "ATX", Lat: d.Site.Lat, Lon: d.Site.Lon}
	_, rep = renderReport(t, r, &byCode, nil, opts)
	if _, n := count(rep, kindPeak); n != 0 {
		t.Errorf("a site whose ICAO field holds the 3-letter code draws %d peaks, want 0", n)
	}
	// A site with no curated list draws none either.
	tlx := loadScan(t, "tlx-n0b")
	_, rep = renderReport(t, r, tlx, nil, opts)
	if _, n := count(rep, kindPeak); n != 0 {
		t.Errorf("KTLX draws %d peaks, want 0", n)
	}
}

func TestScaleBarLabelHasAWhiteHalo(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	img, rep := renderReport(t, mustRenderer(t, fullStyle()), d, nil, opts)
	l, _ := newLayout(opts, fullStyle())
	var box rect
	for _, lb := range rep.labels {
		if lb.kind == kindScale {
			box = lb.box
		}
	}
	if box == (rect{}) {
		t.Fatal("no scale-bar label")
	}
	white := color.RGBA{255, 255, 255, 255}
	var n int
	for y := int(box.y0); y < int(box.y1); y++ {
		for x := int(box.x0); x < int(box.x1); x++ {
			if img.RGBAAt(l.ax.Min.X+x, l.ax.Min.Y+y) == white {
				n++
			}
		}
	}
	// KATX's lower right is land (#f5f0e6) or water, never white: white here is the halo.
	if n < 20 {
		t.Errorf(`%d pure-white pixels around the "20 km" label, want a halo`, n)
	}
}

func TestScaleBarIs20KilometresOnTheGround(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		lat, lon      float64
		rangeKM       float64
		width, height int
	}{
		{"katx_150", 48.19, -122.5, 150, 1000, 1100},
		{"high_latitude_460", 64.8, -147.5, 460, 1000, 1100},
		{"tall_view", 35.3, -97.3, 230, 400, 1600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := scan.RenderOptions{Width: tc.width, Height: tc.height, RangeKM: tc.rangeKM}
			l, err := newLayout(opts, fullStyle())
			if err != nil {
				t.Fatal(err)
			}
			v := newView(l, opts, tc.lat, tc.lon)
			x0, x1, y := scaleBarEnds(v, scaleBarKM)
			if !(x0 < x1) || x1 > float64(v.w) || y > float64(v.h) {
				t.Fatalf("bar (%.1f..%.1f, %.1f) is outside the %dx%d map", x0, x1, y, v.w, v.h)
			}
			at := func(px float64) (lon, lat float64) {
				lon, lat, ok := v.lcc.Inverse(px/float64(v.w)*2*v.rx-v.rx, v.ry-y/float64(v.h)*2*v.ry)
				if !ok {
					t.Fatal("projection undefined")
				}
				return lon, lat
			}
			lon0, lat0 := at(x0)
			lon1, lat1 := at(x1)
			if _, s := geo.Inverse(lat0, lon0, lat1, lon1); math.Abs(s-20000) > 20 {
				t.Errorf("bar spans %.1f m, want 20000 m within 20 m", s)
			}
		})
	}
}

func TestDensifyCurvesLongSegments(t *testing.T) {
	t.Parallel()
	got := densify([][2]float64{{-123, 48}, {-122, 48.2}})
	if len(got) < 21 {
		t.Fatalf("a 1 degree segment became %d points, want at least 21", len(got))
	}
	if got[0] != ([2]float64{-123, 48}) || got[len(got)-1] != ([2]float64{-122, 48.2}) {
		t.Errorf("ends moved: %v ... %v", got[0], got[len(got)-1])
	}
	for i := 1; i < len(got); i++ {
		if math.Abs(got[i][0]-got[i-1][0]) > 0.05+1e-9 || math.Abs(got[i][1]-got[i-1][1]) > 0.05+1e-9 {
			t.Errorf("step %d is %v -> %v, over 0.05 degrees", i, got[i-1], got[i])
		}
	}
	if got := densify([][2]float64{{1, 2}}); len(got) != 1 {
		t.Errorf("one point became %d", len(got))
	}
	if got := densify(nil); len(got) != 0 {
		t.Errorf("no points became %d", len(got))
	}
}

func TestPlacerPicksTheFirstFreeCandidate(t *testing.T) {
	t.Parallel()
	area := rect{0, 0, 200, 200}
	spec := func() labelSpec {
		return labelSpec{kind: kindCity, text: "x", w: 30, h: 10, halo: 1, cands: ringCandidates(100, 100, 30, 10, 4, dirNE)}
	}
	p := newPlacer(area, nil, true)
	first, ok := p.place(spec())
	if !ok || !first.atDefault {
		t.Fatalf("free space: ok=%v atDefault=%v", ok, first.atDefault)
	}
	// The default spot is now taken; the same label goes to another candidate.
	second, ok := p.place(spec())
	if !ok || second.atDefault || second.box.overlaps(first.box) {
		t.Errorf("second label: ok=%v atDefault=%v overlaps=%v", ok, second.atDefault, second.box.overlaps(first.box))
	}
	// Fill every candidate: the label is dropped.
	var all []rect
	for _, c := range spec().cands {
		all = append(all, rect{c[0] - 2, c[1] - 2, c[0] + 32, c[1] + 12})
	}
	p = newPlacer(area, all, true)
	if _, ok := p.place(spec()); ok {
		t.Error("a label with every candidate blocked was placed")
	}
	// Deconfliction off ignores obstacles and the map edge.
	p = newPlacer(area, all, false)
	if lb, ok := p.place(spec()); !ok || !lb.atDefault {
		t.Errorf("deconflict off: ok=%v atDefault=%v", ok, lb.atDefault)
	}
	// A candidate that leaves the map is skipped.
	edge := labelSpec{kind: kindCity, text: "x", w: 30, h: 10, halo: 1, cands: ringCandidates(190, 100, 30, 10, 4, dirNE)}
	p = newPlacer(area, nil, true)
	lb, ok := p.place(edge)
	if !ok || lb.box.x1 > area.x1 {
		t.Errorf("edge label: ok=%v box=%v", ok, lb.box)
	}
}

func TestRadarAboveLakeFills(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	// An echo everywhere: every pixel the radar reaches takes its colour.
	for i := range d.REF {
		d.REF[i] = 40
	}
	opts := scan.DefaultRenderOptions()
	style := fullStyle()
	style.ShowCounties, style.ShowRoads, style.ShowBorders = false, false, false
	style.ShowCities, style.ShowPeaks, style.ShowRadarMarker = false, false, false
	style.ShowScaleBar, style.ShowNorthArrow = false, false
	r := mustRenderer(t, style)
	l, _ := newLayout(opts, style)
	v := newView(l, opts, d.RadarLat, d.RadarLon)

	// The middle of Lake Washington, 63 km south of the site.
	lon, lat := -122.255, 47.63
	data, err := basemap.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !insideAny(data.LakesNA, lon, lat) {
		t.Fatalf("(%v, %v) is not in a lakes_north_america polygon", lon, lat)
	}
	px, py, _ := v.project(lon, lat)
	x, y := l.ax.Min.X+int(px), l.ax.Min.Y+int(py)

	noEcho := loadScan(t, "katx") // clear air: its clutter mask excludes every gate, so the lake shows
	lake, _ := renderReport(t, r, noEcho, maskFor(t, noEcho), opts)
	if got := lake.RGBAAt(x, y); got != waterColor() {
		t.Fatalf("without an echo the lake pixel is %v, want water %v", got, waterColor())
	}
	echo, _ := renderReport(t, r, d, nil, opts)
	if got, want := echo.RGBAAt(x, y), render.ColorFor(40, style.VMin, style.VMax); got != want {
		t.Errorf("with an echo the lake pixel is %v, want the radar colour %v", got, want)
	}
}

// insideAny reports whether lon/lat lies inside any polygon (even-odd).
func insideAny(polys []basemap.Polygon, lon, lat float64) bool {
	for _, p := range polys {
		in := false
		for _, ring := range p {
			for i, j := 0, len(ring)-1; i < len(ring); j, i = i, i+1 {
				a, b := ring[i], ring[j]
				if (a[1] > lat) != (b[1] > lat) && lon < (b[0]-a[0])*(lat-a[1])/(b[1]-a[1])+a[0] {
					in = !in
				}
			}
		}
		if in {
			return true
		}
	}
	return false
}

func TestGolden(t *testing.T) {
	update := os.Getenv("RADAR_UPDATE_GOLDEN") == "1"
	for _, id := range []string{"katx", "tlx-n0b", "l2-storm"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			d := loadScan(t, id)
			r := mustRenderer(t, fullStyle())
			got, _, err := r.Render(t.Context(), d, maskFor(t, d), scan.DefaultRenderOptions())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", "golden", id+".png")
			if update {
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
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

func BenchmarkRenderStorm(b *testing.B) {
	d := loadScan(b, "l2-storm")
	mask := maskFor(b, d)
	r := mustRenderer(b, fullStyle())
	opts := scan.DefaultRenderOptions()
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := r.Render(b.Context(), d, mask, opts); err != nil {
			b.Fatal(err)
		}
	}
}
