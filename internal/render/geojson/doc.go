// Package geojson renders a decoded radar sweep as a GeoJSON FeatureCollection
// of reflectivity isobands, replacing the Python service's
// matplotlib/geojsoncontour path (design §6.8).
//
// The contouring (Isobands) works in polar index space, x = gate index and
// y = ray index, on the sweep's own grid: a cell is the quad between two
// neighbouring rays and two neighbouring gates, edge crossings are linear
// between corner values, and a saddle is resolved by the mean of the four
// corners. Cells with a missing or excluded corner are skipped, so nothing is
// drawn where the sweep has no data.
package geojson
