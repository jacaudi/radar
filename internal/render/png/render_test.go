package png

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
)

func newRenderer(tb testing.TB, mut func(*scan.RenderOptions)) (*Renderer, scan.RenderOptions) {
	tb.Helper()
	r, err := New(defaultStyle(), "test")
	if err != nil {
		tb.Fatal(err)
	}
	opts := scan.DefaultRenderOptions()
	if mut != nil {
		mut(&opts)
	}
	return r, opts
}

func TestRegistration(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"katx", "tlx-n0b"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			d := loadScan(t, id)
			opts := scan.DefaultRenderOptions()
			l, err := newLayout(opts, defaultStyle())
			if err != nil {
				t.Fatal(err)
			}
			v := newView(l, opts, d.RadarLat, d.RadarLon)

			// Where the projection puts the site.
			sx, sy := geo.NewLCC(d.RadarLat, d.RadarLon).Forward(d.RadarLon, d.RadarLat)
			wantX, wantY := v.projToPixel(sx, sy)

			// The pixel whose inverse lands nearest range 0 from the radar.
			best, bestRange := image.Point{}, math.Inf(1)
			for j := int(wantY) - 6; j <= int(wantY)+6; j++ {
				for i := int(wantX) - 6; i <= int(wantX)+6; i++ {
					lon, lat, ok := v.lonLat(i, j)
					if !ok {
						continue
					}
					if _, s := geo.Inverse(d.RadarLat, d.RadarLon, lat, lon); s < bestRange {
						best, bestRange = image.Pt(i, j), s
					}
				}
			}
			if bestRange > d.GateSpacingM {
				t.Errorf("nearest pixel is %.0f m from the radar, want within one gate (%.0f m)", bestRange, d.GateSpacingM)
			}
			if math.Abs(float64(best.X)+0.5-wantX) > 1 || math.Abs(float64(best.Y)+0.5-wantY) > 1 {
				t.Errorf("site projects to pixel (%.2f, %.2f), the range-0 pixel is %v", wantX, wantY, best)
			}
		})
	}
}

// radarColours is every colour the radar layer can paint.
func radarColours(vmin, vmax float64) map[color.RGBA]bool {
	out := map[color.RGBA]bool{}
	for i := range 256 {
		out[render.ColorFor(vmin+(float64(i)+0.5)/256*(vmax-vmin), vmin, vmax)] = true
	}
	return out
}

func TestRadarLayerPartialSweepPaintsOnlySector(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "ktlx-smoke")
	edges := geo.AzimuthEdges(d.Azimuth)
	// The brief's envelope is 152.2..213.7 degrees; the sweep's own edges are tighter.
	lo, hi := edges[0], edges[len(edges)-1]
	if lo < 152.2 || hi > 213.7 {
		t.Fatalf("fixture sector is %.2f..%.2f, outside 152.2..213.7", lo, hi)
	}
	opts := scan.DefaultRenderOptions()
	img := renderImage(t, defaultStyle(), d, maskFor(t, d), opts)
	l, err := newLayout(opts, defaultStyle())
	if err != nil {
		t.Fatal(err)
	}
	v := newView(l, opts, d.RadarLat, d.RadarLon)
	colours := radarColours(5, 75)

	var inside, outside int
	for j := 2; j < v.h-2; j++ {
		for i := 2; i < v.w-2; i++ {
			if !colours[img.RGBAAt(l.ax.Min.X+i, l.ax.Min.Y+j)] {
				continue
			}
			lon, lat, _ := v.lonLat(i, j)
			az, _ := geo.Inverse(d.RadarLat, d.RadarLon, lat, lon)
			deg := math.Mod(az*180/math.Pi+360, 360)
			if deg >= lo-0.05 && deg <= hi+0.05 {
				inside++
			} else {
				outside++
			}
		}
	}
	if outside != 0 {
		t.Errorf("%d radar-coloured pixels outside the %.1f..%.1f sector", outside, lo, hi)
	}
	if inside < 200 {
		t.Errorf("only %d radar-coloured pixels inside the sector; the layer is empty", inside)
	}
}

