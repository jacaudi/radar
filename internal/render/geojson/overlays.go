package geojson

import "github.com/jacaudi/radar/internal/scan"

// appendOverlays writes the features of every overlay in opts.Overlays
// after the isobands, each overlay's from its own file; none set writes
// nothing. more says features were written before.
func appendOverlays(buf []byte, more bool, d *scan.DecodedScan, opts scan.RenderOptions) []byte {
	n := len(buf)
	buf = appendStormTracks(buf, more, opts.Overlays.StormTracks, opts.TrackLimit)
	if ps := opts.Overlays.ProbSevere; ps != nil {
		// The extent of every gate with data, before any floor: which
		// objects are written never depends on min_dbz or the clutter mask.
		buf = appendProbSevere(buf, more || len(buf) > n, ps, opts.ProbMin.GeoJSON(), validBBox(d, nil))
	}
	return buf
}
