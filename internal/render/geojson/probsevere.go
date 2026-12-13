package geojson

import (
	"math"
	"strconv"

	"github.com/jacaudi/radar/internal/scan"
)

// appendProbSevere writes ps's objects that meet the scan's extent bbox
// ([min lon, min lat, max lon, max lat], every gate with data within the
// range limit) as Polygon features after the
// isobands, in the same features array (issue #50): layer prob_severe, the
// object's id and its prob_severe, prob_hail, prob_wind and prob_tor in
// percent. Objects below threshold are left out; prob_min=auto's threshold
// is 0 here, so every object is written and a client filters its own data.
// It sets ps.InView to how many objects meet the extent and ps.Shown to how
// many were written. Coordinates are rounded to five decimals, as the
// isobands' are. A nil ps, or a nil bbox (a sweep without any data), writes
// nothing. IDs are letters, digits, _ or - (probsevere.Decode refuses
// anything else), so quoting needs no JSON escape.
func appendProbSevere(buf []byte, more bool, ps *scan.ProbSevere, threshold int, bbox []float64) []byte {
	if ps == nil {
		return buf
	}
	ps.InView, ps.Shown = 0, 0
	if len(bbox) != 4 {
		return buf
	}
	for i := range ps.Objects {
		o := &ps.Objects[i]
		if !meets(o.Ring, bbox) {
			continue
		}
		ps.InView++
		if o.Severe < threshold {
			continue
		}
		ps.Shown++
		if more {
			buf = append(buf, ',')
		}
		more = true
		buf = append(buf, `{"type":"Feature","geometry":{"type":"Polygon","coordinates":[[`...)
		for j, p := range o.Ring {
			if j > 0 {
				buf = append(buf, ',')
			}
			buf = appendPosition(buf, p)
		}
		buf = append(buf, `]]},"properties":{"layer":"`...)
		buf = append(buf, scan.OverlayProbSevere...)
		buf = append(buf, `","id":`...)
		buf = strconv.AppendQuote(buf, o.ID)
		for _, p := range []struct {
			name string
			v    int
		}{{"prob_severe", o.Severe}, {"prob_hail", o.Hail}, {"prob_wind", o.Wind}, {"prob_tor", o.Tor}} {
			buf = append(buf, `,"`...)
			buf = append(buf, p.name...)
			buf = append(buf, `":`...)
			buf = strconv.AppendInt(buf, int64(p.v), 10)
		}
		buf = append(buf, `}}`...)
	}
	return buf
}

// meets reports whether ring's lon/lat bounding box overlaps bbox.
func meets(ring [][2]float64, bbox []float64) bool {
	lo := [2]float64{math.Inf(1), math.Inf(1)}
	hi := [2]float64{math.Inf(-1), math.Inf(-1)}
	for _, p := range ring {
		lo = [2]float64{min(lo[0], p[0]), min(lo[1], p[1])}
		hi = [2]float64{max(hi[0], p[0]), max(hi[1], p[1])}
	}
	return lo[0] <= bbox[2] && hi[0] >= bbox[0] && lo[1] <= bbox[3] && hi[1] >= bbox[1]
}
