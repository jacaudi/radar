package geojson

import (
	"strconv"

	"github.com/jacaudi/radar/internal/scan"
)

// appendStormTracks writes st's cells as features after the isobands, in the
// same features array (owner, issue #49): per cell, its current position,
// then, when st.History is set, its past track and past positions (newest
// first), then, when st.Forecast is set, its forecast track and forecast
// positions. Every feature has layer storm_tracks, its
// storm_id and a kind; the points at known times also carry minutes from the
// volume (0, then 15, 30, ...). Coordinates are rounded to five decimals, as
// the isobands' are. more says features were written before. A nil st, or
// one with no cells, writes nothing. Storm IDs are a letter and a digit
// (nids.DecodeNST refuses anything else), so quoting needs no JSON escape.
func appendStormTracks(buf []byte, more bool, st *scan.StormTracks) []byte {
	if st == nil {
		return buf
	}
	feature := func(geom, kind, id string, minutes int, coords func([]byte) []byte) {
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
	for _, c := range st.Cells {
		feature("Point", "current", c.ID, 0, point(c.Current))
		if st.History && len(c.Past) > 0 {
			feature("LineString", "past_track", c.ID, noMinutes, line(c.Current, c.Past))
			for _, p := range c.Past {
				feature("Point", "past", c.ID, noMinutes, point(p))
			}
		}
		if st.Forecast && len(c.Forecast) > 0 {
			feature("LineString", "forecast_track", c.ID, noMinutes, line(c.Current, c.Forecast))
			for i, p := range c.Forecast {
				feature("Point", "forecast", c.ID, (i+1)*scan.ForecastStepMinutes, point(p))
			}
		}
	}
	return buf
}

// appendPosition writes [lon,lat] rounded to five decimals.
func appendPosition(buf []byte, p [2]float64) []byte {
	buf = append(buf, '[')
	buf = appendCoord(buf, round5(p[0]))
	buf = append(buf, ',')
	buf = appendCoord(buf, round5(p[1]))
	return append(buf, ']')
}
