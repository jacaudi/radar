package nids

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// azRan is a position as the NST text blocks print it: whole degrees and
// whole nautical miles from the radar.
type azRan struct{ az, nmi float64 }

// tabularRows reads block 3 of an NST product (ICD 2620001AD §3.3.1.4, a
// paired product with its own header and PDB, then pages of (count, chars)
// lines, each page ending with -1) and returns, per storm ID, the current
// position then the forecast positions of its STORM POSITION/FORECAST row.
// It is the test's independent reading of what the RPG says, to check the
// symbology decode against.
func tabularRows(t *testing.T, raw []byte) map[string][]azRan {
	t.Helper()
	msg := raw[msgStart(raw):]
	pdb := msg[msgHeaderLen:headersLen]
	off := int(binary.BigEndian.Uint32(pdb[2*(59-10):])) * 2 // halfwords 59-60
	b := msg[off:]
	q := 8 + headersLen // block header, then the paired product's headers
	pages := i16(b[q+2:])
	q += 4
	row := regexp.MustCompile(`^\s+([A-Z]\d)\s+(\d+/\s*\d+)\s+(?:NEW|\d+/\s*\d+)\s+(.*)$`)
	pair := regexp.MustCompile(`(\d+)/\s*(\d+)`)
	errCol := regexp.MustCompile(`\d+\.\d+/\s*\d+\.\d+\s*$`)
	out := map[string][]azRan{}
	for range pages {
		for {
			n := i16(b[q:])
			q += 2
			if n == -1 {
				break
			}
			line := string(b[q : q+n])
			q += n
			m := row.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			var pts []azRan
			// The current position, then up to four forecasts; the closing
			// ERROR FCST/MEAN column (x.x/ y.y) is not a position.
			for _, f := range pair.FindAllStringSubmatch(m[2]+" "+errCol.ReplaceAllString(m[3], ""), -1) {
				a, _ := strconv.Atoi(f[1])
				r, _ := strconv.Atoi(f[2])
				pts = append(pts, azRan{float64(a), float64(r)})
			}
			out[m[1]] = pts
		}
	}
	return out
}

// toAzRan converts an I,J position (km/4, I east, J north) to degrees and
// nautical miles.
func toAzRan(p NSTPoint) azRan {
	x, y := float64(p.I)/4, float64(p.J)/4
	return azRan{math.Mod(math.Atan2(x, y)*180/math.Pi+360, 360), math.Hypot(x, y) / 1.852}
}

func decodeNST(t *testing.T, name string) *NST {
	t.Helper()
	p, err := DecodeNST(t.Context(), readFixture(t, name))
	if err != nil {
		t.Fatalf("DecodeNST(%s): %v", name, err)
	}
	return p
}

