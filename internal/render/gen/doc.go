// Gen writes nwsref_table.go from testdata/reference/nwsref_hex.json:
// matplotlib's to_hex of each of the 256 float NWSRef entries, so channels are
// rounded to the nearest 0-255.
//
// Rounded is right for both renderers. The GeoJSON fill is to_hex itself. The
// PNG is drawn by pcolormesh with float facecolors, which Agg's draw_quad_mesh
// converts to 8 bits with uround(c*255). nwsref.json (cmap(i, bytes=True))
// truncates instead, differs on 186 of the 256 entries, and is kept only as a
// recorded artefact; nothing reads it.
//
// Run by go generate from internal/render.
package main
