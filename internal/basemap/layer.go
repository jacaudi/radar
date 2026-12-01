package basemap

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// The layer file contract, shared by the generator (the writers below) and
// Load (the readers). A file is one gzip stream of:
//
//	magic "RBML" | version u32 | kind u8 | count u32 | body
//
// all little endian. Coordinates are int32 degrees × 1e7 (about 1 cm), so the
// bytes do not depend on float formatting. Bodies:
//
//	polygons: count × (nRings u32, nRings × ring)    ring = nPts u32, nPts × (lon, lat)
//	lines:    count × (nPts u32, nPts × (lon, lat))
//	places:   count × (nameLen u16, name, lon, lat, scaleRank u8)
const (
	layerMagic   = "RBML"
	layerVersion = 1

	kindPolygons = 1
	kindLines    = 2
	kindPlaces   = 3

	coordScale = 1e7
	maxDegrees = 214.0 // int32 / coordScale

	// maxLayerBytes bounds a decompressed layer: a crafted stream cannot
	// inflate past it. The real layers are a small fraction of this.
	maxLayerBytes = 256 << 20
)

// Layer file names under data/. The generator writes them and Load reads them.
const (
	LandFile        = "land.rbml"
	LakesFile       = "lakes.rbml"
	LakesNAFile     = "lakes_na.rbml"
	CountiesFile    = "counties.rbml"
	StatesFile      = "states.rbml"
	CoastlineFile   = "coastline.rbml"
	BordersFile     = "borders.rbml"
	InterstatesFile = "interstates.rbml"
	SecondaryFile   = "secondary.rbml"
	PlacesFile      = "places.rbml"
)

// EncodePolygons writes polys as a layer file to w. Rings are expected closed.
func EncodePolygons(w io.Writer, polys []Polygon) error {
	e := newEncoder(kindPolygons, len(polys))
	for _, p := range polys {
		e.count(len(p))
		for _, ring := range p {
			e.points(ring)
		}
	}
	return e.finish(w)
}

// EncodeLines writes lines as a layer file to w.
func EncodeLines(w io.Writer, lines []Line) error {
	e := newEncoder(kindLines, len(lines))
	for _, l := range lines {
		e.points(l)
	}
	return e.finish(w)
}

// EncodePlaces writes places as a layer file to w.
func EncodePlaces(w io.Writer, places []Place) error {
	e := newEncoder(kindPlaces, len(places))
	for _, p := range places {
		if len(p.Name) > math.MaxUint16 {
			return fmt.Errorf("basemap: place name of %d bytes", len(p.Name))
		}
		if p.ScaleRank < 0 || p.ScaleRank > math.MaxUint8 {
			return fmt.Errorf("basemap: scale rank %d out of range", p.ScaleRank)
		}
		e.buf = binary.LittleEndian.AppendUint16(e.buf, uint16(len(p.Name))) //nolint:gosec // bounded above
		e.buf = append(e.buf, p.Name...)
		e.coord(p.Lon)
		e.coord(p.Lat)
		e.buf = append(e.buf, byte(p.ScaleRank))
	}
	return e.finish(w)
}

type encoder struct {
	buf []byte
	err error
}

func newEncoder(kind byte, count int) *encoder {
	e := &encoder{buf: []byte(layerMagic)}
	e.u32(layerVersion)
	e.buf = append(e.buf, kind)
	e.count(count)
	return e
}

func (e *encoder) u32(v uint32) { e.buf = binary.LittleEndian.AppendUint32(e.buf, v) }

func (e *encoder) coord(v float64) {
	if math.Abs(v) > maxDegrees || math.IsNaN(v) {
		e.err = errors.Join(e.err, fmt.Errorf("basemap: coordinate %v out of range", v))
		return
	}
	e.u32(uint32(int32(math.Round(v * coordScale)))) //nolint:gosec // |v| <= maxDegrees fits int32
}

func (e *encoder) points(pts [][2]float64) {
	e.count(len(pts))
	for _, p := range pts {
		e.coord(p[0])
		e.coord(p[1])
	}
}

// finish gzips the buffer to w. The gzip header carries no name or mtime and
// the level is fixed, so the same layer always yields the same bytes.
func (e *encoder) finish(w io.Writer) error {
	if e.err != nil {
		return e.err
	}
	zw, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	if _, err := zw.Write(e.buf); err != nil {
		return err
	}
	return zw.Close()
}