// oneGateScan is a full circle of 1-degree rays whose only valid gate is
// ray 10, gate 50.
func oneGateScan() *scan.DecodedScan {
	const rays, gates = 360, 100
	d := &scan.DecodedScan{
		RadarLat: 35.3333, RadarLon: -97.2778, ElevationDeg: 0.5,
		Azimuth: make([]float64, rays), Elevation: make([]float64, rays),
		FirstGateM: 2000, GateSpacingM: 1000, NGates: gates, REF: make([]float32, rays*gates),
	}
	for i := range d.Azimuth {
		d.Azimuth[i], d.Elevation[i] = float64(i), 0.5
	}
	for i := range d.REF {
		d.REF[i] = float32(math.NaN())
	}
	d.REF[10*gates+50] = 40
	return d
}

func TestTrueSizeGates(t *testing.T) {
	t.Parallel()
	d := oneGateScan()
	opts := scan.DefaultRenderOptions()
	style := defaultStyle()
	style.ShowLakes = false
	img := renderImage(t, style, d, nil, opts)
	l, err := newLayout(opts, style)
	if err != nil {
		t.Fatal(err)
	}
	v := newView(l, opts, d.RadarLat, d.RadarLon)
	want := render.ColorFor(40, style.VMin, style.VMax)
	azEdges := geo.AzimuthEdges(d.Azimuth)

	var painted int
	for j := range v.h {
		for i := range v.w {
			if img.RGBAAt(l.ax.Min.X+i, l.ax.Min.Y+j) != want {
				continue
			}
			painted++
			lon, lat, _ := v.lonLat(i, j)
			az, s := geo.Inverse(d.RadarLat, d.RadarLon, lat, lon)
			deg := math.Mod(az*180/math.Pi+360, 360)
			slant := geo.SlantRange(s, 0.5)
			if deg < azEdges[10]-0.011 || deg > azEdges[11]+0.011 {
				t.Errorf("pixel (%d,%d) is at azimuth %.3f, outside ray 10 [%.2f, %.2f]", i, j, deg, azEdges[10], azEdges[11])
			}
			if slant < 51500-1 || slant > 52500+1 {
				t.Errorf("pixel (%d,%d) is at slant range %.1f, outside gate 50 [51500, 52500]", i, j, slant)
			}
		}
	}
	// The gate is 1 degree wide and 1000 m deep at about 52 km: about
	// 0.01745 * 52000 * 1000 = 9.1e5 m^2, on a 309 m pixel (9.6e4 m^2): about 9.5.
	pixelM := 2 * opts.RangeKM * 1000 / float64(v.w)
	wantPx := (math.Pi / 180) * 52000 * 1000 / (pixelM * pixelM)
	if float64(painted) < wantPx*0.6 || float64(painted) > wantPx*1.4 {
		t.Errorf("painted %d pixels, want about %.1f (a gate drawn at true size)", painted, wantPx)
	}
}

func TestRenderSizes(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "ktlx-smoke")
	for _, tc := range []struct {
		name       string
		reqW, reqH int // 0: the default 1000 x 1100
		w, h       int
		showBar    bool
		showFooter bool
		dpi        int
	}{
		{name: "default", w: 1000, h: 1100 + 50 + 88, showBar: true, showFooter: true, dpi: 100},
		{name: "footer_off", w: 1000, h: 1100 + 30 + 50, showBar: true, showFooter: false, dpi: 100},
		{name: "colour_bar_off", w: 1000, h: 1100 + 88, showBar: false, showFooter: true, dpi: 100},
		{name: "both_off", w: 1000, h: 1100 + 30, showBar: false, showFooter: false, dpi: 100},
		{name: "dpi_50", w: 1000, h: 1100 + 25 + 44, showBar: true, showFooter: true, dpi: 50},
		{name: "narrow", reqW: 200, reqH: 200, w: 200, h: 200 + 50 + 88, showBar: true, showFooter: true, dpi: 100},
		{name: "width_600", reqW: 600, reqH: 650, w: 600, h: 650 + 50 + 88, showBar: true, showFooter: true, dpi: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			style := defaultStyle()
			style.ShowColorbar, style.ShowFooter, style.DPI = tc.showBar, tc.showFooter, tc.dpi
			r, err := New(style, "test")
			if err != nil {
				t.Fatal(err)
			}
			opts := scan.DefaultRenderOptions()
			if tc.reqW != 0 {
				opts.Width, opts.Height = tc.reqW, tc.reqH
			}
			payload, _, err := r.Render(t.Context(), d, maskFor(t, d), opts)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := png.DecodeConfig(bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Width != tc.w || cfg.Height != tc.h {
				t.Errorf("image is %d x %d, want %d x %d", cfg.Width, cfg.Height, tc.w, tc.h)
			}
		})
	}
}

