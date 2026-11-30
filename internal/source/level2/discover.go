package level2

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/jacaudi/radar"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
)

// Values of scan.Ref.Fallback set by Latest.
const (
	FallbackRotation = "rotation" // the sampled search could not trust the ring
	FallbackStale    = "stale"    // the sampled answer was too old to trust
)

const (
	sampleCount  = 32 // slots sampled per round; also the batch size
	maxSlot      = 999
	staleAfter   = 20 * time.Minute
	stampLen     = len("YYYYMMDD-HHMMSS")
	stampLayout  = "20060102-150405"
	productL2    = "base_reflectivity"
	sourceName   = "l2"
	headerSuffix = "-S"
	endSuffix    = "-E"
)

// Lister lists one prefix of the chunks bucket, following continuation
// tokens. With a delimiter it also returns the common prefixes.
type Lister interface {
	List(ctx context.Context, prefix, delimiter string) ([]s3.Object, []string, error)
}

// volume is the winning stamp of one slot: the chunks of its largest
// YYYYMMDD-HHMMSS prefix, in key order (level2.py:history).
type volume struct {
	stamp string
	objs  []s3.Object
	slot  int // the slot it was listed from; set by listSlots
}

// headerOnly is level2.py:has_started_only: nothing but a -S chunk.
func (v *volume) headerOnly() bool {
	return !slices.ContainsFunc(v.objs, func(o s3.Object) bool {
		return !strings.HasSuffix(o.Key, headerSuffix)
	})
}

func (v *volume) uploaded() time.Time {
	var latest time.Time
	for _, o := range v.objs {
		if o.LastModified.After(latest) {
			latest = o.LastModified
		}
	}
	return latest
}

func baseName(key string) string { return key[strings.LastIndexByte(key, '/')+1:] }

// winningVolume applies the per-slot rule of level2.py:history: the stamp of
// the last key in key order wins, and only that stamp's chunks are served.
func winningVolume(objs []s3.Object) *volume {
	if len(objs) == 0 {
		return nil
	}
	objs = slices.Clone(objs)
	slices.SortStableFunc(objs, func(a, b s3.Object) int { return strings.Compare(a.Key, b.Key) })
	stamp := baseName(objs[len(objs)-1].Key)
	stamp = stamp[:min(len(stamp), stampLen)]
	return &volume{
		stamp: stamp,
		objs: slices.DeleteFunc(objs, func(o s3.Object) bool {
			return !strings.HasPrefix(baseName(o.Key), stamp)
		}),
	}
}

// Latest returns the newest Level II volume of site, or nil when the site has
// none. Ref.Fallback is "" for the sampled search, FallbackRotation or
// FallbackStale when it listed every slot instead. now is the freshness
// guard's clock.
func Latest(ctx context.Context, l Lister, site radar.Site, now time.Time) (*scan.Ref, error) {
	f, err := locate(ctx, l, site, now)
	if err != nil || f == nil {
		return nil, err
	}
	return refFor(site, f.vol, f.fallback)
}

// found is the outcome of the newest-volume search: the volume, the fallback
// the search took ("" for none) and the populated ring it searched.
type found struct {
	vol      *volume
	fallback string
	ring     []int
	s        searcher
}

// locate runs the whole search of Latest, freshness guard included. It
// returns nil when the site has no scan.
func locate(ctx context.Context, l Lister, site radar.Site, now time.Time) (*found, error) {
	s := searcher{l: l, icao: site.ICAO}
	_, prefixes, err := l.List(ctx, site.ICAO+"/", "/")
	if err != nil {
		return nil, err
	}
	ring := parseSlots(prefixes, site.ICAO)
	if len(ring) == 0 {
		return nil, nil //nolint:nilnil // nil means the site has no scan
	}
	v, fallback, err := s.newest(ctx, ring)
	if err != nil {
		return nil, err
	}
	if fallback == "" && v != nil && v.uploaded().Before(now.Add(-staleAfter)) {
		fallback = FallbackStale
		if v, err = s.fanOut(ctx, ring); err != nil {
			return nil, err
		}
	}
	if v == nil {
		return nil, nil //nolint:nilnil // nil means the site has no scan
	}
	return &found{vol: v, fallback: fallback, ring: ring, s: s}, nil
}

