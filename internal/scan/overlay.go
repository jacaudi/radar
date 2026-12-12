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

// OverlayProbSevere is the overlay parameter's name for the NOAA/CIMSS
// ProbSevere storm objects of the MRMS feed (issue #50).
const OverlayProbSevere = "prob_severe"

// Overlays is what is drawn over the radar besides the basemap: one member
// per overlay, nil when that overlay is not drawn. The pipeline fills it, as
// it fills RenderOptions.Floors; a request names overlays, never their data.
type Overlays struct {
	StormTracks *StormTracks
	ProbSevere  *ProbSevere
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
	ValidTime  *Timestamp `json:"valid_time,omitempty"`
	Product    *string    `json:"product,omitempty"`
	Objects    *int       `json:"objects,omitempty"`
	Shown      *int       `json:"shown,omitempty"`
}

// ProbSevere is one ProbSevere file's storm objects (issue #50). Objects may
// be shared between renders: a renderer reads them and writes only InView
// and Shown.
type ProbSevere struct {
	ValidTime time.Time // the file's MRMS time, UTC
	Product   string    // the file's product version, such as "ProbSevere 3.0"
	Objects   []ProbSevereObject
	// InView is how many objects meet the render's view: the PNG's map, or
	// the GeoJSON's data extent. Shown is how many of them were drawn under
	// RenderOptions.ProbMin. The renderer sets both; the statuses
	// ProbSevereStatus made point at them until the render is done.
	InView, Shown int
}

// ProbSevereObject is one storm object: its outline, a closed ring of
// [lon, lat] degrees, and its four probabilities, in percent, of the next
// hour: any severe hazard, severe hail, severe wind and a tornado.
type ProbSevereObject struct {
	ID                      string
	Ring                    [][2]float64
	Severe, Hail, Wind, Tor int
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

// ProbSevereStatus is the status of the drawn ProbSevere overlay: its file's
// valid time and product version, how many objects met the view and how
// many were drawn. objects and shown are ProbSevere.InView and
// ProbSevere.Shown, read once the render is done.
func ProbSevereStatus(name string, valid time.Time, product string, objects, shown *int) OverlayStatus {
	vt := Timestamp(valid)
	return OverlayStatus{Name: name, Drawn: true, ValidTime: &vt, Product: &product, Objects: objects, Shown: shown}
}

// AutoProbMin is prob_min=auto's threshold on a PNG, in percent: an object
// whose ProbSevere is lower is not drawn (owner, issue #50, 2026-12-12).
const AutoProbMin = 30

// ProbMin is the lowest ProbSevere, in percent, an object needs to be drawn.
// The zero value is auto: AutoProbMin on a PNG, every object in GeoJSON,
// whose clients filter their own data. Set is an explicit N, 0 to 100, for
// both formats.
type ProbMin struct {
	Set bool
	N   int
}

// ParseProbMin parses the prob_min parameter: auto, or a whole number from 0
// to 100 in its canonical form.
func ParseProbMin(s string) (ProbMin, bool) {
	if s == "auto" {
		return ProbMin{}, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 100 || strconv.Itoa(n) != s {
		return ProbMin{}, false
	}
	return ProbMin{Set: true, N: n}, true
}

// Key is the threshold's cache-key form: empty for auto, the default, so a
// request that leaves it out keeps its key.
func (m ProbMin) Key() string {
	if !m.Set {
		return ""
	}
	return strconv.Itoa(m.N)
}

// PNG is the threshold a PNG draws objects at.
func (m ProbMin) PNG() int {
	if !m.Set {
		return AutoProbMin
	}
	return m.N
}

// GeoJSON is the threshold GeoJSON writes objects at.
func (m ProbMin) GeoJSON() int { return m.N }
