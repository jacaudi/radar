package nids

import (
	"bytes"
	"compress/bzip2"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// Layout constants from ICD 2620001 figures 3-3 (message header) and 3-6
// (product description block).
const (
	wmoSearchLimit = 128 // the WMO heading starts within the first bytes
	textHeaderLen  = 30  // "SDUSxx KYYY DDHHMM\r\r\n" + "AAABBB\r\r\n"
	msgHeaderLen   = 18
	pdbLen         = 102
	headersLen     = msgHeaderLen + pdbLen

	// Table V gives 1 329 150 bytes as the largest product 153 symbology
	// block; the cap bounds bzip2 output and any length read from the input.
	maxMessageBytes = 8 << 20

	// Table III: the nominal gate spacing in metres; every code Decode reads but 94
	// is a 0.13 nmi (250 m) product.
	spacingN0B = 250.0
	spacingN0Q = 1000.0
)

// The message codes Decode reads (ICD 2620001 table III), named by the NWS
// key of their lowest tilt.
const (
	CodeN0B = 153 // super-resolution base reflectivity, dBZ
	CodeN0Q = 94  // base reflectivity, dBZ
	CodeN0G = 154 // super-resolution base velocity, m/s
	CodeN0X = 159 // differential reflectivity, dB
	CodeN0C = 161 // correlation coefficient, unitless
)

// Product is one decoded Level III product: base reflectivity (153, 94),
// super-resolution base velocity (154), differential reflectivity (159) or
// correlation coefficient (161).
type Product struct {
	Code         int
	Lat, Lon     float64
	ScanTime     time.Time // volume scan start
	Elevation    float64   // degrees
	VCP          int
	Radials      []Radial
	FirstGateM   float64 // first-bin index times GateSpacingM
	GateSpacingM float64 // ICD nominal: 1000 m for 94, else 250 m
	NGates       int
}

// Radial is one radial. Start and Delta are degrees; Values holds the
// product's physical value (dBZ, m/s, dB or unitless), NaN for below-threshold,
// range-folded and missing gates.
type Radial struct {
	Start, Delta float64
	Values       []float32
}

// i16 reads a big-endian two's-complement halfword.
func i16(b []byte) int {
	u := int(binary.BigEndian.Uint16(b))
	return u - u>>15<<16
}

// i32 reads a big-endian two's-complement word.
func i32(b []byte) int64 {
	u := binary.BigEndian.Uint32(b)
	return int64(u) - int64(u>>31)<<32
}

func failf(detail string, args ...any) *scan.Error {
	return &scan.Error{Code: scan.DecodeFailed, Detail: fmt.Sprintf(detail, args...)}
}

// Decode parses a whole Level III file (WMO text header included) of product
// 153, 94, 154, 159 or 161. It never panics on malformed input and bounds every allocation by
// the input size and maxMessageBytes. It checks ctx once per radial.
func Decode(ctx context.Context, raw []byte) (*Product, error) {
	msg, pdb, msgCode, err := frame(raw)
	if err != nil {
		return nil, err
	}
	if !supported(msgCode) {
		return nil, failf("unsupported product")
	}

	body, err := symbologyBytes(msg)
	if err != nil {
		return nil, err
	}

	p := &Product{
		Code:      msgCode,
		Lat:       float64(i32(pdb[2:])) * 0.001,
		Lon:       float64(i32(pdb[6:])) * 0.001,
		VCP:       i16(pdb[16:]),
		ScanTime:  scanTime(i16(pdb[22:]), i32(pdb[24:])),
		Elevation: float64(i16(pdb[40:])) * 0.1,
	}
	p.GateSpacingM = spacingN0B
	if msgCode == CodeN0Q {
		p.GateSpacingM = spacingN0Q
	}
	table, err := thresholdTable(msgCode, pdb[42:50])
	if err != nil {
		return nil, err
	}

	if err := readRadials(ctx, p, body, &table); err != nil {
		return nil, err
	}
	return p, nil
}

// frame finds the message in a whole Level III file (WMO text header
// included) and returns it cut to its stated length, its product description
// block and its message code. The message and PDB codes must agree; which
// codes a decoder accepts is its own check.
func frame(raw []byte) (msg, pdb []byte, code int, err error) {
	start := bytes.Index(raw[:min(len(raw), wmoSearchLimit)], []byte("SDUS"))
	if start < 0 {
		return nil, nil, 0, failf("not a Level III file")
	}
	if len(raw)-start < textHeaderLen+headersLen {
		return nil, nil, 0, failf("truncated Level III headers")
	}
	msg = raw[start+textHeaderLen:]

	if i16(msg[18:]) != -1 {
		return nil, nil, 0, failf("bad product description divider")
	}
	pdb = msg[msgHeaderLen:headersLen]
	code = i16(msg)
	if code != i16(pdb[12:]) {
		return nil, nil, 0, failf("unsupported product")
	}
	length := int64(binary.BigEndian.Uint32(msg[8:]))
	if length < headersLen || length > int64(len(msg)) {
		return nil, nil, 0, failf("message length %d outside the file", length)
	}
	return msg[:length], pdb, code, nil
}

// symbologyBytes returns the symbology block: the message tail, bzip2-expanded
// when it starts with the "BZ" magic (Appendix D).
func symbologyBytes(msg []byte) ([]byte, error) {
	if i32(msg[headersLen-12:]) <= 0 { // offset to symbology
		return nil, failf("product has no symbology block")
	}
	tail := msg[headersLen:]
	if !bytes.HasPrefix(tail, []byte("BZ")) {
		return tail, nil
	}
	// Halfwords 52-53: the uncompressed size; reject claims beyond the cap.
	usize := binary.BigEndian.Uint32(msg[msgHeaderLen+84:])
	if usize > maxMessageBytes {
		return nil, failf("uncompressed size %d exceeds the limit", usize)
	}
	out, err := io.ReadAll(io.LimitReader(bzip2.NewReader(bytes.NewReader(tail)), maxMessageBytes+1))
	if err != nil {
		return nil, &scan.Error{Code: scan.DecodeFailed, Detail: "corrupt compressed symbology block", Err: err}
	}
	if len(out) > maxMessageBytes {
		return nil, failf("compressed symbology block expands beyond the limit")
	}
	return out, nil
}

// supported reports whether Decode reads product code c.
func supported(c int) bool {
	switch c {
	case CodeN0B, CodeN0Q, CodeN0G, CodeN0X, CodeN0C:
		return true
	}
	return false
}

// thresholdTable maps each data level of product code to its physical value
// from the threshold halfwords 31-34 (hw, pdb[42:50]), as ICD 2620001
// section 3 defines them:
//
//   - 153, 94 and 154: halfword 31 is the minimum value and 32 the increment,
//     both x10 (dBZ for 153 and 94, m/s for 154);
//   - 159 and 161: halfwords 31-32 are the Scale and 33-34 the Offset, IEEE
//     754 floats, and a level N is (N - Offset) / Scale.
//
// Levels 0 (below threshold) and 1 (range folded, or missing) are NaN for all.
// A Scale of zero or one that is not finite, and an Offset that is not
// finite, are refused: they would make every level infinite or NaN.
func thresholdTable(code int, hw []byte) ([256]float32, error) {
	if code != CodeN0X && code != CodeN0C {
		return dbzTable(i16(hw), i16(hw[2:])), nil
	}
	scale := math.Float32frombits(binary.BigEndian.Uint32(hw))
	offset := math.Float32frombits(binary.BigEndian.Uint32(hw[4:]))
	if scale == 0 || !finite(scale) || !finite(offset) {
		return [256]float32{}, failf("unusable scale %v or offset %v", scale, offset)
	}
	return scaleTable(scale, offset), nil
}

func finite(v float32) bool { return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0) }

