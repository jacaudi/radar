package geojson

import (
	"slices"
	"strconv"

	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/scan"
)

// appendStormTracks writes st's cells as features after the isobands, in the
// same features array (owner, issue #49): per cell, its current position,
// then, when st.History is set, its past track and past positions (newest
// first), then, when st.Forecast is set, its forecast track and forecast
// positions. Every feature has layer storm_tracks, its
// storm_id and a kind; the points at known times also carry minutes from the
// volume (0, then 15, 30, ...), and the current point the cell's max_dbz
// (null when unknown). Under limit, auto and all write every cell (a client
// filters its own data), an explicit n the n strongest; st.Shown is set to
// how many were written. Coordinates are rounded to five decimals, as
// the isobands' are. more says features were written before. A nil st, or
// one with no cells, writes nothing. Storm IDs are a letter and a digit
// (nids.DecodeNST refuses anything else), so quoting needs no JSON escape.
func appendStormTracks(buf []byte, more bool, st *scan.StormTracks, limit scan.TrackLimit) []byte {
	if st == nil {
		return buf
	}
	cells := strongest(st.Cells, limit)
	st.Shown = len(cells)
	feature := func(geom, kind, id string, minutes int, maxDBZ *int, coords func([]byte) []byte) {
		if more {
			buf = append(buf, ',')
		}
		more = true
		buf = append(buf, `{"type":"Feature","geometry":{"type":"`...)
		buf = append(buf, geom...)
		buf = append(buf, `","coordinates":`...)
		buf = coords(buf)
		buf = append(buf, `},"properties":{"layer":"`...)
		buf = append(buf, scan.OverlayStormTracks...)
		buf = append(buf, `","storm_id":`...)
		buf = strconv.AppendQuote(buf, id)
		buf = append(buf, `,"kind":"`...)
		buf = append(buf, kind...)
		buf = append(buf, '"')
		if minutes >= 0 {
			buf = append(buf, `,"minutes":`...)
			buf = strconv.AppendInt(buf, int64(minutes), 10)
		}
		if maxDBZ != nil {
			buf = appendMaxDBZ(buf, *maxDBZ)
		}
		buf = append(buf, `}}`...)
	}
	point := func(p [2]float64) func([]byte) []byte {
		return func(b []byte) []byte { return appendPosition(b, p) }
	}
	line := func(from [2]float64, to [][2]float64) func([]byte) []byte {
		return func(b []byte) []byte {
			b = append(b, '[')
			b = appendPosition(b, from)
			for _, p := range to {
				b = append(b, ',')
				b = appendPosition(b, p)
			}
			return append(b, ']')
		}
	}
	const noMinutes = -1
	for _, c := range cells {
		feature("Point", "current", c.ID, 0, &c.MaxDBZ, point(c.Current))
		if st.History && len(c.Past) > 0 {
			feature("LineString", "past_track", c.ID, noMinutes, nil, line(c.Current, c.Past))
			for _, p := range c.Past {
				feature("Point", "past", c.ID, noMinutes, nil, point(p))
			}
		}
		if st.Forecast && len(c.Forecast) > 0 {
			feature("LineString", "forecast_track", c.ID, noMinutes, nil, line(c.Current, c.Forecast))
			for i, p := range c.Forecast {
				feature("Point", "forecast", c.ID, (i+1)*scan.ForecastStepMinutes, nil, point(p))
			}
		}
	}
	return buf
}

// strongest is the cells limit keeps in GeoJSON, in the product's order:
// every cell under auto and all, the n strongest under an explicit n.
func strongest(cells []scan.StormCell, limit scan.TrackLimit) []scan.StormCell {
	if limit.N == 0 || limit.N >= len(cells) {
		return cells
	}
	keep := render.StrongestFirst(cells)[:limit.N]
	slices.Sort(keep)
	out := make([]scan.StormCell, len(keep))
	for i, k := range keep {
		out[i] = cells[k]
	}
	return out
}

// appendMaxDBZ writes the max_dbz property, null when unknown (0).
func appendMaxDBZ(buf []byte, dbz int) []byte {
	buf = append(buf, `,"max_dbz":`...)
	if dbz <= 0 {
		return append(buf, "null"...)
	}
	return strconv.AppendInt(buf, int64(dbz), 10)
}

// appendPosition writes [lon,lat] rounded to five decimals.
func appendPosition(buf []byte, p [2]float64) []byte {
	buf = append(buf, '[')
	buf = appendCoord(buf, round5(p[0]))
	buf = append(buf, ',')
	buf = appendCoord(buf, round5(p[1]))
	return append(buf, ']')
}