func TestStripHeights(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		bar, footer       bool
		dpi               int
		title, cbar, foot int
	}{
		{name: "both", bar: true, footer: true, dpi: 100, title: 0, cbar: 50, foot: 88},
		{name: "no_bar", bar: false, footer: true, dpi: 100, title: 0, cbar: 0, foot: 88},
		// With the footer off, its line moves to a title strip above the map.
		{name: "no_footer", bar: true, footer: false, dpi: 100, title: 30, cbar: 50, foot: 0},
		{name: "neither", bar: false, footer: false, dpi: 100, title: 30, cbar: 0, foot: 0},
		// Every strip is sized for text set in points: twice the dpi, twice the pixels.
		{name: "dpi_200", bar: true, footer: true, dpi: 200, title: 0, cbar: 100, foot: 176},
		// A short map keeps a strip tall enough for its text (png.py: 16 px at height 200 was too small).
		{name: "short_map", bar: true, footer: true, dpi: 100, title: 0, cbar: 50, foot: 88},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			style := defaultStyle()
			style.ShowColorbar, style.ShowFooter, style.DPI = tc.bar, tc.footer, tc.dpi
			title, bar, foot := stripHeights(style)
			if title != tc.title || bar != tc.cbar || foot != tc.foot {
				t.Errorf("stripHeights = (%d, %d, %d), want (%d, %d, %d)", title, bar, foot, tc.title, tc.cbar, tc.foot)
			}
		})
	}
}

func TestMetadata(t *testing.T) {
	t.Parallel()
	r, _ := newRenderer(t, nil)
	if r.Name() != "png" || r.MediaType() != "image/png" || !r.AcceptsViewOptions() || r.AcceptsMinDBZ() {
		t.Errorf("renderer reports %q %q %v %v", r.Name(), r.MediaType(), r.AcceptsViewOptions(), r.AcceptsMinDBZ())
	}
}

func TestNewRejectsBadStyle(t *testing.T) {
	t.Parallel()
	for name, mut := range map[string]func(*testing.T) error{
		"zero_dpi": func(*testing.T) error {
			s := defaultStyle()
			s.DPI = 0
			_, err := New(s, "x")
			return err
		},
		"inverted_scale": func(*testing.T) error {
			s := defaultStyle()
			s.VMin, s.VMax = 75, 5
			_, err := New(s, "x")
			return err
		},
		"negative_border": func(*testing.T) error {
			s := defaultStyle()
			s.BorderPX = -1
			_, err := New(s, "x")
			return err
		},
	} {
		if err := mut(t); err == nil {
			t.Errorf("%s: New returned no error", name)
		}
	}
}

func TestRenderRejectsBadOptions(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "ktlx-smoke")
	r, opts := newRenderer(t, nil)
	for name, mut := range map[string]func(*scan.RenderOptions){
		"no_width":       func(o *scan.RenderOptions) { o.Width = 0 },
		"border_covers":  func(o *scan.RenderOptions) { o.Width = 30 },
		"no_range":       func(o *scan.RenderOptions) { o.RangeKM = 0 },
		"nan_range":      func(o *scan.RenderOptions) { o.RangeKM = math.NaN() },
		"height_nothing": func(o *scan.RenderOptions) { o.Height = 30 },
	} {
		o := opts
		mut(&o)
		if _, _, err := r.Render(t.Context(), d, maskFor(t, d), o); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, _, err := r.Render(t.Context(), d, make([]bool, 3), opts); err == nil {
		t.Error("a mask of the wrong length was accepted")
	}
}

