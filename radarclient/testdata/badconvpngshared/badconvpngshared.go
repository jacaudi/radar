// Package badconvpngshared must NOT compile. It is a subject of
// radarclient/vet_test.go's TestMixingOptionFamiliesIsACompileError, which
// drives go vet at this directory and asserts the failure message.
//
// It lives under testdata/ so that no wildcard build, test, vet or lint
// pattern picks it up. Do not "fix" it.
package badconvpngshared

import "github.com/jacaudi/radar/radarclient"

// A PNG-only option must not be convertible into a SharedOption. GeoJSON
// accepts a SharedOption, so this conversion would carry range_km into a
// GeoJSON request without ever naming GeoJSONOnlyOption.
var _ = radarclient.SharedOption(radarclient.WithRangeKM(230))