// parseSlots turns the delimiter LIST's common prefixes ("KTLX/", "KTLX/1/",
// "KTLX/10/", …, in lexical order, possibly the query prefix itself) into the
// populated slots in ring order. Anything that is not a canonical slot number
// in 0..999 is discarded.
func parseSlots(prefixes []string, icao string) []int {
	var slots []int
	for _, p := range prefixes {
		rest, ok := strings.CutPrefix(p, icao+"/")
		if !ok {
			continue
		}
		rest, ok = strings.CutSuffix(rest, "/")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(rest)
		if err != nil || n < 0 || n > maxSlot || strconv.Itoa(n) != rest {
			continue
		}
		slots = append(slots, n)
	}
	slices.Sort(slots)
	return slices.Compact(slots)
}

type searcher struct {
	l    Lister
	icao string
}

// listSlots LISTs the slots concurrently (at most sampleCount in flight); an
// empty slot yields a nil volume.
func (s searcher) listSlots(ctx context.Context, slots []int) ([]*volume, error) {
	vols := make([]*volume, len(slots))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(sampleCount)
	for i, slot := range slots {
		g.Go(func() error {
			objs, _, err := s.l.List(gctx, s.icao+"/"+strconv.Itoa(slot)+"/", "")
			vols[i] = winningVolume(objs)
			if vols[i] != nil {
				vols[i].slot = slot
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return vols, nil
}

// fanOut is the old search: one LIST per populated slot, then level2.py's
// ranking, the newest non-header-only volume (or the newest header-only one
// when nothing else exists).
func (s searcher) fanOut(ctx context.Context, ring []int) (*volume, error) {
	ranked, err := s.ranked(ctx, ring)
	if err != nil || len(ranked) == 0 {
		return nil, err
	}
	return ranked[len(ranked)-1], nil
}

// ranked LISTs every slot of ring and returns level2.py:history's ranking,
// oldest first: the non-header-only volumes, or all of them when nothing else
// exists, stably sorted by stamp.
func (s searcher) ranked(ctx context.Context, ring []int) ([]*volume, error) {
	vols, err := s.listSlots(ctx, ring)
	if err != nil {
		return nil, err
	}
	vols = slices.DeleteFunc(vols, func(v *volume) bool { return v == nil })
	if usable := slices.DeleteFunc(slices.Clone(vols), (*volume).headerOnly); len(usable) > 0 {
		vols = usable
	}
	slices.SortStableFunc(vols, func(a, b *volume) int { return strings.Compare(a.stamp, b.stamp) })
	return vols, nil
}

// sample is one non-empty sampled slot: its position in the current interval.
type sample struct {
	pos int
	vol *volume
}

// newest runs design §6.2 steps 2–5 and returns the volume with the
// fallback it took ("" for none). It returns a nil volume only for a ring
// whose every slot is empty.
func (s searcher) newest(ctx context.Context, ring []int) (*volume, string, error) {
	interval := ring
	for round := 1; ; round++ {
		if len(interval) <= sampleCount {
			return s.newestIn(ctx, ring, interval)
		}
		samples, err := s.sample(ctx, interval)
		if err != nil {
			return nil, "", err
		}
		best := 0
		for i, sm := range samples {
			if sm.vol.stamp >= samples[best].vol.stamp {
				best = i
			}
		}
		next := narrow(interval, samples, best)
		if len(samples) == 0 || (round == 1 && !singleDescentAt(samples, best)) || len(next) >= len(interval) {
			return s.fallback(ctx, ring, FallbackRotation)
		}
		interval = next
	}
}

// sample LISTs the slots at ⌊k·|I|/32⌋ and drops the empty ones.
func (s searcher) sample(ctx context.Context, interval []int) ([]sample, error) {
	pos := make([]int, sampleCount)
	slots := make([]int, sampleCount)
	for k := range sampleCount {
		pos[k] = k * len(interval) / sampleCount
		slots[k] = interval[pos[k]]
	}
	vols, err := s.listSlots(ctx, slots)
	if err != nil {
		return nil, err
	}
	var samples []sample
	for k, v := range vols {
		if v != nil {
			samples = append(samples, sample{pos[k], v})
		}
	}
	return samples, nil
}

// narrow is the circular interval [s_best, s_best+1) of the current one.
func narrow(interval []int, samples []sample, best int) []int {
	if len(samples) == 0 {
		return interval
	}
	lo, hi := samples[best].pos, samples[(best+1)%len(samples)].pos
	if hi > lo {
		return interval[lo:hi]
	}
	return append(slices.Clone(interval[lo:]), interval[:hi]...)
}

// singleDescentAt reports whether the samples, walked circularly, descend
// exactly once and at best → best+1: a ring holding one run.
func singleDescentAt(samples []sample, best int) bool {
	descents, at := 0, -1
	for i, sm := range samples {
		if samples[(i+1)%len(samples)].vol.stamp < sm.vol.stamp {
			descents++
			at = i
		}
	}
	return descents == 1 && at == best
}

func (s searcher) fallback(ctx context.Context, ring []int, reason string) (*volume, string, error) {
	v, err := s.fanOut(ctx, ring)
	return v, reason, err
}

// newestIn LISTs every slot of the final interval, takes its newest stamp,
// and when that set is header-only walks back through the ring (step 5).
func (s searcher) newestIn(ctx context.Context, ring, interval []int) (*volume, string, error) {
	vols, err := s.listSlots(ctx, interval)
	if err != nil {
		return nil, "", err
	}
	known := make(map[int]*volume, len(interval))
	var top *volume
	topSlot := -1
	for i, v := range vols {
		known[interval[i]] = v
		if v != nil && (top == nil || v.stamp >= top.stamp) {
			top, topSlot = v, interval[i]
		}
	}
	if top == nil {
		return s.fallback(ctx, ring, FallbackRotation)
	}
	if !top.headerOnly() {
		return top, "", nil
	}
	usable, err := s.walkBack(ctx, ring, known, topSlot)
	if err != nil {
		return nil, "", err
	}
	if usable == nil {
		return top, "", nil // nothing but header-only sets exists
	}
	return usable, "", nil
}

// walkBack goes backwards through the ring from slot, in batches of 32, and
// returns the newest usable volume of the first batch that holds one.
func (s searcher) walkBack(ctx context.Context, ring []int, known map[int]*volume, from int) (*volume, error) {
	start, _ := slices.BinarySearch(ring, from)
	n := len(ring)
	for done := 1; done < n; {
		var batch []int
		for ; done < n && len(batch) < sampleCount; done++ {
			batch = append(batch, ring[((start-done)%n+n)%n])
		}
		var missing []int
		for _, slot := range batch {
			if _, ok := known[slot]; !ok {
				missing = append(missing, slot)
			}
		}
		vols, err := s.listSlots(ctx, missing)
		if err != nil {
			return nil, err
		}
		for i, slot := range missing {
			known[slot] = vols[i]
		}
		var best *volume
		for _, slot := range batch {
			if v := known[slot]; v != nil && !v.headerOnly() && (best == nil || v.stamp > best.stamp) {
				best = v
			}
		}
		if best != nil {
			return best, nil
		}
	}
	return nil, nil //nolint:nilnil // nil means the ring holds no usable volume
}

// refFor is level2.py:_ref_for.
func refFor(site radar.Site, v *volume, fallback string) (*scan.Ref, error) {
	scanTime, err := time.Parse(stampLayout, v.stamp)
	if err != nil {
		return nil, &scan.Error{Code: scan.Internal, Detail: "unparseable volume timestamp", Err: err}
	}
	locator := make([]string, len(v.objs))
	for i, o := range v.objs {
		locator[i] = o.Key
	}
	slices.Sort(locator)
	return &scan.Ref{
		Source:           sourceName,
		Site:             site,
		Product:          productL2,
		RequestedProduct: productL2,
		Identity:         v.stamp,
		ScanTime:         scanTime.UTC(),
		UploadedAt:       v.uploaded(),
		Complete:         slices.ContainsFunc(v.objs, func(o s3.Object) bool { return strings.HasSuffix(o.Key, endSuffix) }),
		Locator:          locator,
		Fallback:         fallback,
	}, nil
}
