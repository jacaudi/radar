// Package basemap embeds the Natural Earth layers the PNG renderer draws
// (land, lakes, counties, states, coastline, borders, highways, populated
// places), clipped to the radar coverage boxes, and decodes them once.
//
// The layer files under data/ are produced by `go generate ./internal/basemap/`
// from pinned Natural Earth v5.1.2 shapefiles; see the gen subpackage.
package basemap