func TestRenderHonoursCancelledContext(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "ktlx-smoke")
	r, opts := newRenderer(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := r.Render(ctx, d, maskFor(t, d), opts); err == nil {
		t.Error("a cancelled context rendered")
	}
}

func TestWaterReachesTheBottomEdgeOfTheMap(t *testing.T) {
	t.Parallel()
	// KATX's default view has open Pacific in its bottom-left corner.
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	img := renderImage(t, defaultStyle(), d, maskFor(t, d), opts)
	l, err := newLayout(opts, defaultStyle())
	if err != nil {
		t.Fatal(err)
	}
	water := waterColor()
	var wrong int
	var first image.Point
	for y := l.ax.Max.Y - 34; y < l.ax.Max.Y-4; y++ {
		for x := l.ax.Min.X + 4; x < l.ax.Min.X+34; x++ {
			if img.RGBAAt(x, y) != water {
				if wrong == 0 {
					first = image.Pt(x, y)
				}
				wrong++
			}
		}
	}
	if wrong != 0 {
		t.Errorf("%d pixels of the corner are not water %v; first %v is %v", wrong, water, first, img.RGBAAt(first.X, first.Y))
	}
}

func TestLandIsFilled(t *testing.T) {
	t.Parallel()
	// KTLX is on land in Oklahoma: the radar-free centre of the map is land.
	d := loadScan(t, "tlx-n0b")
	opts := scan.DefaultRenderOptions()
	opts.RangeKM = 20
	style := defaultStyle()
	all := make([]bool, len(d.REF))
	for i := range all {
		all[i] = true
	}
	img := renderImage(t, style, d, all, opts)
	l, _ := newLayout(opts, style)
	cx, cy := l.ax.Min.X+l.ax.Dx()/2, l.ax.Min.Y+l.ax.Dy()/2
	if got, want := img.RGBAAt(cx, cy), landColor(); got != want {
		t.Errorf("map centre is %v, want land %v", got, want)
	}
}

func TestMapIsClippedToTheFrame(t *testing.T) {
	t.Parallel()
	// Land, lakes and radar all extend past the axes box; the margin stays white.
	d := loadScan(t, "l2-storm")
	opts := scan.DefaultRenderOptions()
	img := renderImage(t, defaultStyle(), d, maskFor(t, d), opts)
	l, err := newLayout(opts, defaultStyle())
	if err != nil {
		t.Fatal(err)
	}
	white := color.RGBA{255, 255, 255, 255}
	var wrong int
	var first image.Point
	for y := range l.height {
		for x := range l.width {
			if image.Pt(x, y).In(l.ax.Inset(-2)) || y >= l.title+opts.Height {
				continue
			}
			if img.RGBAAt(x, y) != white {
				if wrong == 0 {
					first = image.Pt(x, y)
				}
				wrong++
			}
		}
	}
	if wrong != 0 {
		t.Errorf("%d pixels outside the frame are not white; first %v is %v", wrong, first, img.RGBAAt(first.X, first.Y))
	}
}

func TestFrameIsDrawnOnTheAxesEdge(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	img := renderImage(t, defaultStyle(), d, maskFor(t, d), opts)
	l, _ := newLayout(opts, defaultStyle())
	black := color.RGBA{0, 0, 0, 255}
	// png.py frame: one black pixel on each edge (reference l2-storm.png:
	// x=15 and x=985, y=15 and y=1085), a 5 % grey on its outer side.
	mid := l.ax.Min.Y + l.ax.Dy()/2
	for _, p := range []image.Point{{l.ax.Min.X, mid}, {l.ax.Max.X, mid}, {l.ax.Min.X + 300, l.ax.Min.Y}, {l.ax.Min.X + 300, l.ax.Max.Y}} {
		if got := img.RGBAAt(p.X, p.Y); got != black {
			t.Errorf("frame pixel %v is %v, want black", p, got)
		}
	}
}

