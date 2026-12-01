package geojson

import (
	"math"
	"slices"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/scan"
)

// position is the lon/lat of a point of the sweep at slant range rangeM,
// azimuth azDeg and elevation elDeg: the beam model's ground offsets, then
// the WGS84 geodesic from the radar along the azimuth for the offsets'
// distance. Longitude is wrapped to [-180, 180].
func position(d *scan.DecodedScan, rangeM, azDeg, elDeg float64) (lon, lat float64) {
	x, y := geo.AntennaToXY(rangeM, azDeg, elDeg)
	lat, lon = geo.Direct(d.RadarLat, d.RadarLon, azDeg*math.Pi/180, math.Hypot(x, y))
	return math.Remainder(lon, 360), lat
}

// round5 rounds to five decimal places, about a metre.
func round5(v float64) float64 { return math.Round(v*1e5) / 1e5 }

// vertexMapper places a vertex of the contouring grid, a fractional gate x and
// a fractional ray y of the decimated grid, on the map.
type vertexMapper struct {
	d     *scan.DecodedScan
	n     float64 // decimation stride
	nrDec float64 // rays of the decimated grid
	nr    int     // rays of the sweep
	wrap  bool    // the sweep is a full circle: ray nr-1 is next to ray 0
}

func newVertexMapper(d *scan.DecodedScan, decimate, nrDec int, wrap bool) vertexMapper {
	return vertexMapper{d: d, n: float64(decimate), nrDec: float64(nrDec), nr: d.NRays(), wrap: wrap}
}

// rayCoord converts a ray coordinate of the decimated grid into one of the
// sweep. The decimated grid keeps rays 0, n, 2n, ...; its last row is joined
// to row 0 through the seam, which is nr - (nrDec-1)*n rays wide (n only
// when n divides nr).
func (m vertexMapper) rayCoord(y float64) float64 {
	if m.wrap {
		y = math.Mod(y, m.nrDec)
		if y < 0 {
			y += m.nrDec
		}
	}
	last := m.nrDec - 1
	if y <= last {
		return min(y*m.n, float64(m.nr-1))
	}
	return last*m.n + (y-last)*(float64(m.nr)-last*m.n)
}

// lonLat is the unrounded position of the vertex (x, y): the azimuth is the
// shortest-arc interpolation between the two rays around y (the last and the
// first with wrap), the elevation is that of the nearest ray, and the range
// is linear between gate centres, which is linear in x.
func (m vertexMapper) lonLat(x, y float64) (lon, lat float64) {
	yo := m.rayCoord(y)
	i0 := min(max(int(math.Floor(yo)), 0), m.nr-1)
	f := yo - float64(i0)
	i1 := i0 + 1
	if i1 >= m.nr {
		if m.wrap {
			i1 = 0
		} else {
			i1, f = m.nr-1, 0
		}
	}
	az0, az1 := m.d.Azimuth[i0], m.d.Azimuth[i1]
	az := az0 + f*math.Remainder(az1-az0, 360)
	ie := int(math.Round(yo))
	if m.wrap {
		ie %= m.nr
	}
	ie = min(max(ie, 0), m.nr-1)
	el := m.d.ElevationDeg
	if len(m.d.Elevation) == m.nr {
		el = m.d.Elevation[ie]
	}
	return position(m.d, m.d.FirstGateM+x*m.n*m.d.GateSpacingM, az, el)
}

// ring places an index-space ring on the map as a closed GeoJSON ring in
// RFC 7946 winding. Gates run outwards along x and rays clockwise along y, so
// the map is a mirror image of the index plane: reversing the vertex order
// makes a counter-clockwise shell (and a clockwise hole) there. Vertices are
// rounded to five decimals, vertices that coincide after rounding are merged,
// and the ring is closed on its first vertex (a ring that winds the radar ends
// one turn on in index space, the same place on the map). nil when fewer than
// four positions remain, which is not a ring.
func (m vertexMapper) ring(r Ring) [][2]float64 {
	out := make([][2]float64, 0, len(r))
	for _, v := range slices.Backward(r) {
		lon, lat := m.lonLat(v[0], v[1])
		p := [2]float64{round5(lon), round5(lat)}
		if len(out) == 0 || out[len(out)-1] != p {
			out = append(out, p)
		}
	}
	for len(out) > 1 && out[len(out)-1] == out[0] {
		out = out[:len(out)-1]
	}
	if len(out) < 3 {
		return nil
	}
	return append(out, out[0])
}
