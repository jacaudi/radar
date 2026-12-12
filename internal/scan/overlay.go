package scan

import "time"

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
}

// StormCell is one storm cell's track. Positions are [lon, lat] degrees. Past
// is newest first. Forecast holds the 15, 30, 45 and 60 minute positions in
// order, as many as the radar forecast: a step it could not forecast is
// absent, so there may be fewer than four. A NEW cell has neither.
type StormCell struct {
	ID       string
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
}

// StormTracksStatus is the status of the drawn storm-track overlay name: the
// volume its tracks are from and how many cells it has, zero included.
func StormTracksStatus(name string, volume time.Time, cells int) OverlayStatus {
	vt := Timestamp(volume)
	return OverlayStatus{Name: name, Drawn: true, VolumeTime: &vt, Cells: &cells}
}
