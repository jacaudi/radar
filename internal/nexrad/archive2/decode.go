package archive2

import (
	"bytes"
	"cmp"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/jacaudi/radar/internal/scan"
)

const (
	volumeHeaderLen = 24
	ldmHeaderLen    = 4 // big-endian int32 length before each bzip2 stream
	// A real LDM record inflates to a few MB; the caps bound a hostile one.
	maxRecordBytes = 64 << 20
	maxGzipBytes   = 1 << 30
	gzipMagic      = "\x1f\x8b"
	volumeMagic    = "AR2V"
)

var (
	errNotArchive2 = errors.New("not a Level II volume")
	errNoRadials   = errors.New("no Message 31 radials")
)

// Decode reads a Level II volume or concatenated chunk set, gzip-wrapped or
// raw. A structural failure is a *scan.Error with code decode_failed; a
// cancelled ctx returns ctx.Err().
func Decode(ctx context.Context, raw []byte) (*Volume, error) {
	v, err := decode(ctx, raw)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, decodeFailed(err)
	}
	return v, nil
}

func decode(ctx context.Context, raw []byte) (*Volume, error) {
	data, err := inflate(raw)
	if err != nil {
		return nil, err
	}
	recs, err := splitRecords(data)
	if err != nil {
		return nil, err
	}
	var (
		radials []radial
		pattern *vcp
	)
	for _, rec := range recs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		buf, err := decompressRecord(rec)
		if err != nil {
			return nil, err
		}
		parsed, err := parseMessages(buf)
		if err != nil {
			return nil, err
		}
		radials = append(radials, parsed.radials...)
		pattern = cmp.Or(pattern, parsed.vcp)
	}
	return assemble(radials, pattern)
}

// inflate gunzips raw when it is gzip, else returns it unchanged.
func inflate(raw []byte) ([]byte, error) {
	if !bytes.HasPrefix(raw, []byte(gzipMagic)) {
		return raw, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(zr, maxGzipBytes+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxGzipBytes {
		return nil, errors.New("gzip payload too large")
	}
	return out, nil
}

// splitRecords returns the compressed LDM records that follow the volume
// header. Chunk sets after the first have no header, but the "-S" chunk that
// starts every set does, so a valid input always begins with one.
func splitRecords(data []byte) ([][]byte, error) {
	if len(data) < volumeHeaderLen || !bytes.HasPrefix(data, []byte(volumeMagic)) {
		return nil, errNotArchive2
	}
	var recs [][]byte
	for rest := data[volumeHeaderLen:]; len(rest) > 0; {
		if len(rest) < ldmHeaderLen {
			return nil, fmt.Errorf("LDM length: %w", io.ErrUnexpectedEOF)
		}
		// A negative length marks the volume's final record; the magnitude is the size.
		u := binary.BigEndian.Uint32(rest)
		if u >= 1<<31 {
			u = -u // two's complement magnitude; MinInt32 stays huge and fails below
		}
		n := int(u)
		if n > len(rest)-ldmHeaderLen {
			return nil, fmt.Errorf("LDM record of %d bytes, %d left: %w", n, len(rest)-ldmHeaderLen, io.ErrUnexpectedEOF)
		}
		recs = append(recs, rest[ldmHeaderLen:ldmHeaderLen+n])
		rest = rest[ldmHeaderLen+n:]
	}
	return recs, nil
}

// decompressRecord inflates one LDM record's bzip2 stream.
func decompressRecord(rec []byte) ([]byte, error) {
	out, err := io.ReadAll(io.LimitReader(bzip2.NewReader(bytes.NewReader(rec)), maxRecordBytes+1))
	if err != nil {
		return nil, fmt.Errorf("bunzip record: %w", err)
	}
	if len(out) > maxRecordBytes {
		return nil, errors.New("record too large")
	}
	return out, nil
}

// assemble groups radials into sweeps by elevation number and takes the volume
// facts from the first radial and Message 5.
func assemble(radials []radial, pattern *vcp) (*Volume, error) {
	if len(radials) == 0 {
		return nil, errNoRadials
	}
	v := &Volume{Start: radials[0].Time.Truncate(1e9)}
	if pattern != nil {
		v.VCP, v.FixedAngles = pattern.number, pattern.angles
	}
	if first := radials[0]; first.hasLocation {
		v.Lat, v.Lon = first.lat, first.lon
	}
	byElevation := map[int][]Radial{}
	for _, r := range radials {
		byElevation[r.elevationNumber] = append(byElevation[r.elevationNumber], r.Radial)
	}
	for _, n := range slices.Sorted(maps.Keys(byElevation)) {
		v.Sweeps = append(v.Sweeps, Sweep{ElevationNumber: n, Radials: byElevation[n]})
	}
	return v, nil
}

// decodeFailed wraps a structural failure; the cause stays on Err, off the wire.
func decodeFailed(err error) error {
	return &scan.Error{Code: scan.DecodeFailed, Detail: "could not read Level II volume", Err: err}
}
