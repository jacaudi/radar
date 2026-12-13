package png

import (
	"bytes"
	"image/color"
	"slices"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// square is a closed ring 2·half km across, centred az° and km from d's radar.
func square(d *scan.DecodedScan, az, km, half float64) [][2]float64 {
	c := offset(d, az, km)
	dLat := half / 111.0
	dLon := half / 85.0
	return [][2]float64{
		{c[0] - dLon, c[1] - dLat}, {c[0] + dLon, c[1] - dLat}, {c[0] + dLon, c[1] + dLat},
		{c[0] - dLon, c[1] + dLat}, {c[0] - dLon, c[1] - dLat},
	}
}

// testProbSevere has four objects around d's radar: 94% and 40% on the map,
// 10% on the map but below auto's threshold, and 80% 300 km out, off a
// 150 km map.
func testProbSevere(d *scan.DecodedScan) *scan.ProbSevere {
	return &scan.ProbSevere{
		ValidTime: time.Date(2026, 6, 17, 22, 2, 41, 0, time.UTC), Product: "ProbSevere 3.0",
		Objects: []scan.ProbSevereObject{
			{ID: "1", Ring: square(d, 200, 60, 8), Severe: 94, Hail: 89, Wind: 86, Tor: 59},
			{ID: "2", Ring: square(d, 90, 40, 6), Severe: 40},
			{ID: "3", Ring: square(d, 330, 70, 6), Severe: 10},
			{ID: "4", Ring: square(d, 0, 300, 8), Severe: 80},
		},
	}
}

// withProbSevere is the default options, at the default size, drawing ps
// with threshold m.
func withProbSevere(ps *scan.ProbSevere, m scan.ProbMin) scan.RenderOptions {
	opts := scan.DefaultRenderOptions()
	opts.Overlays.ProbSevere = ps
	opts.ProbMin = m
	return opts
}

// TestProbSevereLabelsTheObjectsAtOrAboveTheThreshold: auto draws the
// objects on the map at 30% or more, each labelled with its ProbSevere; an
// explicit threshold replaces 30; InView counts every object on the map,
// Shown those drawn (owner, issue #50).
func TestProbSevereLabelsTheObjectsAtOrAboveTheThreshold(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, fullStyle())
	mask := maskFor(t, d)
	for _, c := range []struct {
		min    scan.ProbMin
		labels []string
	}{
		{scan.ProbMin{}, []string{"40", "94"}},
		{scan.ProbMin{Set: true}, []string{"10", "40", "94"}},
		{scan.ProbMin{Set: true, N: 41}, []string{"94"}},
		{scan.ProbMin{Set: true, N: 100}, nil},
	} {
		ps := testProbSevere(d)
		_, rep := renderReport(t, r, d, mask, withProbSevere(ps, c.min))
		if got := labelTexts(rep, kindProbSevere); !slices.Equal(got, c.labels) {
			t.Errorf("%+v: labels %v, want %v", c.min, got, c.labels)
		}
		if ps.InView != 3 || ps.Shown != len(c.labels) {
			t.Errorf("%+v: in view %d, shown %d; want 3, %d", c.min, ps.InView, ps.Shown, len(c.labels))
		}
		for _, lb := range rep.labels {
			for _, m := range rep.markers {
				if lb.box.overlaps(m.box) {
					t.Errorf("label %q overlaps a %s marker", lb.text, m.kind)
				}
			}
		}
	}
}

// TestProbSevereOutlines: a drawn object's outline changes the pixels along
// it, coloured by its ProbSevere on a dark edge; a hidden object's leaves
// them as they were; nothing is filled.
func TestProbSevereOutlines(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, bareStyle())
	ps := testProbSevere(d)
	opts := withProbSevere(ps, scan.ProbMin{})
	l, err := newLayout(opts, bareStyle())
	if err != nil {
		t.Fatal(err)
	}
	v := newView(l, opts, d.RadarLat, d.RadarLon)
	mask := maskFor(t, d)
	plain, _ := sharedReport(t, bareStyle(), "l2-storm", true, scan.DefaultRenderOptions())
	drawn, _ := renderReport(t, r, d, mask, opts)
	for _, pt := range ps.Objects[0].Ring {
		if !changedNear(l, v, plain, drawn, pt) {
			t.Errorf("94%% object: nothing drawn at %v", pt)
		}
	}
	for _, pt := range ps.Objects[2].Ring {
		if changedNear(l, v, plain, drawn, pt) {
			t.Errorf("10%% object drawn at %v under auto", pt)
		}
	}
	// The middle of the 94% outline's west side is its colour; the centre of
	// the object is untouched.
	ring := ps.Objects[0].Ring
	mid := [2]float64{ring[0][0], (ring[0][1] + ring[3][1]) / 2}
	x, y, _ := v.project(mid[0], mid[1])
	if got := drawn.RGBAAt(l.ax.Min.X+int(x+0.5), l.ax.Min.Y+int(y+0.5)); !near(got, probColor(94), 40) {
		t.Errorf("outline pixel %v, want near %v", got, probColor(94))
	}
	c := offset(d, 200, 60)
	cx, cy, _ := v.project(c[0], c[1])
	if p := [2]int{l.ax.Min.X + int(cx), l.ax.Min.Y + int(cy)}; plain.RGBAAt(p[0], p[1]) != drawn.RGBAAt(p[0], p[1]) {
		t.Error("the object's inside changed: it is filled")
	}
}

