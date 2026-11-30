package nids

import (
	"bytes"
	"compress/bzip2"
	"context"
	"encoding/binary"
	"fmt"
	"io"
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

	codeN0B = 153
	codeN0Q = 94

	// Table III: the nominal gate spacing in metres.
	spacingN0B = 250.0
	spacingN0Q = 1000.0
)

// Product is one decoded Level III base-reflectivity product.
type Product struct {
	Code         int
	Lat, Lon     float64
	ScanTime     time.Time // volume scan start
	Elevation    float64   // degrees
	VCP          int
	Radials      []Radial
	FirstGateM   float64 // first-bin index times GateSpacingM
	GateSpacingM float64 // ICD nominal: 250 m (153) or 1000 m (94)
	NGates       int
}

// Radial is one radial. Start and Delta are degrees; Values holds dBZ, NaN for
// below-threshold and missing gates.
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
// 153 or 94. It never panics on malformed input and bounds every allocation by
// the input size and maxMessageBytes. It checks ctx once per radial.
func Decode(ctx context.Context, raw []byte) (*Product, error) {
	start := bytes.Index(raw[:min(len(raw), wmoSearchLimit)], []byte("SDUS"))
	if start < 0 {
		return nil, failf("not a Level III file")
	}
	if len(raw)-start < textHeaderLen+headersLen {
		return nil, failf("truncated Level III headers")
	}
	msg := raw[start+textHeaderLen:]

	if i16(msg[18:]) != -1 {
		return nil, failf("bad product description divider")
	}
	pdb := msg[msgHeaderLen:headersLen]
	msgCode := i16(msg)
	prodCode := i16(pdb[12:])
	if msgCode != prodCode || (msgCode != codeN0B && msgCode != codeN0Q) {
		return nil, failf("unsupported product")
	}
	length := int64(binary.BigEndian.Uint32(msg[8:]))
	if length < headersLen || length > int64(len(msg)) {
		return nil, failf("message length %d outside the file", length)
	}
	msg = msg[:length]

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
	if msgCode == codeN0Q {
		p.GateSpacingM = spacingN0Q
	}
	// Halfwords 31-32 (pdb[42:46]): minimum dBZ and increment, both x10.
	minTenths := i16(pdb[42:])
	incTenths := i16(pdb[44:])
	table := dbzTable(minTenths, incTenths)

	if err := readRadials(ctx, p, body, &table); err != nil {
		return nil, err
	}
	return p, nil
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

// dbzTable maps a data level to dBZ as Py-ART does: (code-2)*inc + min in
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
