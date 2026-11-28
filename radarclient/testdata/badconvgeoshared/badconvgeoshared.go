// Package badconvgeoshared must NOT compile. It is a subject of
// radarclient/vet_test.go's TestMixingOptionFamiliesIsACompileError, which
// drives go vet at this directory and asserts the failure message.
//
// It lives under testdata/ so that no wildcard build, test, vet or lint
// pattern picks it up. Do not "fix" it.
package badconvgeoshared

import "github.com/jacaudi/radar/radarclient"

// A GeoJSON-only option must not be convertible into a SharedOption. PNG
// accepts a SharedOption, so this conversion would carry min_dbz into a PNG
// request without ever naming PNGOnlyOption.
var _ = radarclient.SharedOption(radarclient.WithMinDBZ(20))
