// Radar serves NEXRAD radar scans as PNG and GeoJSON over HTTP. With no
// command it serves; healthcheck and version back the image's probe and
// release metadata. Two developer tools ship in the same binary: perf pins
// scans, times the cache-miss stages and gates benchmark regressions, and
// frames builds the viewer's GeoJSON frame set.
package main
