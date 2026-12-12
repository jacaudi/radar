package scan

import (
	"strconv"
	"time"
)

// The overlay parameter's names for the storm tracks of Level III NST,
// product 58 (issue #49). Both draw each cell's current position and ID;
// OverlayStormTracks adds the forecast track, OverlayStormTrackHistory the
// past track (owner, 2026-12-12).
const (
	OverlayStormTracks       = "storm_tracks"
	OverlayStormTrackHistory = "storm_track_history"
)

// Overlays is what is drawn over the radar besides the basemap: one member
// per overlay, nil when that overlay is not drawn. The pipeline fills it, as
// it fills RenderOptions.Floors; a request names overlays, never their data.
type Overlays struct {
	StormTracks *StormTracks
}

// StormTracks is the SCIT storm-cell tracks of one volume, and which of them
// to draw: every cell's current position always, its forecast track when
// Forecast is set, its past track when History is.
type StormTracks struct {
	VolumeTime time.Time // the volume scan the tracks were computed for, UTC
	Cells      []StormCell
	Forecast   bool
	History    bool
	// Shown is how many cells the renderer drew, set by the renderer under
	// RenderOptions.TrackLimit. The statuses StormTracksStatus made point at
	// it until the render is done; the pipeline then copies the value out.
	Shown int
}

// StormCell is one storm cell's track. Positions are [lon, lat] degrees. Past
// is newest first. Forecast holds the 15, 30, 45 and 60 minute positions in
// order, as many as the radar forecast: a step it could not forecast is
// absent, so there may be fewer than four. A NEW cell has neither.
type StormCell struct {
	ID string
	// MaxDBZ is the cell's maximum reflectivity, dBZ; 0 when unknown. It
	// ranks cells for RenderOptions.TrackLimit.
	MaxDBZ   int
	Current  [2]float64
	Past     [][2]float64
	Forecast [][2]float64
}

// ForecastStepMinutes is the time between forecast positions.
const ForecastStepMinutes = 15

// OverlayStatus is one requested overlay in the metadata: whether it was
// drawn and, when it was, what it drew. The fields after Drawn belong to the
// overlays that set them.
type OverlayStatus struct {
	Name       string     `json:"name"`
	Drawn      bool       `json:"drawn"`
	VolumeTime *Timestamp `json:"volume_time,omitempty"`
	Cells      *int       `json:"cells,omitempty"`
	Shown      *int       `json:"shown,omitempty"`
}

// StormTracksStatus is the status of the drawn storm-track overlay name: the
// volume its tracks are from, how many cells it has and how many were drawn
// (zero included). shown is StormTracks.Shown, read once the render is done.
func StormTracksStatus(name string, volume time.Time, cells int, shown *int) OverlayStatus {
	vt := Timestamp(volume)
	return OverlayStatus{Name: name, Drawn: true, VolumeTime: &vt, Cells: &cells, Shown: shown}
}

// TrackLimit is how many storm cells a storm-track overlay draws: the zero
// value is auto (the strongest few, spaced apart on a PNG; every cell in
// GeoJSON), All every cell, N the N strongest (owner, issue #49). At most one
// of All and N is set; ParseTrackLimit never builds both.
type TrackLimit struct {
	All bool
	N   int
}

// MaxTrackLimit is the largest N a request may ask for.
const MaxTrackLimit = 50

// ParseTrackLimit parses the track_limit parameter: auto, all, or a whole
// number from 1 to MaxTrackLimit in its canonical form.
func ParseTrackLimit(s string) (TrackLimit, bool) {
	switch s {
	case "auto":
		return TrackLimit{}, true
	case "all":
		return TrackLimit{All: true}, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > MaxTrackLimit || strconv.Itoa(n) != s {
		return TrackLimit{}, false
	}
	return TrackLimit{N: n}, true
}

// Key is the limit's cache-key form: empty for auto, the default, so a
// request that leaves it out keeps its key.
func (l TrackLimit) Key() string {
	switch {
	case l.All:
		return "all"
	case l.N > 0:
		return strconv.Itoa(l.N)
	}
	return ""
}
