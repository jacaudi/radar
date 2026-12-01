// Package png renders a decoded radar sweep as a PPI map image, replacing the
// Python service's matplotlib/cartopy/Py-ART path (design §6.7).
//
// The picture is drawn pixel by pixel: each pixel of the map is unprojected
// through the Lambert Conformal Conic view, located from the radar by the
// geodesic inverse and the beam model, and looked up in the sweep's ray and
// gate tables, so a gate is drawn at its true size and a partial sweep leaves
// the rest of the circle empty. Vector layers (land, lakes) and text use
// fogleman/gg; there is no antialiasing on the radar layer.
//
// A Renderer is safe for concurrent use: the embedded fonts are parsed once
// and shared, and every Render builds its own faces and images.
package png
