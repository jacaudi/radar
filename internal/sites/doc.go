// Package sites is the table of the 163 NEXRAD WSR-88D sites, embedded in
// the binary from sites.json in this directory. A site identifier is accepted
// in either form, the 3-char code ("TLX") or the 4-char ICAO ("KTLX"),
// case-insensitively: Lookup resolves one to its Site, IsValidSite checks
// one, and NormalizeSite canonicalizes one. NearestSite finds the site
// closest to a point. Package radarclient re-exports NearestSite, IsValidSite
// and NormalizeSite, so a client consumer imports only that package.
package sites
