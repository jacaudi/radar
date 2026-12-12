package level3

import (
	"math"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// scanAt is a TLX ref whose scan started at t.
func scanAt(t time.Time) scan.Ref {
	return scan.Ref{Source: scan.SourceL2, Site: tlx, ScanTime: t}
}

func matchKey(t *testing.T, s *Source, ref scan.Ref) string {
	t.Helper()
	m, err := s.StormTracks().Match(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if m == nil {
		return ""
	}
	return m.Identity
}

// TestStormTracksMatchNewestAtOrBeforeTheScan is the owner's rule (issue #49,
// 2026-12-12): the newest NST whose volume time is at or before the scan's.
// A SAILS cut at 20:16:34 belongs to the 20:13:40 volume; an NST of a later
// volume is never drawn over an earlier scan.
func TestStormTracksMatchNewestAtOrBeforeTheScan(t *testing.T) {
	s, b := newTestSource()
	for _, at := range []time.Time{nov30(20, 7, 2), nov30(20, 13, 40), nov30(20, 19, 35)} {
		b.put(key("NST", at), nil)
	}
	b.put(key("N0B", nov30(20, 16, 0)), nil) // another product is not a match
	for _, c := range []struct {
		scan time.Time
		want string
	}{
		{nov30(20, 13, 40), key("NST", nov30(20, 13, 40))}, // the volume's own
		{nov30(20, 16, 34), key("NST", nov30(20, 13, 40))}, // a SAILS cut of it
		{nov30(20, 19, 34), key("NST", nov30(20, 13, 40))},
		{nov30(20, 19, 35), key("NST", nov30(20, 19, 35))},
		{nov30(20, 7, 1), ""},
	} {
		if got := matchKey(t, s, scanAt(c.scan)); got != c.want {
			t.Errorf("scan at %s: matched %q, want %q", c.scan.Format(time.TimeOnly), got, c.want)
		}
	}
}

// TestStormTracksMatchWithinTwentyMinutes: tracks more than 20 minutes older
// than the scan are not drawn; exactly 20 is.
func TestStormTracksMatchWithinTwentyMinutes(t *testing.T) {
	s, b := newTestSource()
	b.put(key("NST", nov30(20, 0, 0)), nil)
	if got := matchKey(t, s, scanAt(nov30(20, 20, 0))); got != key("NST", nov30(20, 0, 0)) {
		t.Errorf("20 minutes: matched %q", got)
	}
	if got := matchKey(t, s, scanAt(nov30(20, 20, 1))); got != "" {
		t.Errorf("20 minutes 1 second: matched %q, want none", got)
	}
}

func TestStormTracksMatchCrossesMidnight(t *testing.T) {
	s, b := newTestSource()
	late := time.Date(2026, 11, 29, 23, 55, 0, 0, time.UTC)
	b.put("TLX_NST_"+late.Format("2006_01_02_15_04_05"), nil)
	if got := matchKey(t, s, scanAt(nov30(0, 3, 0))); got != "TLX_NST_2026_11_29_23_55_00" {
		t.Errorf("matched %q across midnight", got)
	}
}

func TestStormTracksMatchListingFailureIsAnError(t *testing.T) {
	s, b := newTestSource()
	b.failErr = &scan.Error{Code: scan.Internal, Detail: "listing failed"}
	if _, err := s.StormTracks().Match(t.Context(), scanAt(nov30(20, 0, 0))); err == nil {
		t.Fatal("a failed listing matched nothing instead of failing")
	}
}

// TestStormTracksLoadPlacesCellsOnTheMap: the decoded I,J positions land at
// the tabular block's AZ/RAN from the radar (EWX, ±1° and ±1 nmi), and the
// status reports the volume and the cell count.
func TestStormTracksLoadPlacesCellsOnTheMap(t *testing.T) {
	s, b := newTestSource()
	ewx, _ := sites.Lookup("EWX")
	k := "EWX_NST_2026_12_11_20_16_44"
	b.put(k, fixture(t, "nst_ewx.nids"))
	var dst scan.Overlays
	sts, err := s.StormTracks().Load(t.Context(), scan.Ref{Site: ewx, Identity: k, Locator: []string{k}}, []string{scan.OverlayStormTracks}, &dst)
	if err != nil {
		t.Fatal(err)
	}
	vt := time.Date(2026, 12, 11, 20, 16, 44, 0, time.UTC)
	if len(sts) != 1 || sts[0].Name != scan.OverlayStormTracks || !sts[0].Drawn || *sts[0].Cells != 6 || time.Time(*sts[0].VolumeTime) != vt {
		t.Errorf("statuses = %+v", sts)
	}
	if dst.StormTracks == nil || len(dst.StormTracks.Cells) != 6 || !dst.StormTracks.VolumeTime.Equal(vt) {
		t.Fatalf("overlay = %+v", dst.StormTracks)
	}
	// O0 from the tabular block: 223/54, then forecasts 218/48 213/42 205/37 195/33.
	o0 := dst.StormTracks.Cells[0]
	if o0.ID != "O0" || len(o0.Past) != 9 || len(o0.Forecast) != 4 || o0.MaxDBZ != 46 {
		t.Fatalf("first cell = %s with %d past, %d forecast, %d dBZ", o0.ID, len(o0.Past), len(o0.Forecast), o0.MaxDBZ)
	}
	// The status reports what the renderer drew: it reads Shown after the render.
	dst.StormTracks.Shown = 4
	if sts[0].Shown == nil || *sts[0].Shown != 4 {
		t.Errorf("status shown = %v, want the renderer's 4", sts[0].Shown)
	}
	for k, want := range [][2]float64{{223, 54}, {218, 48}, {213, 42}, {205, 37}, {195, 33}} {
		pt := o0.Current
		if k > 0 {
			pt = o0.Forecast[k-1]
		}
		az, m := geo.Inverse(29.704, -98.029, pt[1], pt[0])
		deg := math.Mod(az*180/math.Pi+360, 360)
		if math.Abs(deg-want[0]) > 1 || math.Abs(m/1852-want[1]) > 1 {
			t.Errorf("O0 position %d at %.1f°/%.1f nmi, want %v/%v", k, deg, m/1852, want[0], want[1])
		}
	}
}

func TestStormTracksLoadRejectsGarbage(t *testing.T) {
	s, b := newTestSource()
	b.put("TLX_NST_x", []byte("garbage"))
	_, err := s.StormTracks().Load(t.Context(), scan.Ref{Site: tlx, Locator: []string{"TLX_NST_x"}}, []string{scan.OverlayStormTracks}, &scan.Overlays{})
	wantCode(t, err, scan.DecodeFailed)
}

// TestStormTracksLoadAVolumeWithNoCells: drawn, with zero cells.
func TestStormTracksLoadAVolumeWithNoCells(t *testing.T) {
	s, b := newTestSource()
	k := "ATX_NST_2026_12_12_03_49_33"
	b.put(k, fixture(t, "nst_atx_empty.nids"))
	var dst scan.Overlays
	sts, err := s.StormTracks().Load(t.Context(), scan.Ref{Locator: []string{k}}, []string{scan.OverlayStormTracks}, &dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(sts) != 1 || !sts[0].Drawn || *sts[0].Cells != 0 || dst.StormTracks == nil || len(dst.StormTracks.Cells) != 0 {
		t.Errorf("statuses %+v, overlay %+v", sts, dst.StormTracks)
	}
}

// TestStormTracksLoadDrawsWhatWasNamed: storm_tracks draws the forecast,
// storm_track_history the past track, both draw both; one status per name,
// in the order named (owner, issue #49, 2026-12-12).
func TestStormTracksLoadDrawsWhatWasNamed(t *testing.T) {
	k := "EWX_NST_2026_12_11_20_16_44"
	for _, c := range []struct {
		names             []string
		forecast, history bool
	}{
		{[]string{scan.OverlayStormTracks}, true, false},
		{[]string{scan.OverlayStormTrackHistory}, false, true},
		{[]string{scan.OverlayStormTrackHistory, scan.OverlayStormTracks}, true, true},
	} {
		s, b := newTestSource()
		b.put(k, fixture(t, "nst_ewx.nids"))
		var dst scan.Overlays
		sts, err := s.StormTracks().Load(t.Context(), scan.Ref{Locator: []string{k}}, c.names, &dst)
		if err != nil {
			t.Fatal(err)
		}
		if st := dst.StormTracks; st.Forecast != c.forecast || st.History != c.history {
			t.Errorf("%v: forecast %v, history %v; want %v, %v", c.names, st.Forecast, st.History, c.forecast, c.history)
		}
		if len(sts) != len(c.names) {
			t.Fatalf("%v: %d statuses", c.names, len(sts))
		}
		for i, st := range sts {
			if st.Name != c.names[i] || !st.Drawn || *st.Cells != 6 {
				t.Errorf("%v: status %d = %+v", c.names, i, st)
			}
		}
	}
}