func TestColourBarSpansTheFrame(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	style := defaultStyle()
	img := renderImage(t, style, d, maskFor(t, d), opts)
	l, _ := newLayout(opts, style)
	top := l.title + opts.Height
	barTop, barBottom := top+2, top+2+26 // furniture.py:29-30 at 100 dpi
	mid := (barTop + barBottom) / 2
	black := color.RGBA{0, 0, 0, 255}
	if got := img.RGBAAt(l.ax.Min.X, mid); got != black {
		t.Errorf("bar's left edge %v is %v, want black", image.Pt(l.ax.Min.X, mid), got)
	}
	if got := img.RGBAAt(l.ax.Max.X, mid); got != black {
		t.Errorf("bar's right edge %v is %v, want black", image.Pt(l.ax.Max.X, mid), got)
	}
	// Under the outline the bar is the scale itself: dBZ at x.
	for _, dbz := range []float64{10, 35, 60} {
		x := l.ax.Min.X + int((dbz-style.VMin)/(style.VMax-style.VMin)*float64(l.ax.Dx()))
		if got, want := img.RGBAAt(x, mid), render.ColorFor(dbz, style.VMin, style.VMax); got != want {
			t.Errorf("bar at %.0f dBZ (x=%d) is %v, want %v", dbz, x, got, want)
		}
	}
	// A tick under every tenth dBZ: 10..70.
	for dbz := 10.0; dbz <= 70; dbz += 10 {
		x := int(math.Floor(float64(l.ax.Min.X) + (dbz-style.VMin)/(style.VMax-style.VMin)*float64(l.ax.Dx())))
		if got := img.RGBAAt(x, barBottom+3); got.R > 90 || got.G > 90 || got.B > 90 {
			t.Errorf("no tick at %.0f dBZ: pixel (%d,%d) is %v", dbz, x, barBottom+3, got)
		}
	}
	// And none between them.
	x := int(float64(l.ax.Min.X) + (15-style.VMin)/(style.VMax-style.VMin)*float64(l.ax.Dx()))
	if got := img.RGBAAt(x, barBottom+3); got != (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("unexpected mark at 15 dBZ: %v", got)
	}
}

// darkIn returns the bounding box of dark pixels (any channel below 128) in r.
func darkIn(img *image.RGBA, r image.Rectangle) (image.Rectangle, bool) {
	box, found := image.Rectangle{Min: r.Max, Max: r.Min}, false
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if c.R < 128 || c.G < 128 || c.B < 128 {
				box = box.Union(image.Rect(x, y, x+1, y+1))
				found = true
			}
		}
	}
	return box, found
}

func TestUnitLabelIsWholeAndRightAligned(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	img := renderImage(t, defaultStyle(), d, maskFor(t, d), opts)
	l, _ := newLayout(opts, defaultStyle())
	top := l.title + opts.Height
	// reference l2-storm.png: "dBZ" spans x 957..984, y 1135..1144.
	box, ok := darkIn(img, image.Rect(l.ax.Max.X-60, top+36, l.width, top+50))
	if !ok {
		t.Fatal("no unit label")
	}
	if box.Max.X > l.ax.Max.X+1 || box.Max.X < l.ax.Max.X-4 {
		t.Errorf("unit label ends at x=%d, want just inside the bar's right end %d", box.Max.X, l.ax.Max.X)
	}
	if w := box.Dx(); w < 22 || w > 32 {
		t.Errorf("unit label is %d px wide, want about 28", w)
	}
}

func TestFooterLineIsInsideTheImageAt200px(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	opts.Width, opts.Height = 200, 200
	img := renderImage(t, defaultStyle(), d, maskFor(t, d), opts)
	l, _ := newLayout(opts, defaultStyle())
	footer := image.Rect(0, l.height-88, l.width, l.height)
	box, ok := darkIn(img, footer)
	if !ok {
		t.Fatal("the footer strip is blank")
	}
	// furniture.py:270: 0.10 in of clear space at each end.
	if box.Min.X < 10-1 || box.Max.X > 200-10+1 {
		t.Errorf("footer text spans x %d..%d of 200", box.Min.X, box.Max.X)
	}
	if !box.In(footer) {
		t.Errorf("footer text %v leaves its strip %v", box, footer)
	}
}

