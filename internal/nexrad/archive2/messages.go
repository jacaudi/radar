package archive2

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"
)

// Framing and layout sizes, in bytes (ICD 2620002 tables II, XI, XVII).
const (
	ctmLen         = 12   // channel terminal manager header before every message
	msgHeaderLen   = 16   // message header
	legacyMsgLen   = 2432 // fixed length of a non-Message-31 message, CTM included
	msg31FixedLen  = 32   // Message 31 header before the block pointers
	maxBlockCount  = 10   // block pointers a Message 31 may carry
	genericHdrLen  = 28   // generic moment block header before the gates
	msg5HeaderLen  = 22   // Message 5 body before the cut list
	msg5CutLen     = 46   // one cut in Message 5
	typeMessage5   = 5
	typeMessage31  = 31
	volumeBlockLen = 16 // the part of the VOL block read: through longitude
)

// errTruncated reports a message or block that runs past its buffer.
var errTruncated = errors.New("truncated message")

// radial is a decoded Message 31 plus the parts the volume needs from it.
type radial struct {
	Radial

	elevationNumber int
	status          uint8 // radial status (ICD Table XVII-A); see endsVolumeStatus
	hasLocation     bool
	lat, lon        float64
}

// records is what one LDM record yields.
type records struct {
	radials []radial
	vcp     *vcp
}

// vcp is Message 5: the pattern number and the cuts' fixed angles.
type vcp struct {
	number int
	angles []float64
}

// parseMessages walks the messages of one decompressed LDM record. It checks
// ctx before every message, so a cancel bounds the work to one radial rather
// than the whole record.
func parseMessages(ctx context.Context, buf []byte, b *budget) (records, error) {
	var out records
	for off := 0; off+ctmLen+msgHeaderLen <= len(buf); {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		hdr := buf[off+ctmLen:]
		size := int(binary.BigEndian.Uint16(hdr[0:2]))
		typ := hdr[3]
		if typ != typeMessage31 {
			if typ == typeMessage5 && out.vcp == nil {
				// An incomplete Message 5 (record ends early) is skipped, as Py-ART does.
				if p, err := parseMessage5(hdr[msgHeaderLen:min(len(hdr), legacyMsgLen-ctmLen)]); err == nil {
					out.vcp = &p
				}
			}
			off += legacyMsgLen
			continue
		}
		end := off + ctmLen + size*2
		if size*2 < msgHeaderLen+msg31FixedLen || end > len(buf) {
			return out, fmt.Errorf("message 31 of %d halfwords at offset %d: %w", size, off, errTruncated)
		}
		r, err := parseMessage31(buf[off+ctmLen+msgHeaderLen:end], b)
		if err != nil {
			return out, fmt.Errorf("message 31 at offset %d: %w", off, err)
		}
		out.radials = append(out.radials, r)
		off = end
	}
	return out, nil
}

// parseMessage5 reads the VCP pattern number and each cut's elevation code
// (code x 360/65536 degrees).
func parseMessage5(body []byte) (vcp, error) {
	if len(body) < msg5HeaderLen {
		return vcp{}, errTruncated
	}
	n := int(binary.BigEndian.Uint16(body[6:8]))
	if len(body) < msg5HeaderLen+n*msg5CutLen {
		return vcp{}, errTruncated
	}
	p := vcp{number: int(binary.BigEndian.Uint16(body[4:6])), angles: make([]float64, n)}
	for i := range n {
		code := binary.BigEndian.Uint16(body[msg5HeaderLen+i*msg5CutLen:])
		p.angles[i] = float64(code) * 360.0 / 65536.0
	}
	return p, nil
}

