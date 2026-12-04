package archive2

import (
	"context"
	"slices"
)

// Radial status (ICD 2620002 Table XVII-A): the low seven bits hold the
// status; the high bit flags bad data (Table III-C).
const (
	radialStatusMask        = 0x7F
	radialStatusEndOfVolume = 4
)

// endsVolumeStatus reports whether a radial status marks the volume's last
// radial, whatever its bad-data bit.
func endsVolumeStatus(s uint8) bool { return s&radialStatusMask == radialStatusEndOfVolume }

// EndsVolume reports whether raw, a Level II file gzip-wrapped or raw, ends
// its volume: a radial in its last LDM record carries the end-of-volume
// status. Only that record is decompressed. A file with no records after the
// volume header does not end its volume; a malformed one returns an error.
func EndsVolume(ctx context.Context, raw []byte) (bool, error) {
	b := newBudget(defaultLimits())
	data, err := inflate(raw, b)
	if err != nil {
		return false, err
	}
	recs, err := splitRecords(data)
	if err != nil || len(recs) == 0 {
		return false, err
	}
	buf, err := decompressRecord(recs[len(recs)-1], b)
	if err != nil {
		return false, err
	}
	r, err := parseMessages(ctx, buf, b)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(r.radials, func(x radial) bool { return endsVolumeStatus(x.status) }), nil
}