// TestDecodeNSTMatchesTabularAzRan is the acceptance check of issue #49:
// every current and forecast position decoded from the symbology agrees with
// the tabular block's AZ/RAN within its rounding, ±1° and ±1 nmi.
func TestDecodeNSTMatchesTabularAzRan(t *testing.T) {
	for _, c := range []struct {
		fixture        string
		cells, tabular int
		notInTabular   []string
		volume         time.Time
		lat, lon       float64
	}{
		{"nst_ewx.nids", 6, 6, nil, time.Date(2026, 12, 11, 20, 16, 44, 0, time.UTC), 29.704, -98.029},
		// Block 3 leaves out two of the 36 cells; the symbology has them all.
		{"nst_lsx.nids", 36, 34, []string{"K3", "V1"}, time.Date(2025, 5, 16, 19, 49, 43, 0, time.UTC), 38.699, -90.683},
	} {
		t.Run(c.fixture, func(t *testing.T) {
			p := decodeNST(t, c.fixture)
			if len(p.Cells) != c.cells {
				t.Fatalf("decoded %d cells, want %d", len(p.Cells), c.cells)
			}
			if !p.VolumeTime.Equal(c.volume) || p.Lat != c.lat || p.Lon != c.lon {
				t.Errorf("volume %v at %v,%v; want %v at %v,%v", p.VolumeTime, p.Lat, p.Lon, c.volume, c.lat, c.lon)
			}
			tab := tabularRows(t, readFixture(t, c.fixture))
			if len(tab) != c.tabular {
				t.Fatalf("tabular block has %d rows, want %d", len(tab), c.tabular)
			}
			compared := 0
			for _, cell := range p.Cells {
				want, ok := tab[cell.ID]
				if !ok {
					continue
				}
				got := append([]NSTPoint{cell.Current}, cell.Forecast...)
				if len(got) != len(want) {
					t.Errorf("%s: %d positions decoded, tabular has %d", cell.ID, len(got), len(want))
					continue
				}
				for k := range got {
					g := toAzRan(got[k])
					daz := math.Abs(math.Mod(g.az-want[k].az+540, 360) - 180)
					if daz > 1 || math.Abs(g.nmi-want[k].nmi) > 1 {
						t.Errorf("%s position %d: %.1f°/%.1f nmi, tabular %v°/%v nmi", cell.ID, k, g.az, g.nmi, want[k].az, want[k].nmi)
					}
				}
				compared++
			}
			if compared != c.tabular {
				t.Errorf("compared %d cells, want %d", compared, c.tabular)
			}
			for _, id := range c.notInTabular {
				if !hasCell(p, id) {
					t.Errorf("cell %s, absent from block 3, is missing from the decode", id)
				}
			}
		})
	}
}

func hasCell(p *NST, id string) bool {
	for _, c := range p.Cells {
		if c.ID == id {
			return true
		}
	}
	return false
}

