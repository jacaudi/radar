// Package geojson renders a decoded radar sweep as a GeoJSON FeatureCollection
// of reflectivity isobands, replacing the Python service's
// matplotlib/geojsoncontour path (design §6.8).
//
// The contouring (Isobands) works in polar index space, x = gate index and
// y = ray index, on the sweep's own grid: a cell is the quad between two
// neighbouring rays and two neighbouring gates, edge crossings are linear
// between corner values, and a saddle is resolved by the mean of the four
// corners. A gate with no data (NaN or excluded) is masked as contourpy does
// with corner_mask=True: a cell with exactly one such corner is contoured as
// the triangle of the other three, a cell with two or more is skipped, so
// nothing is drawn across a gap wider than one gate.
package geojson
