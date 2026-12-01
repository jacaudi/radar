// Package radar is the table of the 163 NEXRAD WSR-88D sites, embedded in
// the binary. A site identifier is accepted in either form, the 3-char code
// ("TLX") or the 4-char ICAO ("KTLX"), case-insensitively: Lookup resolves
// one to its Site, IsValidSite checks one, and NormalizeSite canonicalizes
// one. NearestSite finds the site closest to a point. Package radarclient
// re-exports NearestSite, IsValidSite and NormalizeSite, so a client
// consumer imports only that package.
package radar

// The package sits at the repository root because sites.json does, and
// //go:embed cannot reach a parent directory, so a package in a subdirectory
// could not embed it. The file is at the root because the Python service
// (removed after v0.1.0) packaged it from there; only this package reads it
// now.