func cellByID(t *testing.T, p *NST, id string) NSTCell {
	t.Helper()
	for _, c := range p.Cells {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no cell %s", id)
	return NSTCell{}
}

// TestDecodeNSTTrackLengths: past tracks of 0-10 positions, newest first,
// and forecasts of 0-4, absent steps left out.
func TestDecodeNSTTrackLengths(t *testing.T) {
	ewx, lsx := decodeNST(t, "nst_ewx.nids"), decodeNST(t, "nst_lsx.nids")
	for _, c := range []struct {
		p              *NST
		id             string
		past, forecast int
	}{
		{ewx, "O0", 9, 4},
		{ewx, "W0", 9, 2},
		{ewx, "D1", 1, 2},
		{ewx, "E1", 0, 0}, // NEW
		{lsx, "E3", 2, 0}, // a past track and no forecast
		{lsx, "L3", 0, 0}, // NEW
		{lsx, "Z2", 3, 1},
	} {
		cell := cellByID(t, c.p, c.id)
		if len(cell.Past) != c.past || len(cell.Forecast) != c.forecast {
			t.Errorf("%s: %d past, %d forecast; want %d, %d", c.id, len(cell.Past), len(cell.Forecast), c.past, c.forecast)
		}
	}
	// Newest first: E3's past positions read 102°/40 then 108°/37 nmi.
	e3 := cellByID(t, lsx, "E3")
	for k, want := range []azRan{{102, 40}, {108, 37}} {
		if g := toAzRan(e3.Past[k]); math.Round(g.az) != want.az || math.Round(g.nmi) != want.nmi {
			t.Errorf("E3 past %d = %.1f/%.1f, want %v/%v", k, g.az, g.nmi, want.az, want.nmi)
		}
	}
}

func requireNSTFailed(t *testing.T, raw []byte) {
	t.Helper()
	_, err := DecodeNST(t.Context(), raw)
	requireDecodeFailed(t, err)
}

func TestDecodeNSTRejectsOtherProducts(t *testing.T) {
	requireNSTFailed(t, readFixture(t, "smoke_l3.nids"))
	if _, err := Decode(t.Context(), readFixture(t, "nst_ewx.nids")); err == nil {
		t.Error("the N0B/N0Q decoder accepted an NST product")
	}
}

func TestDecodeNSTTruncated(t *testing.T) {
	raw := readFixture(t, "nst_lsx.nids")
	for _, n := range []int{0, 1, 29, 30, 60, 147, 148, 149, 160, 200, 1000, len(raw) / 2, len(raw) - 1} {
		requireNSTFailed(t, raw[:n])
	}
}

// TestDecodeNSTCutSymbology shortens the symbology block's own length so it
// ends inside a packet: the packet runs past the block and is refused.
func TestDecodeNSTCutSymbology(t *testing.T) {
	raw := readFixture(t, "nst_ewx.nids")
	sym := msgStart(raw) + headersLen
	for _, blen := range []uint32{0, 9, 10, 15, 16, 21, 33, 501} {
		c := bytes.Clone(raw)
		binary.BigEndian.PutUint32(c[sym+4:], blen)
		requireNSTFailed(t, c)
	}
}

func TestDecodeNSTContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := DecodeNST(ctx, readFixture(t, "nst_lsx.nids")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestDecodeNSTHostileBytes flips every byte of the headers and the first
// packets; the decoder must return, never panic.
func TestDecodeNSTHostileBytes(t *testing.T) {
	raw := readFixture(t, "nst_ewx.nids")
	for i := range min(len(raw), 600) {
		c := bytes.Clone(raw)
		c[i] ^= 0xFF
		_, _ = DecodeNST(t.Context(), c)
	}
}

// validStormID is what a decoded storm ID may be.
var validStormID = regexp.MustCompile(`^[0-9A-Z]{2}$`)

// cellsIfAny is p's cells, none for a nil p.
func (p *NST) cellsIfAny() []NSTCell {
	if p == nil {
		return nil
	}
	return p.Cells
}

func FuzzDecodeNST(f *testing.F) {
	f.Add(readFixture(f, "nst_ewx.nids"))
	f.Add(readFixture(f, "nst_lsx.nids"))
	f.Add(readFixture(f, "nst_lsx.nids")[:3000])
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := DecodeNST(t.Context(), b)
		if err == nil && p == nil {
			t.Fatal("nil product without an error")
		}
		for _, c := range p.cellsIfAny() {
			if !validStormID.MatchString(c.ID) {
				t.Fatalf("decoded storm ID %q", c.ID)
			}
		}
	})
}

// TestDecodeNSTWithNoCells: a volume without storm cells has no symbology
// block at all (its offset is 0, ATX 2026-12-12 03:49:33); that is an NST of
// no cells, not a malformed one.
func TestDecodeNSTWithNoCells(t *testing.T) {
	p := decodeNST(t, "nst_atx_empty.nids")
	if len(p.Cells) != 0 || !p.VolumeTime.Equal(time.Date(2026, 12, 12, 3, 49, 33, 0, time.UTC)) {
		t.Errorf("decoded %d cells at %v", len(p.Cells), p.VolumeTime)
	}
}

// TestDecodeNSTRejectsBadStormIDs: a storm ID is a letter and a digit; any
// other byte is malformed input, never text a renderer has to escape.
func TestDecodeNSTRejectsBadStormIDs(t *testing.T) {
	raw := readFixture(t, "nst_ewx.nids")
	// The first packet 15 holding one ID: code 15, length 6.
	at := bytes.Index(raw[msgStart(raw)+headersLen:], []byte{0, 15, 0, 6})
	if at < 0 {
		t.Fatal("no storm ID packet in the fixture")
	}
	id := msgStart(raw) + headersLen + at + pktHeaderLen + 4
	if got := string(raw[id : id+2]); got != "O0" {
		t.Fatalf("first storm ID = %q, want O0", got)
	}
	for _, bad := range []string{"\xff0", "O\x01", "o0", "O ", "\"0", "\\0"} {
		c := bytes.Clone(raw)
		copy(c[id:], bad)
		requireNSTFailed(t, c)
	}
}

