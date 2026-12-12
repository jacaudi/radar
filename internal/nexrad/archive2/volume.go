package archive2

import "time"

// Volume is a decoded Level II volume or chunk set.
type Volume struct {
	// VCP is the volume coverage pattern number from Message 5 (0 if absent).
	VCP int
	// FixedAngles are the VCP's commanded cut elevations in degrees, indexed
	// by ElevationNumber-1 (nil if Message 5 is absent).
	FixedAngles []float64
	// Sweeps are the elevation cuts that have radials, by ascending
	// ElevationNumber.
	Sweeps []Sweep
	// Lat and Lon locate the radar, in degrees, from the first radial's
	// volume constants block.
	Lat, Lon float64
	// Start is the first radial's collection time, truncated to the second
	// as Py-ART's get_times does.
	Start time.Time
}

// Sweep is one elevation cut, its radials in file order.
type Sweep struct {
	// ElevationNumber is the cut's 1-based number in the VCP.
	ElevationNumber int
	Radials         []Radial
}

// Radial is one Message 31 radial. A moment the radial does not carry is nil.
type Radial struct {
	// Azimuth and Elevation are in degrees.
	Azimuth, Elevation float64
	Time               time.Time
	REF, VEL, RHO      *Moment
	ZDR                *Moment
}

// Moment is one moment's gates for a radial, already scaled to physical units.
type Moment struct {
	Gates        int
	FirstGateM   float64
	GateSpacingM float64
	// Values has Gates entries; NaN where the raw code is 0 (below
	// threshold) or 1 (range folded).
	Values []float32
}
