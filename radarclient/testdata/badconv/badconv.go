// Package badconv must NOT compile. It is a subject of
// radarclient/vet_test.go's TestMixingOptionFamiliesIsACompileError, which
// drives go vet at this directory and asserts the failure message.
//
// It lives under testdata/ so that no wildcard build, test, vet or lint
// pattern picks it up. Do not "fix" it.
package badconv

import "github.com/jacaudi/radar/radarclient"

// A PNG-only option must not be convertible into a GeoJSON-only one. If the
// option types ever share an underlying type again, this compiles and the
// PNG/GeoJSON split can be defeated with one explicit conversion.
var _ = radarclient.GeoJSONOnlyOption(radarclient.WithRangeKM(230))
