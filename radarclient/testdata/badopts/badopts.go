// Package badopts must NOT compile. It is the subject of
// radarclient/vet_test.go's TestPNGOptionOnGeoJSONIsACompileError, which drives
// go vet at this directory and asserts the failure message.
//
// It lives under testdata/ so that no wildcard build, test, vet or lint
// pattern picks it up. Do not "fix" it.
package badopts

import (
	"context"

	"github.com/jacaudi/radar/radarclient"
)

func mustNotCompile(c *radarclient.Client) {
	// WithRangeKM returns a PNGOnlyOption. GeoJSON takes GeoJSONOption. The compiler
	// must reject this:
	//   cannot use radarclient.WithRangeKM(230) (value of struct type
	//   radarclient.PNGOnlyOption) as radarclient.GeoJSONOption value in
	//   argument to c.GeoJSON: radarclient.PNGOnlyOption does not implement
	//   radarclient.GeoJSONOption (missing method applyGeoJSON)
	_, _ = c.GeoJSON(context.Background(), "TLX", radarclient.WithRangeKM(230))
}
