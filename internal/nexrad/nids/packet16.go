package nids

import (
	"context"
	"encoding/binary"
	"math"
)

const (
	packetRadial16 = 16
	symHeaderLen   = 10 // divider, block id, block length, layer count
	layerHeaderLen = 6  // divider, layer length
	radialHdrLen   = 6  // byte count, start angle, delta angle
	packetHdrLen   = 12 // first bin, bins, i/j centre, range scale, radials
)

func nan32() float32 { return float32(math.NaN()) }

// packetBytes returns the bytes of the first layer's first packet, its code
// consumed, from the symbology block (figure 3-6 sheets 7-8).
func packetBytes(b []byte) ([]byte, error) {
	if len(b) < symHeaderLen+layerHeaderLen+2+packetHdrLen {
		return nil, failf("truncated symbology block")
	}
	if i16(b) != -1 || i16(b[2:]) != 1 {
		return nil, failf("bad symbology block header")
	}
	blen := i32(b[4:])
	if blen < symHeaderLen+layerHeaderLen+2+packetHdrLen || blen > int64(len(b)) {
		return nil, failf("symbology block length %d outside the data", blen)
	}
	b = b[:blen]
	if i16(b[8:]) < 1 || i16(b[10:]) != -1 {
		return nil, failf("symbology block has no usable layer")
	}
	layer := b[symHeaderLen+layerHeaderLen:]
	if llen := i32(b[12:]); llen >= 0 && llen < int64(len(layer)) {
		layer = layer[:llen]
	}
	if len(layer) < 2+packetHdrLen || i16(layer) != packetRadial16 {
		return nil, failf("unsupported packet code")
	}
	return layer[2:], nil
}

// readRadials parses a Digital Radial Data Array (packet 16, figure 3-11c)
// from the symbology block b into p.
func readRadials(ctx context.Context, p *Product, b []byte, table *[256]float32) error {
	h, err := packetBytes(b)
	if err != nil {
		return err
	}
	firstBin, nbins, nrad := i16(h), i16(h[2:]), i16(h[10:])
	if nbins <= 0 || nrad <= 0 || firstBin < 0 {
		return failf("bad radial packet header")
	}
	data := h[packetHdrLen:]
	// Every radial needs at least its header and one byte of data.
	p.Radials = make([]Radial, 0, min(nrad, len(data)/(radialHdrLen+1)))
	p.FirstGateM = float64(firstBin) * p.GateSpacingM
	p.NGates = nbins
	for i := range nrad {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(data) < radialHdrLen {
			return failf("truncated at radial %d", i)
		}
		nbytes := int(binary.BigEndian.Uint16(data))
		start, delta := i16(data[2:]), i16(data[4:])
		data = data[radialHdrLen:]
		// nbytes may exceed nbins by a halfword of padding; Py-ART takes the
		// first radial's byte count as the bin count.
		if i == 0 {
			p.NGates = nbytes
		}
		if nbytes == 0 || nbytes != p.NGates || nbytes > len(data) {
			return failf("radial %d has %d data bytes, want %d", i, nbytes, p.NGates)
		}
		vals := make([]float32, nbytes)
		for j, c := range data[:nbytes] {
			vals[j] = table[c]
		}
		data = data[nbytes:]
		p.Radials = append(p.Radials, Radial{
			// Py-ART stores azimuths as float32.
			Start:  float64(float32(float64(start) * 0.1)),
			Delta:  float64(delta) * 0.1,
			Values: vals,
		})
	}
	return nil
}
