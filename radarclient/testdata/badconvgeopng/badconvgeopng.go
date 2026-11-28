// Package badconvgeopng must NOT compile. It is a subject of
// radarclient/vet_test.go's TestMixingOptionFamiliesIsACompileError, which
// drives go vet at this directory and asserts the failure message. It is the
// mirror of badconv.
//
// It lives under testdata/ so that no wildcard build, test, vet or lint
// pattern picks it up. Do not "fix" it.
package badconvgeopng

import "github.com/jacaudi/radar/radarclient"

// A GeoJSON-only option must not be convertible into a PNG-only one. If it
// were, min_dbz could be handed to PNG with one explicit conversion.
var _ = radarclient.PNGOnlyOption(radarclient.WithMinDBZ(20))
