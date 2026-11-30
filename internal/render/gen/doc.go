// Gen writes nwsref_table.go from the Python reference tables.
//
// nwsref.json is matplotlib's NWSRef lookup table as bytes (cmap(i, bytes=True),
// which truncates (lut*255) to uint8); nwsref_hex.json is matplotlib's to_hex
// of each float entry (which rounds each channel to the nearest 0-255). The
// PNG path uses the first, GeoJSON fills the second, and they differ on 186 of
// the 256 entries.
//
// Run by go generate from internal/render.
package main
