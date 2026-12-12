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
	for _, c := range []struct {
		st   OverlayStatus
		want string
	}{
		{StormTracksStatus(OverlayStormTracks, vt, 6), `"overlays":[{"name":"storm_tracks","drawn":true,"volume_time":"2026-12-11T20:13:40Z","cells":6}]`},
		{StormTracksStatus(OverlayStormTrackHistory, vt, 0), `"overlays":[{"name":"storm_track_history","drawn":true,"volume_time":"2026-12-11T20:13:40Z","cells":0}]`},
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
