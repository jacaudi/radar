package png

import (
	"slices"
	"strings"
	"testing"
)

func TestFooterLines(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	d.Tilt = 1
	want := []string{
		"IND  •  0.5° (tilt 1) base reflectivity  •  2026-11-29 21:07 UTC  •  radar test",
		"IND  •  0.5° (tilt 1) base reflectivity  •  2026-11-29 21:07 UTC",
		"IND  •  0.5° (tilt 1)  •  2026-11-29 21:07 UTC",
		"IND  •  2026-11-29 21:07 UTC",
		"IND  21:07 UTC",
	}
	if got := scanLines(d, "test"); !slices.Equal(got, want) {
		t.Errorf("scanLines =\n%q\nwant\n%q", got, want)
	}
}

// The footer names the served tilt with its angle (issue #47).
func TestFooterNamesTheServedTilt(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	d.Tilt, d.ElevationDeg = 3, 1.318359375
	if got := scanLines(d, "test")[0]; !strings.HasPrefix(got, "IND  •  1.3° (tilt 3) base reflectivity") {
		t.Errorf("footer %q does not name tilt 3 at 1.3°", got)
	}
}

func TestFooterPrefixesVOnlyToAVersionNumber(t *testing.T) {
	t.Parallel()
	d := loadScan(t, "l2-storm")
	for version, want := range map[string]string{
		"0.1.0": "radar v0.1.0",
		// A git tag passed straight through must not become "vv0.2.0".
		"v0.2.0": "radar v0.2.0",
		// An image built without a release version must not print "radar vdevelopment".
		"development": "radar development",
	} {
		if got := scanLines(d, version)[0]; !strings.HasSuffix(got, "•  "+want) {
			t.Errorf("version %q: first line %q, want it to end %q", version, got, want)
		}
	}
}

func TestColourBarTicksLeaveTheRightEndForTheUnit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		vmin, vmax   float64
		barWidthInch float64
		want         []int
	}{
		{"default", 5, 75, 9.7, []int{10, 20, 30, 40, 50, 60, 70}},
		// 70 would sit at the bar's right end, under the unit.
		{"scale_ends_on_a_tick", 5, 70, 9.7, []int{10, 20, 30, 40, 50, 60}},
		{"negative", -20, 75, 9.7, []int{-20, -10, 0, 10, 20, 30, 40, 50, 60, 70}},
		// A 200 px wide image: the unit takes the same inches of a short bar.
		{"narrow", 5, 75, 1.7, []int{10, 20, 30, 40, 50}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := colorbarTicks(tc.vmin, tc.vmax, tc.barWidthInch); !slices.Equal(got, tc.want) {
				t.Errorf("colorbarTicks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTheFooterLineFitsEveryAllowedWidth(t *testing.T) {
	t.Parallel()
	// One 12 pt line measures about 650 px, so at width 400 both ends were cut
	// off, and width may be as small as 200. Fields drop as the width falls;
	// the site and the scan time survive at every width. The longest form
	// names a tilt (issue #47).
	d := loadScan(t, "l2-storm")
	d.Tilt = 12
	fonts, err := loadFonts()
	if err != nil {
		t.Fatal(err)
	}
	face := newFace(fonts.regular, footerPt, 100)
	defer face.Close()
	for width := 200; width <= 1000; width += 50 {
		line := fitLine(face, scanLines(d, "0.1.0"), float64(width)-2*lineMarginIn*100)
		if !strings.Contains(line, "IND") || !strings.Contains(line, "21:07 UTC") {
			t.Errorf("width %d: %q lost the site or the time", width, line)
		}
		if w := measure(face, line); w > float64(width)-2*lineMarginIn*100 {
			t.Errorf("width %d: %q is %.0f px, over the room", width, line, w)
		}
	}
	// A wide footer keeps every field.
	if line := fitLine(face, scanLines(d, "0.1.0"), 1000-20); !strings.Contains(line, "base reflectivity") || !strings.Contains(line, "radar ") {
		t.Errorf("a 1000 px footer is %q, want every field", line)
	}
}