// TestDecodeNSTReadsMaxDBZ: each cell's maximum reflectivity comes from the
// DBZM HGT line of block 2 (graphic alphanumeric), which lists every cell,
// the two block 3 leaves out included.
func TestDecodeNSTReadsMaxDBZ(t *testing.T) {
	ewx, lsx := decodeNST(t, "nst_ewx.nids"), decodeNST(t, "nst_lsx.nids")
	for _, c := range []struct {
		p   *NST
		id  string
		dbz int
	}{
		{ewx, "O0", 46}, {ewx, "W0", 42}, {ewx, "E1", 39}, {ewx, "D1", 42},
		{lsx, "D0", 64}, {lsx, "O2", 66}, {lsx, "Z2", 58}, {lsx, "K3", 49}, {lsx, "V1", 41},
	} {
		if got := cellByID(t, c.p, c.id).MaxDBZ; got != c.dbz {
			t.Errorf("%s max dBZ = %d, want %d", c.id, got, c.dbz)
		}
	}
	for _, p := range []*NST{ewx, lsx} {
		for _, c := range p.Cells {
			if c.MaxDBZ == 0 {
				t.Errorf("cell %s has no max dBZ", c.ID)
			}
		}
	}
}

// graphicBlock is the offset of block 2 in raw, from PDB halfwords 57-58.
func graphicBlock(t *testing.T, raw []byte) int {
	t.Helper()
	m := msgStart(raw)
	return m + 2*int(binary.BigEndian.Uint32(raw[m+msgHeaderLen+2*(57-10):]))
}

// TestDecodeNSTHostileGraphicBlock: lengths in block 2 that run past what
// holds them are decode_failed; a product without block 2 decodes with no
// max dBZ.
func TestDecodeNSTHostileGraphicBlock(t *testing.T) {
	raw := readFixture(t, "nst_ewx.nids")
	g := graphicBlock(t, raw)
	if i16(raw[g:]) != -1 || i16(raw[g+2:]) != 2 {
		t.Fatalf("no graphic block at %d", g)
	}
	for _, c := range []struct {
		at  int
		val []byte
	}{
		{g + 4, []byte{0x7f, 0xff, 0xff, 0xff}}, // block length
		{g + 8, []byte{0x7f, 0xff}},             // pages
		{g + 12, []byte{0x7f, 0xff}},            // first page's length
		{g + 16, []byte{0x7f, 0xff}},            // first packet's length
		{g, []byte{0, 0}},                       // divider
	} {
		bad := bytes.Clone(raw)
		copy(bad[c.at:], c.val)
		requireNSTFailed(t, bad)
	}
	// Halfwords 57-58 zeroed: no block 2.
	none := bytes.Clone(raw)
	copy(none[msgStart(raw)+msgHeaderLen+2*(57-10):], []byte{0, 0, 0, 0})
	p, err := DecodeNST(t.Context(), none)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range p.Cells {
		if c.MaxDBZ != 0 {
			t.Errorf("cell %s max dBZ %d without block 2", c.ID, c.MaxDBZ)
		}
	}
}

// TestPageMaxDBZ: values pair with the STORM ID columns; a short line, a
// value that is not a number and a DBZM line before any STORM ID line are
// left out.
func TestPageMaxDBZ(t *testing.T) {
	dbz := map[string]int{}
	pageMaxDBZ([]string{
		" DBZM HGT   10  1.0",
		" STORM ID        A0        B0        C0        D0",
		" AZ/RAN    223/ 54   195/ 79   239/ 73   168/ 21",
		" DBZM HGT   46  7.0   xx 11.9   39  8.0",
	}, dbz)
	want := map[string]int{"A0": 46, "C0": 39}
	if len(dbz) != len(want) || dbz["A0"] != 46 || dbz["C0"] != 39 {
		t.Errorf("dbz = %v, want %v", dbz, want)
	}
}
