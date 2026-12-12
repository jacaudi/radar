package geojson

import "github.com/jacaudi/radar/internal/scan"

// appendOverlays writes the features of every overlay in opts.Overlays
// after the isobands, each overlay's from its own file; none set writes
// nothing. more says features were written before.
func appendOverlays(buf []byte, more bool, opts scan.RenderOptions) []byte {
	return appendStormTracks(buf, more, opts.Overlays.StormTracks, opts.TrackLimit)
}