func near(a, b color.RGBA, tol int) bool {
	d := func(x, y uint8) int { return max(int(x)-int(y), int(y)-int(x)) }
	return d(a.R, b.R) <= tol && d(a.G, b.G) <= tol && d(a.B, b.B) <= tol
}

// TestProbColorFollowsTheAWIPSOrder: grey at 0, violet by 10, blue by 25,
// light blue by 40, pale at 50, pink at 60, magenta from 70 (the CIMSS Quick
// Guide's AWIPS colour bar), and each step of 10 a different colour.
func TestProbColorFollowsTheAWIPSOrder(t *testing.T) {
	t.Parallel()
	grey := probColor(0)
	if grey.R != grey.G || grey.G != grey.B {
		t.Errorf("0%% = %v, not grey", grey)
	}
	if c := probColor(10); c.B <= c.R || c.R <= c.G {
		t.Errorf("10%% = %v, not violet", c)
	}
	if c := probColor(25); c.B <= c.R || c.B <= c.G {
		t.Errorf("25%% = %v, not blue", c)
	}
	if c := probColor(50); c.R < 0xc0 || c.G < 0xc0 || c.B < 0xc0 {
		t.Errorf("50%% = %v, not pale", c)
	}
	for _, p := range []int{70, 85, 100} {
		if c := probColor(p); c.R < 0xc0 || c.B < 0xc0 || c.G > 0x60 {
			t.Errorf("%d%% = %v, not magenta", p, c)
		}
	}
	for p := 0; p < 70; p += 10 {
		if probColor(p) == probColor(p+10) {
			t.Errorf("%d%% and %d%% share a colour", p, p+10)
		}
	}
	if probColor(-5) != probColor(0) || probColor(150) != probColor(100) {
		t.Error("out-of-range probabilities are not clamped")
	}
}

// TestNoProbSevereDrawsNothing: a nil overlay, a file without objects and a
// threshold no object meets all leave the render as it is without overlays.
func TestNoProbSevereDrawsNothing(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "tlx-n0b")
	r := mustRenderer(t, fullStyle())
	mask := maskFor(t, d)
	// Byte equality holds at any size, so this test renders small
	// (docs/testing.md).
	small := smallOptions(t)
	want, _, err := r.Render(t.Context(), d, mask, small)
	if err != nil {
		t.Fatal(err)
	}
	for _, opts := range []scan.RenderOptions{
		withProbSevere(nil, scan.ProbMin{}),
		withProbSevere(&scan.ProbSevere{}, scan.ProbMin{}),
		withProbSevere(testProbSevere(d), scan.ProbMin{Set: true, N: 100}),
	} {
		opts.Width, opts.Height = small.Width, small.Height
		got, _, err := r.Render(t.Context(), d, mask, opts)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%+v changed the PNG", opts.ProbMin)
		}
	}
}

// TestProbSevereWithStormTracks: both overlays draw on one map, the storm
// IDs and the probabilities each through the label placer.
func TestProbSevereWithStormTracks(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, fullStyle())
	opts := withProbSevere(testProbSevere(d), scan.ProbMin{})
	opts.Overlays.StormTracks = testTracks(d)
	_, rep := renderReport(t, r, d, maskFor(t, d), opts)
	if got := labelTexts(rep, kindProbSevere); !slices.Equal(got, []string{"40", "94"}) {
		t.Errorf("ProbSevere labels %v", got)
	}
	if got := labelTexts(rep, kindStorm); !slices.Equal(got, []string{"A0", "B0"}) {
		t.Errorf("storm labels %v", got)
	}
}

// TestProbSevereThresholdIsInclusive: an object at exactly the threshold is
// drawn, one percent under it is not; auto's threshold is 30.
func TestProbSevereThresholdIsInclusive(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	r := mustRenderer(t, fullStyle())
	mask := maskFor(t, d)
	objects := func() *scan.ProbSevere {
		return &scan.ProbSevere{Objects: []scan.ProbSevereObject{
			{ID: "a", Ring: square(d, 200, 60, 8), Severe: 30},
			{ID: "b", Ring: square(d, 90, 40, 6), Severe: 29},
		}}
	}
	for _, c := range []struct {
		min    scan.ProbMin
		labels []string
	}{
		{scan.ProbMin{}, []string{"30"}},
		{scan.ProbMin{Set: true, N: 29}, []string{"29", "30"}},
		{scan.ProbMin{Set: true, N: 31}, nil},
	} {
		_, rep := renderReport(t, r, d, mask, withProbSevere(objects(), c.min))
		if got := labelTexts(rep, kindProbSevere); !slices.Equal(got, c.labels) {
			t.Errorf("%+v: labels %v, want %v", c.min, got, c.labels)
		}
	}
}
