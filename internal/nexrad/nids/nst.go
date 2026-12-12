package nids

import (
	"context"
	"encoding/binary"
	"strconv"
	"strings"
	"time"
)

// Storm Tracking Information, product 58 (ICD 2620001AD, RPG Build 24.0:
// figure 3-14 sheets 2-3 for packets 15, 23, 24 and 25, figure 3-8b sheet 5
// note 2 for packet 2, figure 3-7 for packet 6). Layout as decoded from real
// files in issue #49: each cell is a packet 15 storm ID, then optionally a
// packet 23 (past track) and a packet 24 (forecast track), each holding
// packet 2 position symbols and one packet 6 linked vector.
const (
	codeNST = 58

	packetSpecialSymbol = 2
	packetStormID       = 15
	packetPastTrack     = 23
	packetForecastTrack = 24

	pktHeaderLen = 4 // packet code, length of the data that follows
	stormIDLen   = 6 // I, J, two characters
	positionLen  = 4 // I, J of a packet 2 symbol, before its characters

	// ctxEveryPackets is how many packets are walked between context checks.
	ctxEveryPackets = 256
)

// NST is a decoded Storm Tracking Information product.
type NST struct {
	Lat, Lon   float64   // the radar, degrees
	VolumeTime time.Time // the volume scan start, UTC
	Cells      []NSTCell
}

// NSTCell is one storm cell: its ID, its maximum reflectivity, current
// position, past positions (newest first, up to the adaptation's number of
// past volumes) and forecast positions (15, 30, 45 and 60 minutes ahead, in
// order; a step the RPG could not forecast is absent, so there may be fewer
// than four). A NEW cell has neither track.
type NSTCell struct {
	ID string
	// MaxDBZ is the cell's maximum reflectivity, dBZ, from block 2's DBZM
	// HGT line; 0 when block 2 does not list the cell.
	MaxDBZ   int
	Current  NSTPoint
	Past     []NSTPoint
	Forecast []NSTPoint
}

// NSTPoint is a position in the product's screen coordinates: I east and J
// north of the radar, in quarter kilometres.
type NSTPoint struct{ I, J int }

// DecodeNST parses a whole Level III file (WMO text header included) of
// product 58. Cells and their positions come from the symbology block only,
// because the tabular block can leave cells out (issue #49); block 2, which
// lists every cell, gives each one's maximum reflectivity. It never panics on malformed input, allocates no
// more than the input holds, and checks ctx every ctxEveryPackets packets.
func DecodeNST(ctx context.Context, raw []byte) (*NST, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	msg, pdb, code, err := frame(raw)
	if err != nil {
		return nil, err
	}
	if code != codeNST {
		return nil, failf("unsupported product")
	}
	p := &NST{
		Lat:        float64(i32(pdb[2:])) * 0.001,
		Lon:        float64(i32(pdb[6:])) * 0.001,
		VolumeTime: scanTime(i16(pdb[22:]), i32(pdb[24:])),
	}
	// A volume without storm cells has no symbology block: its offset
	// (halfwords 55-56) is 0, and the text blocks follow the PDB.
	if i32(pdb[90:]) == 0 {
		return p, nil
	}
	body, err := symbologyBytes(msg)
	if err != nil {
		return nil, err
	}
	w := &nstWalker{ctx: ctx, p: p}
	if err := w.block(body); err != nil {
		return nil, err
	}
	if err := readMaxDBZ(body, pdb, p); err != nil {
		return nil, err
	}
	return p, nil
}

// Block 2, graphic alphanumeric (ICD 2620001AD figure 3-6 sheet 9): a
// divider, block ID 2, its length, a page count, then pages of (page
// number, page length, packets). Product 58's pages are packet 8 text lines
// (value, I, J, characters), 6 cells to a page, and packet 10 grid lines.
const (
	packetText       = 8
	graphicHeaderLen = 10 // divider, block ID, length, pages
	pageHeaderLen    = 4  // page number, page length
	textPacketHeader = 6  // a packet 8's value, I and J, before its characters
	graphicBlockID   = 2
)

