package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestGenRejectsBadHash(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not the shapefile that was pinned"))
	}))
	t.Cleanup(srv.Close)

	other := sha256.Sum256([]byte("something else"))
	g := &generator{
		client:  srv.Client(),
		baseURL: srv.URL,
		outDir:  t.TempDir(),
		sources: []source{{
			path:   "10m_physical/ne_10m_land",
			shpSHA: hex.EncodeToString(other[:]),
			dbfSHA: hex.EncodeToString(other[:]),
		}},
	}
	var he *hashError
	if err := g.run(t.Context()); !errors.As(err, &he) {
		t.Fatalf("err = %v, want a hashError", err)
	}
	if he.name != "ne_10m_land.shp" || he.want != hex.EncodeToString(other[:]) {
		t.Errorf("hashError = %+v", he)
	}
}

func TestGenRejectsNon200(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	g := &generator{
		client:  srv.Client(),
		baseURL: srv.URL,
		outDir:  t.TempDir(),
		sources: []source{{path: "10m_physical/ne_10m_land"}},
	}
	var se *statusError
	if err := g.run(t.Context()); !errors.As(err, &se) || se.code != http.StatusNotFound {
		t.Fatalf("err = %v, want a 404 statusError", err)
	}
}

func le32(v int32) []byte { return binary.LittleEndian.AppendUint32(nil, uint32(v)) }

func lef(v float64) []byte { return binary.LittleEndian.AppendUint64(nil, math.Float64bits(v)) }

func be32(v int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }

// buildSHP assembles a shapefile of the given record contents.
func buildSHP(shapeType int32, contents ...[]byte) []byte {
	var body []byte
	for i, c := range contents {
		body = append(body, be32(i+1)...)
		body = append(body, be32(len(c)/2)...)
		body = append(body, c...)
	}
	h := make([]byte, 100)
	binary.BigEndian.PutUint32(h[0:], 9994)
	binary.BigEndian.PutUint32(h[24:], uint32((100+len(body))/2))
	binary.LittleEndian.PutUint32(h[28:], 1000)
	binary.LittleEndian.PutUint32(h[32:], uint32(shapeType))
	return append(h, body...)
}

func polyContent(shapeType int32, parts [][][2]float64) []byte {
	var pts [][2]float64
	var starts []int32
	for _, p := range parts {
		starts = append(starts, int32(len(pts)))
		pts = append(pts, p...)
	}
	c := le32(shapeType)
	for range 4 {
		c = append(c, lef(0)...)
	}
	c = append(c, le32(int32(len(parts)))...)
	c = append(c, le32(int32(len(pts)))...)
	for _, s := range starts {
		c = append(c, le32(s)...)
	}
	for _, p := range pts {
		c = append(c, lef(p[0])...)
		c = append(c, lef(p[1])...)
	}
	return c
}

