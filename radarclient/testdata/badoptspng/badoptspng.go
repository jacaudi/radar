// Package badoptspng must NOT compile. It is a subject of
// radarclient/vet_test.go's TestMixingOptionFamiliesIsACompileError, which
// drives go vet at this directory and asserts the failure message. It is the
// mirror of badopts.
//
// It lives under testdata/ so that no wildcard build, test, vet or lint
// pattern picks it up. Do not "fix" it.
package badoptspng

import (
	"context"

	"github.com/jacaudi/radar/radarclient"
)

func mustNotCompile(c *radarclient.Client) {
	// WithMinDBZ returns a GeoJSONOnlyOption. PNG takes PNGOption. The
	// service answers min_dbz on a PNG request with 400 unsupported; the
	// compiler must reject it first (missing method applyPNG).
	_, _ = c.PNG(context.Background(), "TLX", radarclient.WithMinDBZ(20))
}
