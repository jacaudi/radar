package scan

import (
	"strings"
	"testing"
	"time"
)

// TestMetadataOverlaysOmittedWhenNoneRequested: a request without overlay=
// keeps today's header byte for byte (issue #49).
func TestMetadataOverlaysOmittedWhenNoneRequested(t *testing.T) {
	h, err := Metadata{ScanTime: Timestamp(when)}.Header()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h, "overlays") {
		t.Errorf("header %s names overlays", h)
	}
}

// TestMetadataOverlaysReportDrawnAndMissing: a drawn overlay reports its
// volume time and cell count, zero cells included; a missing one only that
// it was not drawn.
func TestMetadataOverlaysReportDrawnAndMissing(t *testing.T) {
	vt := time.Date(2026, 12, 11, 20, 13, 40, 0, time.UTC)
	shown, none := 4, 0
	for _, c := range []struct {
		st   OverlayStatus
		want string
	}{
		{StormTracksStatus(OverlayStormTracks, vt, 6, &shown), `"overlays":[{"name":"storm_tracks","drawn":true,"volume_time":"2026-12-11T20:13:40Z","cells":6,"shown":4}]`},
		{StormTracksStatus(OverlayStormTrackHistory, vt, 0, &none), `"overlays":[{"name":"storm_track_history","drawn":true,"volume_time":"2026-12-11T20:13:40Z","cells":0,"shown":0}]`},
		{OverlayStatus{Name: OverlayStormTracks}, `"overlays":[{"name":"storm_tracks","drawn":false}]`},
	} {
		h, err := Metadata{ScanTime: Timestamp(when), Overlays: []OverlayStatus{c.st}}.Header()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(h, ","+c.want+"}") {
			t.Errorf("header %s does not end with %s", h, c.want)
		}
	}
}

func TestParseTrackLimit(t *testing.T) {
	for _, c := range []struct {
		in  string
		out TrackLimit
		ok  bool
		key string
	}{
		{"auto", TrackLimit{}, true, ""},
		{"all", TrackLimit{All: true}, true, "all"},
		{"1", TrackLimit{N: 1}, true, "1"},
		{"50", TrackLimit{N: 50}, true, "50"},
		{"0", TrackLimit{}, false, ""}, {"51", TrackLimit{}, false, ""}, {"05", TrackLimit{}, false, ""},
		{"+5", TrackLimit{}, false, ""}, {"", TrackLimit{}, false, ""}, {"Auto", TrackLimit{}, false, ""},
		{" 5", TrackLimit{}, false, ""}, {"-1", TrackLimit{}, false, ""},
	} {
		got, ok := ParseTrackLimit(c.in)
		if got != c.out || ok != c.ok || got.Key() != c.key {
			t.Errorf("ParseTrackLimit(%q) = %+v, %v (key %q); want %+v, %v (key %q)", c.in, got, ok, got.Key(), c.out, c.ok, c.key)
		}
	}
}