// layerReader is a bounds-checked cursor over a decompressed layer body. A
// failed read sets err and every later read returns zero, so a decode loop
// checks err once per item.
type layerReader struct {
	b   []byte
	err error
}

func (r *layerReader) failf(format string, a ...any) {
	if r.err == nil {
		r.err = fmt.Errorf("basemap: "+format, a...)
	}
}

func (r *layerReader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b) {
		r.failf("truncated layer")
		return nil
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *layerReader) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

// count reads a u32 item count and refuses one the remaining bytes cannot
// hold at minItem bytes each, so an allocation is always bounded by the input.
func (r *layerReader) count(minItem int) int {
	n := r.u32()
	if r.err != nil {
		return 0
	}
	if int64(n)*int64(minItem) > int64(len(r.b)) {
		r.failf("count %d exceeds the layer size", n)
		return 0
	}
	return int(n)
}

func (r *layerReader) coord() float64 {
	return float64(int32(r.u32())) / coordScale //nolint:gosec // reinterprets the stored int32
}

func (r *layerReader) points() [][2]float64 {
	n := r.count(8)
	if r.err != nil {
		return nil
	}
	pts := make([][2]float64, n)
	for i := range pts {
		pts[i] = [2]float64{r.coord(), r.coord()}
	}
	return pts
}

// openLayer gunzips raw (bounded) and checks the header against kind.
func openLayer(raw []byte, kind byte) (*layerReader, error) {
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("basemap: %w", err)
	}
	body, err := io.ReadAll(io.LimitReader(zr, maxLayerBytes+1))
	if err != nil {
		return nil, fmt.Errorf("basemap: %w", err)
	}
	if len(body) > maxLayerBytes {
		return nil, errors.New("basemap: layer inflates past the size limit")
	}
	r := &layerReader{b: body}
	if string(r.take(len(layerMagic))) != layerMagic {
		return nil, errors.New("basemap: not a layer file")
	}
	if v := r.u32(); r.err == nil && v != layerVersion {
		return nil, fmt.Errorf("basemap: layer version %d, want %d", v, layerVersion)
	}
	k := r.take(1)
	if r.err != nil {
		return nil, r.err
	}
	if k[0] != kind {
		return nil, fmt.Errorf("basemap: layer kind %d, want %d", k[0], kind)
	}
	return r, nil
}

func decodePolygons(raw []byte) ([]Polygon, error) {
	r, err := openLayer(raw, kindPolygons)
	if err != nil {
		return nil, err
	}
	n := r.count(4)
	out := make([]Polygon, 0, n)
	for range n {
		rings := r.count(4)
		p := make(Polygon, 0, rings)
		for range rings {
			p = append(p, r.points())
		}
		if r.err != nil {
			return nil, r.err
		}
		out = append(out, p)
	}
	return out, r.done()
}

func decodeLines(raw []byte) ([]Line, error) {
	r, err := openLayer(raw, kindLines)
	if err != nil {
		return nil, err
	}
	n := r.count(4)
	out := make([]Line, 0, n)
	for range n {
		l := r.points()
		if r.err != nil {
			return nil, r.err
		}
		out = append(out, l)
	}
	return out, r.done()
}

func decodePlaces(raw []byte) ([]Place, error) {
	r, err := openLayer(raw, kindPlaces)
	if err != nil {
		return nil, err
	}
	n := r.count(11)
	out := make([]Place, 0, n)
	for range n {
		nl := r.take(2)
		if nl == nil {
			return nil, r.err
		}
		name := r.take(int(binary.LittleEndian.Uint16(nl)))
		lon, lat := r.coord(), r.coord()
		rank := r.take(1)
		if r.err != nil {
			return nil, r.err
		}
		out = append(out, Place{Name: string(name), Lon: lon, Lat: lat, ScaleRank: int(rank[0])})
	}
	return out, r.done()
}

// done reports a failed read, or bytes left over after the last item.
func (r *layerReader) done() error {
	if r.err == nil && len(r.b) != 0 {
		r.failf("%d trailing bytes", len(r.b))
	}
	return r.err
}

// count writes a collection length.
func (e *encoder) count(n int) {
	e.u32(uint32(n)) //nolint:gosec // a slice length; layers hold far fewer than 2^32 items
}