// parseMessage31 decodes one radial from the message body (after the 16-byte
// message header). Block pointers are offsets into body.
func parseMessage31(body []byte, b *budget) (radial, error) {
	var r radial
	ms := binary.BigEndian.Uint32(body[4:8])
	days := binary.BigEndian.Uint16(body[8:10])
	r.Time = collectTime(days, ms)
	r.Azimuth = float64(math.Float32frombits(binary.BigEndian.Uint32(body[12:16])))
	r.status = body[21]
	r.elevationNumber = int(body[22])
	r.Elevation = float64(math.Float32frombits(binary.BigEndian.Uint32(body[24:28])))

	blocks := min(int(binary.BigEndian.Uint16(body[30:32])), maxBlockCount)
	for i := range blocks {
		at := msg31FixedLen + i*4
		if at+4 > len(body) {
			break
		}
		ptr := int(binary.BigEndian.Uint32(body[at:]))
		if ptr == 0 {
			continue
		}
		if ptr+4 > len(body) {
			return r, fmt.Errorf("block pointer %d: %w", ptr, errTruncated)
		}
		if err := r.addBlock(body[ptr:], b); err != nil {
			return r, err
		}
	}
	return r, nil
}

// collectTime converts a Julian day (1 = 1970-01-01) and milliseconds past
// midnight to UTC.
func collectTime(days uint16, ms uint32) time.Time {
	return time.Unix(0, 0).UTC().
		AddDate(0, 0, int(days)-1).
		Add(time.Duration(ms) * time.Millisecond)
}

// addBlock decodes the block at the start of b into r; blocks it does not use
// are ignored.
func (r *radial) addBlock(b []byte, bud *budget) error {
	name := string(b[1:4])
	switch name {
	case "VOL":
		if len(b) < volumeBlockLen {
			return fmt.Errorf("VOL block: %w", errTruncated)
		}
		r.lat = float64(math.Float32frombits(binary.BigEndian.Uint32(b[8:12])))
		r.lon = float64(math.Float32frombits(binary.BigEndian.Uint32(b[12:16])))
		r.hasLocation = true
	case "REF", "VEL", "RHO", "ZDR":
		m, err := parseMoment(b, bud)
		if err != nil {
			return fmt.Errorf("%s block: %w", name, err)
		}
		switch name {
		case "REF":
			r.REF = m
		case "VEL":
			r.VEL = m
		case "ZDR":
			r.ZDR = m
		default:
			r.RHO = m
		}
	}
	return nil
}

// signed16 reads a two's-complement 16-bit field as metres.
func signed16(u uint16) float64 {
	if u >= 1<<15 {
		return float64(int(u) - 1<<16)
	}
	return float64(u)
}

// parseMoment decodes a generic moment block: header, then ngates 8- or
// 16-bit codes. Codes 0 and 1 are NaN; the rest are (code-offset)/scale in
// float32, the arithmetic Py-ART performs.
func parseMoment(b []byte, bud *budget) (*Moment, error) {
	if len(b) < genericHdrLen {
		return nil, errTruncated
	}
	gates := int(binary.BigEndian.Uint16(b[8:10]))
	wordSize := int(b[19])
	if wordSize != 8 && wordSize != 16 {
		return nil, fmt.Errorf("word size %d", wordSize)
	}
	data := b[genericHdrLen:]
	if len(data) < gates*wordSize/8 {
		return nil, errTruncated
	}
	scale := math.Float32frombits(binary.BigEndian.Uint32(b[20:24]))
	offset := math.Float32frombits(binary.BigEndian.Uint32(b[24:28]))
	if err := bud.chargeGates(gates); err != nil {
		return nil, err
	}
	m := &Moment{
		Gates:        gates,
		FirstGateM:   signed16(binary.BigEndian.Uint16(b[10:12])),
		GateSpacingM: signed16(binary.BigEndian.Uint16(b[12:14])),
		Values:       make([]float32, gates),
	}
	for g := range gates {
		var code uint16
		if wordSize == 8 {
			code = uint16(data[g])
		} else {
			code = binary.BigEndian.Uint16(data[g*2:])
		}
		if code <= 1 {
			m.Values[g] = float32(math.NaN())
			continue
		}
		m.Values[g] = (float32(code) - offset) / scale
	}
	return m, nil
}
