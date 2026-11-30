package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// A small stdlib reader for the two shapefile members Natural Earth ships:
// .shp (shape types 1 point, 3 polyline, 5 polygon) and .dbf (character and
// numeric fields). Every count and offset read from the file is checked against
// the bytes that remain, so what is allocated is bounded by the input size.

const (
	shpHeaderLen  = 100
	shpFileCode   = 9994
	shpVersion    = 1000
	shapeNull     = 0
	shapePoint    = 1
	shapePolyline = 3
	shapePolygon  = 5
)

// shpRecord is one shapefile record: the parts (rings or lines) of a polygon
// or polyline, or a single one-point part for a point. A null shape has no
// parts but still occupies its record index, which the .dbf rows follow.
type shpRecord struct {
	parts [][][2]float64
}

func readSHP(b []byte) ([]shpRecord, error) {
	if len(b) < shpHeaderLen {
		return nil, errors.New("shp: shorter than the 100-byte header")
	}
	if binary.BigEndian.Uint32(b) != shpFileCode {
		return nil, errors.New("shp: bad file code")
	}
	if binary.LittleEndian.Uint32(b[28:]) != shpVersion {
		return nil, errors.New("shp: unsupported version")
	}
	fileType := int32(binary.LittleEndian.Uint32(b[32:])) //nolint:gosec // reinterprets the stored int32
	if fileType != shapePoint && fileType != shapePolyline && fileType != shapePolygon {
		return nil, fmt.Errorf("shp: unsupported shape type %d", fileType)
	}
	end := uint64(binary.BigEndian.Uint32(b[24:])) * 2
	if end < shpHeaderLen || end > uint64(len(b)) {
		return nil, fmt.Errorf("shp: header length %d disagrees with the %d bytes present", end, len(b))
	}
	b = b[shpHeaderLen:end]

	var recs []shpRecord
	for len(b) > 0 {
		if len(b) < 8 {
			return nil, errors.New("shp: truncated record header")
		}
		n := uint64(binary.BigEndian.Uint32(b[4:])) * 2
		b = b[8:]
		if n > uint64(len(b)) {
			return nil, errors.New("shp: record content runs past the file")
		}
		rec, err := readShape(b[:n], fileType)
		if err != nil {
			return nil, fmt.Errorf("shp: record %d: %w", len(recs)+1, err)
		}
		recs = append(recs, rec)
		b = b[n:]
	}
	return recs, nil
}

func readShape(c []byte, fileType int32) (shpRecord, error) {
	if len(c) < 4 {
		return shpRecord{}, errors.New("content shorter than its shape type")
	}
	t := int32(binary.LittleEndian.Uint32(c)) //nolint:gosec // reinterprets the stored int32
	if t == shapeNull {
		return shpRecord{}, nil
	}
	if t != fileType {
		return shpRecord{}, fmt.Errorf("shape type %d in a type %d file", t, fileType)
	}
	if t == shapePoint {
		if len(c) < 20 {
			return shpRecord{}, errors.New("truncated point")
		}
		p, err := point(c[4:])
		return shpRecord{parts: [][][2]float64{{p}}}, err
	}

	const fixed = 4 + 32 + 4 + 4 // type, bbox, numParts, numPoints
	if len(c) < fixed {
		return shpRecord{}, errors.New("truncated header")
	}
	numParts := uint64(binary.LittleEndian.Uint32(c[36:]))
	numPoints := uint64(binary.LittleEndian.Uint32(c[40:]))
	if fixed+4*numParts+16*numPoints > uint64(len(c)) {
		return shpRecord{}, errors.New("part and point counts exceed the record")
	}
	starts := c[fixed : fixed+4*numParts]
	pts := c[fixed+4*numParts:]
	parts := make([][][2]float64, 0, numParts)
	for i := range numParts {
		lo := uint64(binary.LittleEndian.Uint32(starts[4*i:]))
		hi := numPoints
		if i+1 < numParts {
			hi = uint64(binary.LittleEndian.Uint32(starts[4*i+4:]))
		}
		if lo > hi || hi > numPoints {
			return shpRecord{}, errors.New("part indexes out of order or past the points")
		}
		if lo == hi {
			continue
		}
		part := make([][2]float64, 0, hi-lo)
		for j := lo; j < hi; j++ {
			p, err := point(pts[16*j:])
			if err != nil {
				return shpRecord{}, err
			}
			part = append(part, p)
		}
		parts = append(parts, part)
	}
	return shpRecord{parts: parts}, nil
}

// point reads x, y from the first 16 bytes of b (the caller has checked).
func point(b []byte) ([2]float64, error) {
	x := math.Float64frombits(binary.LittleEndian.Uint64(b))
	y := math.Float64frombits(binary.LittleEndian.Uint64(b[8:]))
	if math.IsNaN(x) || math.IsInf(x, 0) || math.IsNaN(y) || math.IsInf(y, 0) {
		return [2]float64{}, errors.New("non-finite coordinate")
	}
	return [2]float64{x, y}, nil
}

type dbfField struct {
	name        string
	off, length int
}

// dbf is the attribute table: fixed-width rows after the field descriptors.
type dbf struct {
	fields []dbfField
	rows   []byte
	recLen int
	n      int
}

func readDBF(b []byte) (*dbf, error) {
	if len(b) < 33 {
		return nil, errors.New("dbf: shorter than a header")
	}
	n := int(binary.LittleEndian.Uint32(b[4:]))
	hdrLen := int(binary.LittleEndian.Uint16(b[8:]))
	recLen := int(binary.LittleEndian.Uint16(b[10:]))
	if hdrLen < 33 || hdrLen > len(b) || recLen < 1 {
		return nil, errors.New("dbf: bad header or record length")
	}
	if n > (len(b)-hdrLen)/recLen {
		return nil, fmt.Errorf("dbf: %d records of %d bytes do not fit the file", n, recLen)
	}
	d := &dbf{rows: b[hdrLen : hdrLen+n*recLen], recLen: recLen, n: n}

	off := 1 // the deletion flag
	for p := 32; p+32 <= hdrLen; p += 32 {
		desc := [32]byte(b[p : p+32])
		if desc[0] == 0x0d {
			break
		}
		f := dbfField{name: cstring(desc[:11]), off: off, length: int(desc[16])}
		off += f.length
		if off > recLen {
			return nil, errors.New("dbf: fields are wider than the record")
		}
		d.fields = append(d.fields, f)
	}
	return d, nil
}

func cstring(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func (d *dbf) len() int { return d.n }

// str is the trimmed text of a field, matched case-insensitively.
func (d *dbf) str(i int, name string) (string, bool) {
	if i < 0 || i >= d.n {
		return "", false
	}
	for _, f := range d.fields {
		if strings.EqualFold(f.name, name) {
			rec := d.rows[i*d.recLen : (i+1)*d.recLen]
			return strings.Trim(strings.ToValidUTF8(string(rec[f.off:f.off+f.length]), "�"), " \x00"), true
		}
	}
	return "", false
}

// integer is a numeric field holding a whole number; ok is false for a missing
// field, a blank or non-numeric value, or a fraction.
func (d *dbf) integer(i int, name string) (int, bool) {
	s, ok := d.str(i, name)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f != math.Trunc(f) || math.Abs(f) > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}