func TestFooterOffMovesTheLineAboveTheMap(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	opts := scan.DefaultRenderOptions()
	style := defaultStyle()
	style.ShowFooter = false
	img := renderImage(t, style, d, maskFor(t, d), opts)
	l, _ := newLayout(opts, style)
	box, ok := darkIn(img, image.Rect(0, 0, l.width, l.title))
	if !ok {
		t.Fatal("the title strip is blank")
	}
	if box.Min.Y < 2 || box.Max.Y > l.title-2 {
		t.Errorf("title text spans y %d..%d of a %d px strip; the image edge would clip it", box.Min.Y, box.Max.Y, l.title)
	}
	if box.Max.Y > l.ax.Min.Y-2 {
		t.Errorf("title text reaches y=%d, the map starts at %d", box.Max.Y, l.ax.Min.Y)
	}
	// And nothing is left in the strip under the colour bar.
	if _, ok := darkIn(img, image.Rect(0, l.title+opts.Height+50, l.width, l.height)); ok {
		t.Error("something is drawn below the colour bar with the footer off")
	}
}

func TestImageDoesNotDependOnTheClock(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "ktlx-smoke")
	r, opts := newRenderer(t, func(o *scan.RenderOptions) { o.Width, o.Height = 400, 400 })
	mask := maskFor(t, d)
	a, _, err := r.Render(t.Context(), d, mask, opts)
	if err != nil {
		t.Fatal(err)
	}
	later := *d
	later.UploadedAt = time.Now()
	b, _, err := r.Render(t.Context(), &later, mask, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Error("the image changed with UploadedAt")
	}
}

func TestExcludedGatesAreNotDrawn(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r, opts := newRenderer(t, func(o *scan.RenderOptions) { o.Width, o.Height = 500, 500 })
	all := make([]bool, len(d.REF))
	for i := range all {
		all[i] = true
	}
	with, _, err := r.Render(t.Context(), d, maskFor(t, d), opts)
	if err != nil {
		t.Fatal(err)
	}
	without, _, err := r.Render(t.Context(), d, all, opts)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(with, without) {
		t.Error("the clutter mask changed nothing")
	}
	// With everything excluded the radar layer is empty: no radar colour anywhere.
	img := renderImage(t, defaultStyle(), d, all, opts)
	colours := radarColours(5, 75)
	var painted int
	// The colour bar legitimately carries radar colours, and the frame is
	// black, which is also the scale's last entry: look inside the frame only.
	for y := 17; y < opts.Height-17; y++ {
		for x := 17; x < opts.Width-17; x++ {
			if colours[img.RGBAAt(x, y)] {
				painted++
			}
		}
	}
	if painted != 0 {
		t.Errorf("%d radar-coloured pixels with every gate excluded", painted)
	}
}

