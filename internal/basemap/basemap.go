package basemap

import (
	"embed"
	"fmt"
	"sync"
)

//go:embed data/*
var dataFS embed.FS

// Polygon is one shapefile record: its rings as lon/lat points. Every ring is
// closed (the first point repeats as the last). Outer rings and holes share
// the slice, so fill with the even-odd rule.
type Polygon [][][2]float64

// Line is an open run of lon/lat points.
type Line [][2]float64

// Place is a populated place.
type Place struct {
	Name      string
	Lon, Lat  float64
	ScaleRank int // Natural Earth SCALERANK, lower is more prominent; 99 when missing
}

// Data is every embedded layer, decoded.
type Data struct {
	Land, Lakes, LakesNA                 []Polygon
	Counties, States, Coastline, Borders []Line
	Interstates, Secondary               []Line
	Places                               []Place
}

// Covered reports whether lon/lat lies inside the area the layers were
// clipped to: the Americas (lon −180…−50, lat 5…75) or Guam and the Marianas
// (lon 135…155, lat 5…25).
func Covered(lon, lat float64) bool {
	return (lon >= -180 && lon <= -50 && lat >= 5 && lat <= 75) ||
		(lon >= 135 && lon <= 155 && lat >= 5 && lat <= 25)
}

// load decodes the embedded layers once. sync.OnceValues caches the error too:
// the data is compile-time embedded, so a failure cannot heal.
//
//nolint:gochecknoglobals // memoizes the immutable embedded layers; a pure var expression (go-standards §5.4)
var load = sync.OnceValues(decodeAll)

// Load returns the embedded layers, decoding them on the first call. The
// result is shared; callers must not modify it.
func Load() (*Data, error) { return load() }

func decodeAll() (*Data, error) {
	var d Data
	for _, l := range []struct {
		file string
		dst  *[]Polygon
	}{{LandFile, &d.Land}, {LakesFile, &d.Lakes}, {LakesNAFile, &d.LakesNA}} {
		raw, err := dataFS.ReadFile("data/" + l.file)
		if err != nil {
			return nil, err
		}
		if *l.dst, err = decodePolygons(raw); err != nil {
			return nil, fmt.Errorf("%s: %w", l.file, err)
		}
	}
	for _, l := range []struct {
		file string
		dst  *[]Line
	}{
		{CountiesFile, &d.Counties}, {StatesFile, &d.States}, {CoastlineFile, &d.Coastline},
		{BordersFile, &d.Borders}, {InterstatesFile, &d.Interstates}, {SecondaryFile, &d.Secondary},
	} {
		raw, err := dataFS.ReadFile("data/" + l.file)
		if err != nil {
			return nil, err
		}
		if *l.dst, err = decodeLines(raw); err != nil {
			return nil, fmt.Errorf("%s: %w", l.file, err)
		}
	}
	raw, err := dataFS.ReadFile("data/" + PlacesFile)
	if err != nil {
		return nil, err
	}
	if d.Places, err = decodePlaces(raw); err != nil {
		return nil, fmt.Errorf("%s: %w", PlacesFile, err)
	}
	return &d, nil
}