// readMaxDBZ sets each cell's MaxDBZ from block 2's DBZM HGT lines: a STORM
// ID line names a page's cells, and the DBZM HGT line under it gives each
// one's maximum reflectivity and its height. tail is the message after the
// PDB, bzip2-expanded when it was compressed, so the block's offset counts
// from the message start less the headers. A product without block 2
// (halfwords 57-58 zero) leaves them 0. Lengths that run past what holds
// them are decode_failed, as anywhere in the product; a value that is not a
// number is left 0.
func readMaxDBZ(tail, pdb []byte, p *NST) error {
	off := i32(pdb[94:]) * 2
	if off == 0 || len(p.Cells) == 0 {
		return nil
	}
	off -= headersLen
	if off < 0 || off > int64(len(tail))-graphicHeaderLen {
		return failf("graphic block offset %d outside the message", off+headersLen)
	}
	b := tail[off:]
	if i16(b) != -1 || i16(b[2:]) != graphicBlockID {
		return failf("bad graphic block header")
	}
	blen := i32(b[4:])
	if blen < graphicHeaderLen || blen > int64(len(b)) {
		return failf("graphic block length %d outside the message", blen)
	}
	b = b[:blen]
	pages := i16(b[8:])
	b = b[graphicHeaderLen:]
	dbz := map[string]int{}
	for range max(pages, 0) {
		if len(b) < pageHeaderLen {
			return failf("truncated graphic page")
		}
		n := i16(b[2:])
		if n < 0 || n > len(b)-pageHeaderLen {
			return failf("graphic page length %d outside the block", n)
		}
		lines, err := pageText(b[pageHeaderLen : pageHeaderLen+n])
		if err != nil {
			return err
		}
		pageMaxDBZ(lines, dbz)
		b = b[pageHeaderLen+n:]
	}
	for i := range p.Cells {
		p.Cells[i].MaxDBZ = dbz[p.Cells[i].ID]
	}
	return nil
}

// pageText is the text of a graphic page's packet 8s, in order; other
// packets are skipped by their length.
func pageText(b []byte) ([]string, error) {
	var lines []string
	for len(b) > 0 {
		if len(b) < pktHeaderLen {
			return nil, failf("truncated graphic packet header")
		}
		code, n := int(binary.BigEndian.Uint16(b)), int(binary.BigEndian.Uint16(b[2:]))
		if n > len(b)-pktHeaderLen {
			return nil, failf("graphic packet %d length %d outside the page", code, n)
		}
		if code == packetText && n > textPacketHeader {
			lines = append(lines, string(b[pktHeaderLen+textPacketHeader:pktHeaderLen+n]))
		}
		b = b[pktHeaderLen+n:]
	}
	return lines, nil
}

// pageMaxDBZ adds a page's DBZM values to dbz, keyed by the storm IDs of the
// STORM ID line above them. The DBZM HGT line holds a (dBZ, height) pair per
// cell, in the STORM ID line's column order.
func pageMaxDBZ(lines []string, dbz map[string]int) {
	var ids []string
	for _, ln := range lines {
		f := strings.Fields(ln)
		switch {
		case len(f) >= 2 && f[0] == "STORM" && f[1] == "ID":
			ids = f[2:]
		case len(f) >= 2 && f[0] == "DBZM" && f[1] == "HGT":
			for k, id := range ids {
				if 2+2*k >= len(f) {
					break
				}
				if v, err := strconv.Atoi(f[2+2*k]); err == nil && v > 0 {
					dbz[id] = v
				}
			}
		}
	}
}

// nstWalker walks the symbology block's packets into an NST.
type nstWalker struct {
	ctx    context.Context //nolint:containedctx // one decode's context, checked while walking
	p      *NST
	walked int // packets walked, for the context checks
}