func TestBBoxDescribesTheDataNotTheViewOrTheMask(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r, opts := newRenderer(t, func(o *scan.RenderOptions) { o.Width, o.Height = 300, 300 })
	mask := maskFor(t, d)
	_, base, err := r.Render(t.Context(), d, mask, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(base) != 4 {
		t.Fatalf("bbox = %v", base)
	}
	if !(base[0] < d.RadarLon && d.RadarLon < base[2] && base[1] < d.RadarLat && d.RadarLat < base[3]) {
		t.Errorf("bbox %v does not surround the radar (%v, %v)", base, d.RadarLon, d.RadarLat)
	}
	// 230 km of range at 40N: about 3.3 degrees of longitude each way, 2.1 of latitude.
	if w, h := base[2]-base[0], base[3]-base[1]; w < 5 || w > 7.5 || h < 3.5 || h > 5 {
		t.Errorf("bbox %v is %.2f x %.2f degrees; want about 6.7 x 4.1 for a 230 km sweep", base, w, h)
	}
	lat, lon := 45.0, -120.0
	for name, mut := range map[string]func(*scan.RenderOptions){
		"wide":       func(o *scan.RenderOptions) { o.RangeKM = 400 },
		"narrow":     func(o *scan.RenderOptions) { o.RangeKM = 50 },
		"recentered": func(o *scan.RenderOptions) { o.CenterLat, o.CenterLon = &lat, &lon },
	} {
		o := opts
		mut(&o)
		_, got, err := r.Render(t.Context(), d, mask, o)
		if err != nil {
			t.Fatal(name, err)
		}
		if !equalBBox(got, base) {
			t.Errorf("%s: bbox %v, want %v", name, got, base)
		}
	}
	all := make([]bool, len(d.REF))
	for i := range all {
		all[i] = true
	}
	if _, got, _ := r.Render(t.Context(), d, all, opts); !equalBBox(got, base) {
		t.Errorf("bbox changed with the clutter mask: %v, want %v", got, base)
	}
}

func equalBBox(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestBBoxIsNilWithoutFiniteGates(t *testing.T) {
	t.Parallel()
	d := oneGateScan()
	for i := range d.REF {
		d.REF[i] = float32(math.NaN())
	}
	r, opts := newRenderer(t, func(o *scan.RenderOptions) { o.Width, o.Height = 200, 200 })
	_, bbox, err := r.Render(t.Context(), d, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if bbox != nil {
		t.Errorf("bbox = %v, want nil", bbox)
	}
}

func TestConcurrentRenders(t *testing.T) {
	d := loadScan(t, "tlx-n0b")
	mask := maskFor(t, d)
	r, opts := newRenderer(t, func(o *scan.RenderOptions) { o.Width, o.Height = 400, 400 })
	want, wantBBox, err := r.Render(t.Context(), d, mask, opts)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			got, bbox, err := r.Render(t.Context(), d, mask, opts)
			switch {
			case err != nil:
				errs <- err
			case !bytes.Equal(got, want) || !equalBBox(bbox, wantBBox):
				errs <- errors.New("concurrent render differs from the serial one")
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

func BenchmarkRenderTLX(b *testing.B) {
	d := loadScan(b, "tlx-n0b")
	mask := maskFor(b, d)
	r, opts := newRenderer(b, nil)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := r.Render(b.Context(), d, mask, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func TestPolygonCullingChangesNothing(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "katx")
	all := make([]bool, len(d.REF))
	for i := range all {
		all[i] = true
	}
	for _, tc := range []struct {
		name          string
		lat, lon, rng float64
	}{
		{"puget_sound", 47.6, -122.3, 150},
		{"whole_coast", 47.6, -122.3, 460},
		{"zoomed_shore", 48.5, -123.0, 12},
		{"great_lakes", 43.5, -84.0, 460},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lat, lon := tc.lat, tc.lon
			opts := scan.RenderOptions{Width: 500, Height: 500, RangeKM: tc.rng, CenterLat: &lat, CenterLon: &lon}
			culled, _ := newRenderer(t, nil)
			full, _ := newRenderer(t, nil)
			full.noCull = true
			a, _, err := culled.draw(t.Context(), d, all, opts)
			if err != nil {
				t.Fatal(err)
			}
			b, _, err := full.draw(t.Context(), d, all, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a.Pix, b.Pix) {
				t.Error("skipping polygons that miss the view changed the image")
			}
		})
	}
}

func TestViewsAnywhereOnEarthRender(t *testing.T) {
	t.Parallel()
	// center_lat/center_lon accept anywhere (app.py:192-193): outside the
	// basemap's boxes, across the antimeridian or at a pole there is water and
	// radar but no error.
	d := loadScan(t, "ktlx-smoke")
	for _, tc := range []struct {
		name     string
		lat, lon float64
		land     bool // the view is inside the basemap's coverage and has land
	}{
		{"sydney", -33.9, 151.2, false},
		{"north_pole", 89.9, 0, false},
		{"south_pole", -89.9, 10, false},
		{"antimeridian", 0, 180, false},
		{"guam", 13.5, 144.8, true},
		{"hawaii", 20.8, -156.3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lat, lon := tc.lat, tc.lon
			opts := scan.RenderOptions{Width: 300, Height: 300, RangeKM: 100, CenterLat: &lat, CenterLon: &lon}
			style := defaultStyle()
			img := renderImage(t, style, d, nil, opts)
			l, _ := newLayout(opts, style)
			var landPx int
			for y := l.ax.Min.Y; y < l.ax.Max.Y; y++ {
				for x := l.ax.Min.X; x < l.ax.Max.X; x++ {
					if img.RGBAAt(x, y) == landColor() {
						landPx++
					}
				}
			}
			if tc.land != (landPx > 0) {
				t.Errorf("%d land pixels, want land: %v", landPx, tc.land)
			}
		})
	}
}
