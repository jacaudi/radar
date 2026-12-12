package geojson

import "github.com/jacaudi/radar/internal/scan"

// appendOverlays writes the features of every overlay in ov after the
// isobands, each overlay's from its own file; none set writes nothing. more
// says features were written before.
func appendOverlays(buf []byte, more bool, ov scan.Overlays) []byte {
	return appendStormTracks(buf, more, ov.StormTracks)
}
