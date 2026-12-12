package scan

import "time"

// OverlayStormTracks is the overlay parameter's name for the storm-track
// overlay: Level III NST, product 58 (issue #49).
const OverlayStormTracks = "storm_tracks"

// Overlays is what is drawn over the radar besides the basemap: one member
// per overlay, nil when that overlay is not drawn. The pipeline fills it, as
// it fills RenderOptions.Floors; a request names overlays, never their data.
type Overlays struct {
	StormTracks *StormTracks
}

// StormTracks is the SCIT storm-cell tracks of one volume.
type StormTracks struct {
	VolumeTime time.Time // the volume scan the tracks were computed for, UTC
	Cells      []StormCell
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

// StormTracksStatus is the status of a drawn storm-track overlay: the volume
// its tracks are from and how many cells it has, zero included.
func StormTracksStatus(volume time.Time, cells int) OverlayStatus {
	vt := Timestamp(volume)
	return OverlayStatus{Name: OverlayStormTracks, Drawn: true, VolumeTime: &vt, Cells: &cells}
}