// scaleTable maps a data level N to (N - offset) / scale in float32, as
// Py-ART does with the float32 Scale and Offset; levels 0 and 1 are NaN.
func scaleTable(scale, offset float32) [256]float32 {
	var t [256]float32
	for c := range t {
		if c < 2 {
			t[c] = nan32()
			continue
		}
		t[c] = (float32(c) - offset) / scale
	}
	return t
}

// dbzTable maps a data level to its value (dBZ, or m/s for 154) as Py-ART does: (code-2)*inc + min in
// float64, narrowed to float32. Levels 0 (below threshold) and 1 (missing)
// are NaN. The explicit conversions stop the compiler fusing the multiply-add.
func dbzTable(minTenths, incTenths int) [256]float32 {
	var t [256]float32
	inc := float64(incTenths) / 10.0
	lo := float64(minTenths) / 10.0
	for c := range t {
		if c < 2 {
			t[c] = nan32()
			continue
		}
		t[c] = float32(float64(float64(c-2)*inc) + lo)
	}
	return t
}

// scanTime converts the PDB's modified Julian date (1 = 1970-01-01) and
// seconds past midnight to UTC.
func scanTime(days int, secs int64) time.Time {
	return time.Unix(0, 0).UTC().AddDate(0, 0, days-1).Add(time.Duration(secs) * time.Second)
}
