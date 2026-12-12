package nids

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

// pyartStats are Py-ART's read_nexrad_level3 figures for one fixture: the
// field's shape, gate geometry, elevation, and the count, extremes and float64
// sum of its unmasked gates (testdata/fixtures/PROVENANCE.md, hgx_*.nids).
type pyartStats struct {
	code, rays, gates int
	spacing, elev     float64
	valid             int
	vmin, vmax, sum   float64
}

// TestDecodeDualPolAndVelocityMatchPyART decodes one real product of each code
// #48 adds and compares it with what Py-ART reads from the same file: the
// codes 154 (super-resolution velocity, m/s), 159 (differential reflectivity,
// dB) and 161 (correlation coefficient, unitless).
func TestDecodeDualPolAndVelocityMatchPyART(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		want    pyartStats
	}{
		{"hgx_n0g.nids", pyartStats{154, 720, 1200, 250, 0.5, 153438, -53.5, 63.0, 976911.0}},
		{"hgx_n0c.nids", pyartStats{161, 360, 1200, 250, 0.5, 133107, 0.2083333283662796, 1.0516666173934937, 117176.91832131147}},
		{"hgx_n0x.nids", pyartStats{159, 360, 1200, 250, 0.5, 133107, -7.875, 7.9375, 125318.0}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			p, err := Decode(t.Context(), readFixture(t, tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			got := pyartStats{code: p.Code, rays: len(p.Radials), gates: p.NGates, spacing: p.GateSpacingM, elev: p.Elevation}
			got.vmin, got.vmax = math.Inf(1), math.Inf(-1)
			for _, r := range p.Radials {
				for _, v := range r.Values {
					if math.IsNaN(float64(v)) {
						continue
					}
					got.valid++
					got.vmin, got.vmax = min(got.vmin, float64(v)), max(got.vmax, float64(v))
					got.sum += float64(v)
				}
			}
			// The sum is over float32 values; Py-ART sums the same float32s
			// widened, in another order.
			if math.Abs(got.sum-tc.want.sum) <= 1e-6*math.Abs(tc.want.sum) {
				got.sum = tc.want.sum
			}
			if got != tc.want {
				t.Errorf("decoded %+v\nwant    %+v", got, tc.want)
			}
		})
	}
}

// withScale rewrites the Scale float (halfwords 31-32) of a code 159 or 161
// file whose symbology is compressed, so the header is plain bytes.
func withScale(t *testing.T, raw []byte, scale float32) []byte {
	t.Helper()
	i := bytes.Index(raw, []byte("\r\r\n"))
	i = i + 3 + bytes.Index(raw[i+3:], []byte("\r\r\n")) + 3
	out := bytes.Clone(raw)
	binary.BigEndian.PutUint32(out[i+msgHeaderLen+42:], math.Float32bits(scale))
	return out
}

// A Scale of zero, or one that is not finite, would turn every level into an
// infinity or NaN; such a file is refused rather than decoded.
func TestUnusableScaleIsDecodeFailed(t *testing.T) {
	for _, name := range []string{"hgx_n0c.nids", "hgx_n0x.nids"} {
		raw := readFixture(t, name)
		for _, scale := range []float32{0, float32(math.Inf(1)), float32(math.NaN())} {
			_, err := Decode(t.Context(), withScale(t, raw, scale))
			requireDecodeFailed(t, err)
		}
	}
}