// block walks the symbology block: divider, block ID 1, length, layer
// count, then each layer (divider, length, packets).
func (w *nstWalker) block(b []byte) error {
	if len(b) < symHeaderLen {
		return failf("truncated symbology block")
	}
	if i16(b) != -1 || i16(b[2:]) != 1 {
		return failf("bad symbology block header")
	}
	blen := i32(b[4:])
	if blen < symHeaderLen || blen > int64(len(b)) {
		return failf("symbology block length %d outside the data", blen)
	}
	layers := i16(b[8:])
	b = b[symHeaderLen:blen]
	for range max(layers, 0) {
		if len(b) < layerHeaderLen || i16(b) != -1 {
			return failf("bad symbology layer header")
		}
		llen := i32(b[2:])
		if llen < 0 || llen > int64(len(b)-layerHeaderLen) {
			return failf("symbology layer length %d outside the block", llen)
		}
		if err := w.packets(b[layerHeaderLen:layerHeaderLen+llen], 0); err != nil {
			return err
		}
		b = b[layerHeaderLen+llen:]
	}
	return nil
}

// packets walks a run of packets. parent is the enclosing track packet (23
// or 24), or 0 at the top of a layer. Packets the overlay does not use (the
// top-level packet 2 current-position marker, which sits at the storm ID's
// I,J; packet 6, the line through a track's symbols; packet 25, the STI
// circle; anything unknown) are skipped by their length.
func (w *nstWalker) packets(b []byte, parent int) error {
	for len(b) > 0 {
		w.walked++
		if w.walked%ctxEveryPackets == 0 {
			if err := w.ctx.Err(); err != nil {
				return err
			}
		}
		if len(b) < pktHeaderLen {
			return failf("truncated packet header")
		}
		code, n := int(binary.BigEndian.Uint16(b)), int(binary.BigEndian.Uint16(b[2:]))
		if n > len(b)-pktHeaderLen {
			return failf("packet %d length %d outside the layer", code, n)
		}
		data := b[pktHeaderLen : pktHeaderLen+n]
		b = b[pktHeaderLen+n:]
		var err error
		switch {
		case parent == 0 && code == packetStormID:
			err = w.stormIDs(data)
		case parent == 0 && (code == packetPastTrack || code == packetForecastTrack):
			err = w.track(data, code)
		case parent != 0 && code == packetSpecialSymbol:
			err = w.position(data, parent)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// stormIDs starts a cell for each (I, J, two characters) entry of a packet
// 15. A storm ID is a letter and a digit (SCIT's A0 to Z9); an ID with any
// byte outside A-Z and 0-9 is malformed, so no renderer ever has to escape
// one.
func (w *nstWalker) stormIDs(data []byte) error {
	if len(data) == 0 || len(data)%stormIDLen != 0 {
		return failf("storm ID packet of %d bytes", len(data))
	}
	for ; len(data) > 0; data = data[stormIDLen:] {
		for _, c := range data[4:6] {
			if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
				return failf("storm ID byte %#x", c)
			}
		}
		w.p.Cells = append(w.p.Cells, NSTCell{
			ID:      string(data[4:6]),
			Current: NSTPoint{i16(data), i16(data[2:])},
		})
	}
	return nil
}

// track walks a packet 23 or 24, which belongs to the cell its storm ID
// started.
func (w *nstWalker) track(data []byte, code int) error {
	if len(w.p.Cells) == 0 {
		return failf("storm track before any storm ID")
	}
	return w.packets(data, code)
}

// position adds a packet 2 symbol inside a track to the current cell's past
// or forecast positions.
func (w *nstWalker) position(data []byte, parent int) error {
	if len(data) < positionLen {
		return failf("special symbol packet of %d bytes", len(data))
	}
	pt := NSTPoint{i16(data), i16(data[2:])}
	c := &w.p.Cells[len(w.p.Cells)-1]
	if parent == packetPastTrack {
		c.Past = append(c.Past, pt)
	} else {
		c.Forecast = append(c.Forecast, pt)
	}
	return nil
}
