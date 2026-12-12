package archive2

import (
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"runtime"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/jacaudi/radar/internal/scan"
)

const (
	volumeHeaderLen = 24
	ldmHeaderLen    = 4 // big-endian int32 length before each bzip2 stream
	gzipMagic       = "\x1f\x8b"
	volumeMagic     = "AR2V"
)

var (
	errNotArchive2 = errors.New("not a Level II volume")
	errNoRadials   = errors.New("no Message 31 radials")
)

// Decode reads a Level II volume or concatenated chunk set, gzip-wrapped or
// raw. A structural failure is a *scan.Error with code decode_failed; a
// cancelled ctx returns ctx.Err().
func Decode(ctx context.Context, raw []byte) (*Volume, error) {
	return decodeWith(ctx, raw, defaultLimits())
}

// decodeWith is Decode under the given budgets.
func decodeWith(ctx context.Context, raw []byte, l limits) (*Volume, error) {
	v, err := decodeBudget(ctx, raw, newBudget(l))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, decodeFailed(err)
	}
	return v, nil
}

// decodeBudget decodes raw, charging every inflated byte and decoded gate to b.
func decodeBudget(ctx context.Context, raw []byte, b *budget) (*Volume, error) {
	return loadVolume(ctx, raw, b, decodeOptions{}, 0)
}

// decodeOptions are test hooks; the zero value is what production uses.
type decodeOptions struct {
	// onRecord is called once per LDM record decompressed, from the worker
	// that did it.
	onRecord func()
}

// loadVolume unpacks raw's records and assembles them. With stopTilt set (1
// is the lowest) it stops once the last cut at that tilt of the VCP is
// complete, so the volume then holds only the sweeps read; 0 reads them all.
func loadVolume(ctx context.Context, raw []byte, b *budget, opts decodeOptions, stopTilt int) (*Volume, error) {
	data, err := inflate(raw, b)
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
		last    int // elevation number of the last cut at stopTilt; 0 until Message 5 is read
	)
	err = unpack(ctx, recs, b, opts, func(r records) bool {
		radials = append(radials, r.radials...)
		if pattern == nil && r.vcp != nil {
			pattern = r.vcp
			last = lastCutOfTilt(pattern.angles, stopTilt)
		}
		// A tilt the VCP does not have: the first radials are enough to
		// assemble the volume that says so.
		if stopTilt > 0 && pattern != nil && last == 0 && len(radials) > 0 {
			return true
		}
		return last > 0 && slices.ContainsFunc(r.radials, func(x radial) bool { return x.elevationNumber > last })
	})
	if err != nil {
		return nil, err
	}
	return assemble(radials, pattern)
}

// result is what one worker made of one LDM record.
type result struct {
	recs records
	err  error
}

// unpack decompresses and parses the records on up to GOMAXPROCS workers and
// hands them to visit in file order, until visit returns true or the records
// end. At most that many records are unpacked ahead of the one being visited,
// so stopping early leaves little wasted work. The first error in file order
// is returned; workers still running are waited for.
func unpack(ctx context.Context, recs [][]byte, b *budget, opts decodeOptions, visit func(records) bool) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	var g errgroup.Group
	window := max(runtime.GOMAXPROCS(0), 1)
	g.SetLimit(window)
	defer func() {
		cancel()
		// The workers return nil (their results travel on channels), so this
		// only waits for them.
		if werr := g.Wait(); err == nil {
			err = werr
		}
	}()

	var (
		pending []chan result // in file order, at most window long
		next    int
	)
	launch := func() {
		for next < len(recs) && len(pending) < window {
			ch, rec := make(chan result, 1), recs[next]
			next++
			pending = append(pending, ch)
			g.Go(func() error { // a free slot is guaranteed: pending <= window
				recs, err := unpackRecord(ctx, rec, b, opts)
				ch <- result{recs, err}
				return nil
			})
		}
	}
	for launch(); len(pending) > 0; launch() {
		res := <-pending[0]
		pending = pending[1:]
		if err := ctx.Err(); err != nil {
			return err
		}
		if res.err != nil {
			return res.err
		}
		if visit(res.recs) {
			return nil
		}
	}
	return nil
}

// unpackRecord inflates one record and parses its messages.
func unpackRecord(ctx context.Context, rec []byte, b *budget, opts decodeOptions) (records, error) {
	if err := ctx.Err(); err != nil {
		return records{}, err
	}
	buf, err := decompressRecord(rec, b)
	if err != nil {
		return records{}, err
	}
	if opts.onRecord != nil {
		opts.onRecord()
	}
	return parseMessages(ctx, buf, b)
}

// inflate gunzips raw when it is gzip, else returns it unchanged. The output
// is charged to b.
func inflate(raw []byte, b *budget) ([]byte, error) {
	if !bytes.HasPrefix(raw, []byte(gzipMagic)) {
		return raw, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return readCharged(zr, b)
}

// readChunk is how many bytes a reader reserves from the budget at a time.
const readChunk = 1 << 20

// readCharged reads r to its end and charges what it read. It reserves a
// chunk before reading it and gives back what the stream did not fill, so the
// readers sharing b together never hold more than the budget, even when they
// run concurrently. The budget is exceeded only if the stream has more to
// give once it is full; a reader may also fail while others' unused
// reservations (under readChunk each) still sit on the last of the budget.
// The chunks are joined once at the end, so a long stream is copied once, not
// at every growth.
func readCharged(r io.Reader, b *budget) ([]byte, error) {
	var chunks [][]byte
	for {
		got := int(b.reserveInflated(readChunk))
		if got == 0 {
			// Budget full: fine only if the stream is also at its end.
			var probe [1]byte
			switch n, err := r.Read(probe[:]); {
			case n > 0:
				return nil, errInflatedBudget
			case errors.Is(err, io.EOF):
				return slices.Concat(chunks...), nil
			case err != nil:
				return nil, err
			}
			continue // a reader may return 0, nil; ask again
		}
		chunk := make([]byte, got)
		n, eof, err := fill(r, chunk)
		chunks = append(chunks, chunk[:n])
		b.refundInflated(int64(got - n))
		if err != nil {
			return nil, err
		}
		if eof {
			return slices.Concat(chunks...), nil
		}
	}
}

// fill reads r into buf until buf is full or r ends, and says which.
func fill(r io.Reader, buf []byte) (n int, eof bool, err error) {
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if errors.Is(err, io.EOF) {
			return n, true, nil
		}
		if err != nil {
			return n, false, err
		}
	}
	return n, false, nil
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

// decompressRecord inflates one LDM record's bzip2 stream, charging b.
func decompressRecord(rec []byte, b *budget) ([]byte, error) {
	out, err := readCharged(bzip2.NewReader(bytes.NewReader(rec)), b)
	if err != nil {
		return nil, fmt.Errorf("bunzip record: %w", err)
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