// buildDBF assembles a dBase table with a NAME character field (width 12)
// and a RANK numeric field (width 4).
func buildDBF(rows [][2]string) []byte {
	const recLen = 1 + 12 + 4
	hdrLen := 32 + 2*32 + 1
	h := make([]byte, hdrLen)
	h[0] = 3
	binary.LittleEndian.PutUint32(h[4:], uint32(len(rows)))
	binary.LittleEndian.PutUint16(h[8:], uint16(hdrLen))
	binary.LittleEndian.PutUint16(h[10:], recLen)
	copy(h[32:], "NAME")
	h[32+11] = 'C'
	h[32+16] = 12
	copy(h[64:], "RANK")
	h[64+11] = 'N'
	h[64+16] = 4
	h[hdrLen-1] = 0x0d
	for _, r := range rows {
		h = append(h, ' ')
		h = append(h, []byte(r[0]+strings.Repeat(" ", 12-len(r[0])))...)
		h = append(h, []byte(strings.Repeat(" ", 4-len(r[1]))+r[1])...)
	}
	return h
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func TestShpReaderPolygonPolylinePoint(t *testing.T) {
	t.Run("polygon", func(t *testing.T) {
		ring := [][2]float64{{0, 0}, {0, 1}, {1, 1}, {1, 0}, {0, 0}}
		hole := [][2]float64{{.2, .2}, {.8, .2}, {.8, .8}, {.2, .8}, {.2, .2}}
		recs, err := readSHP(buildSHP(5, polyContent(5, [][][2]float64{ring, hole})))
		if err != nil || len(recs) != 1 {
			t.Fatalf("recs=%d err=%v", len(recs), err)
		}
		equal(t, recs[0].parts, [][][2]float64{ring, hole})
	})
	t.Run("polyline", func(t *testing.T) {
		a := [][2]float64{{-100, 40}, {-99, 41}}
		b := [][2]float64{{-98, 42}, {-97, 43}, {-96, 44}}
		recs, err := readSHP(buildSHP(3, polyContent(3, [][][2]float64{a, b})))
		if err != nil || len(recs) != 1 {
			t.Fatalf("recs=%d err=%v", len(recs), err)
		}
		equal(t, recs[0].parts, [][][2]float64{a, b})
	})
	t.Run("point", func(t *testing.T) {
		c := append(append(le32(1), lef(-122.33)...), lef(47.61)...)
		recs, err := readSHP(buildSHP(1, c))
		if err != nil || len(recs) != 1 {
			t.Fatalf("recs=%d err=%v", len(recs), err)
		}
		equal(t, recs[0].parts, [][][2]float64{{{-122.33, 47.61}}})
	})
	t.Run("null_shape_keeps_record_index", func(t *testing.T) {
		c := append(append(le32(1), lef(1)...), lef(2)...)
		recs, err := readSHP(buildSHP(1, le32(0), c))
		if err != nil || len(recs) != 2 {
			t.Fatalf("recs=%d err=%v", len(recs), err)
		}
		if len(recs[0].parts) != 0 {
			t.Errorf("null record has parts: %v", recs[0].parts)
		}
		equal(t, recs[1].parts, [][][2]float64{{{1, 2}}})
	})
	t.Run("hostile_counts_are_refused", func(t *testing.T) {
		c := polyContent(3, [][][2]float64{{{0, 0}, {1, 1}}})
		binary.LittleEndian.PutUint32(c[4+32+4:], math.MaxInt32) // numPoints
		if _, err := readSHP(buildSHP(3, c)); err == nil {
			t.Error("huge numPoints accepted")
		}

		c = polyContent(3, [][][2]float64{{{0, 0}, {1, 1}}})
		binary.LittleEndian.PutUint32(c[4+32:], 0xffffffff) // numParts
		if _, err := readSHP(buildSHP(3, c)); err == nil {
			t.Error("huge numParts accepted")
		}
	})
}

func TestDBFReader(t *testing.T) {
	d, err := readDBF(buildDBF([][2]string{{"Seattle", "1"}, {"Oklahoma Cty", "  7"}, {"", "x"}}))
	if err != nil {
		t.Fatal(err)
	}
	if d.len() != 3 {
		t.Fatalf("len = %d", d.len())
	}
	if s, ok := d.str(0, "name"); !ok || s != "Seattle" { // names match case-insensitively
		t.Errorf("str = %q, %v", s, ok)
	}
	if s, _ := d.str(1, "NAME"); s != "Oklahoma Cty" {
		t.Errorf("str = %q", s)
	}
	if n, ok := d.integer(1, "RANK"); !ok || n != 7 {
		t.Errorf("integer = %d, %v", n, ok)
	}
	if _, ok := d.integer(2, "RANK"); ok {
		t.Error("a non-numeric value must be reported, not guessed")
	}
	if _, ok := d.str(0, "MISSING"); ok {
		t.Error("missing field reported present")
	}
	if _, ok := d.str(99, "NAME"); ok {
		t.Error("out-of-range record reported present")
	}
	if _, err := readDBF([]byte{3, 0, 0, 0, 0xff, 0xff, 0xff, 0x7f, 0xff, 0xff, 1, 0}); err == nil {
		t.Error("a record count the file cannot hold was accepted")
	}
}

func TestClipLine(t *testing.T) {
	box := bbox{west: 0, east: 10, south: 0, north: 10}
	equal(t, clipLine([][2]float64{{-5, 5}, {5, 5}, {15, 5}, {15, 20}}, box),
		[][][2]float64{{{0, 5}, {5, 5}, {10, 5}}})

	equal(t, clipLine([][2]float64{{1, 1}, {2, 2}, {20, 20}, {5, 20}, {5, 5}, {6, 6}}, box),
		[][][2]float64{{{1, 1}, {2, 2}, {10, 10}}, {{5, 10}, {5, 5}, {6, 6}}}) // leaves and re-enters: two pieces

	if got := clipLine([][2]float64{{20, 1}, {30, 2}}, box); len(got) != 0 {
		t.Errorf("outside line kept: %v", got)
	}
}

func ringArea(r [][2]float64) float64 {
	var a float64
	for i := 1; i < len(r); i++ {
		a += r[i-1][0]*r[i][1] - r[i][0]*r[i-1][1]
	}
	return math.Abs(a) / 2
}

func TestClipRingClosedAndInside(t *testing.T) {
	box := bbox{west: 0, east: 10, south: 0, north: 10}
	got := clipRing([][2]float64{{5, 2}, {15, 2}, {15, 8}, {5, 8}, {5, 2}}, box) // straddles the east edge
	if len(got) < 4 || got[0] != got[len(got)-1] {
		t.Fatalf("ring not closed: %v", got)
	}
	for _, p := range got {
		if p[0] > 10 {
			t.Errorf("point outside the box: %v", p)
		}
	}
	if a := ringArea(got); math.Abs(a-30) > 1e-9 {
		t.Errorf("area = %v, want 30", a)
	}

	got = clipRing([][2]float64{{-5, -5}, {-5, 15}, {15, 15}, {15, -5}, {-5, -5}}, box) // contains the box
	if a := ringArea(got); math.Abs(a-100) > 1e-9 {
		t.Errorf("enclosing ring area = %v, want 100", a)
	}

	if got := clipRing([][2]float64{{20, 0}, {30, 0}, {30, 5}, {20, 0}}, box); len(got) != 0 {
		t.Errorf("outside ring kept: %v", got)
	}
}

func FuzzShpDbf(f *testing.F) {
	ring := [][2]float64{{0, 0}, {0, 1}, {1, 1}, {1, 0}, {0, 0}}
	f.Add(buildSHP(5, polyContent(5, [][][2]float64{ring})), buildDBF([][2]string{{"a", "1"}}))
	f.Fuzz(func(t *testing.T, shp, dbf []byte) {
		if recs, err := readSHP(shp); err == nil {
			var n int
			for _, r := range recs {
				for _, p := range r.parts {
					n += len(p)
				}
			}
			if n > len(shp)/16+1 {
				t.Fatalf("%d points from a %d-byte file", n, len(shp))
			}
		}
		if d, err := readDBF(dbf); err == nil {
			_, _ = d.str(0, "NAME")
			_, _ = d.integer(d.len()-1, "RANK")
		}
	})
}
