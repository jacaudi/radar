package nids

import (
	"context"
	"encoding/binary"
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

// NSTCell is one storm cell: its ID, current position, past positions
// (newest first, up to the adaptation's number of past volumes) and forecast
// positions (15, 30, 45 and 60 minutes ahead, in order; a step the RPG could
// not forecast is absent, so there may be fewer than four). A NEW cell has
// neither track.
type NSTCell struct {
	ID       string
	Current  NSTPoint
	Past     []NSTPoint
	Forecast []NSTPoint
}

// NSTPoint is a position in the product's screen coordinates: I east and J
// north of the radar, in quarter kilometres.
type NSTPoint struct{ I, J int }

// DecodeNST parses a whole Level III file (WMO text header included) of
// product 58. It reads the symbology block only: the text blocks can leave
// cells out (issue #49). It never panics on malformed input, allocates no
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
	return p, nil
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
