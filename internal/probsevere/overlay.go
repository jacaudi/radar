package probsevere

import (
	"context"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
)

const (
	// Window is how much older than the scan its ProbSevere file may be:
	// 20 minutes, as the storm tracks' NST may be (owner, issue #50,
	// 2026-12-12). Files are timed every 115-129 s. On a quiet night they
	// reach the bucket a median 105 s later, 376 s at worst (936 files,
	// 2026-12-11/12), but on a busy day the feed falls behind: at 22Z on
	// 2026-06-25 the median was 277 s and the worst 1144 s (19 minutes), and
	// 11 of 30 files came more than 8 minutes late. An 8-minute window would
	// have left a live scan without the overlay 16-24% of that evening, in
	// 14-22 minute gaps; 20 minutes covers the worst delay seen.
	Window = 20 * time.Minute
	// KeepFiles is how many decoded files are kept, the newest by valid
	// time: one national file serves every site, and scans of different
	// sites match files a cycle or two apart.
	KeepFiles = 3
	// fetchTimeout bounds one shared download, which no caller's deadline
	// ends: the discovery deadline, as an S3 listing has.
	fetchTimeout = 30 * time.Second

	sourceName  = "mrms"
	productName = "PROBSEVERE"
	keyRoot     = "ProbSevere/"
	namePrefix  = "MRMS_PROBSEVERE_"
	keyTimeFmt  = "20060102_150405"
	dayFmt      = "20060102"
)

// bucket is what Overlay needs of the MRMS bucket; *s3.Client provides it.
type bucket interface {
	List(ctx context.Context, prefix, delimiter string) ([]s3.Object, []string, error)
	Get(ctx context.Context, key string) ([]byte, error)
}

// Overlay is the prob_severe overlay: the ProbSevere file of a scan's time
// drawn over a scan of any site, source or product (issue #50). It is one
// pipeline.Overlay serving scan.OverlayProbSevere.
type Overlay struct {
	b     bucket
	group singleflight.Group

	mu    sync.Mutex
	files []kept // at most KeepFiles, any order
}

type kept struct {
	key string
	f   *File
}

// New returns the overlay reading the MRMS bucket c (noaa-mrms-pds).
func New(c *s3.Client) *Overlay { return newOverlay(c) }

func newOverlay(b bucket) *Overlay { return &Overlay{b: b} }

// Key is the bucket key of the file timed t.
func Key(t time.Time) string {
	t = t.UTC()
	return keyRoot + t.Format(dayFmt) + "/" + namePrefix + t.Format(keyTimeFmt) + ".json"
}

// Match returns the file to draw over ref: the newest whose time (its key's,
// which is its validTime) is at or before the scan's start and at most
// Window earlier, or nil when there is none. It lists one hour prefix at a
// time, so it never reads a whole day's listing. The answer depends only on
// ref's site and ScanTime, as pipeline.Overlay requires; the site only
// travels in the ref.
func (o *Overlay) Match(ctx context.Context, ref scan.Ref) (*scan.Ref, error) {
	to := ref.ScanTime.UTC()
	from := to.Add(-Window)
	var (
		best  *s3.Object
		bestT time.Time
	)
	for h := from.Truncate(time.Hour); !h.After(to); h = h.Add(time.Hour) {
		objs, _, err := o.b.List(ctx, keyRoot+h.Format(dayFmt)+"/"+namePrefix+h.Format("20060102_15"), "")
		if err != nil {
			return nil, err
		}
		for i, obj := range objs {
			t, ok := keyTime(obj.Key)
			if !ok || t.Before(from) || t.After(to) {
				continue
			}
			if best == nil || t.After(bestT) {
				best, bestT = &objs[i], t
			}
		}
	}
	if best == nil {
		return nil, nil //nolint:nilnil // nil means no file in the window
	}
	if best.Size > maxFileBytes {
		return nil, malformed("%s is %d bytes, more than %d", best.Key, best.Size, maxFileBytes)
	}
	return &scan.Ref{
		Source: sourceName, Site: ref.Site, Product: productName, RequestedProduct: productName,
		Identity: best.Key, ScanTime: bestT, UploadedAt: best.LastModified, Complete: true,
		Locator: []string{best.Key},
	}, nil
}

// keyTime parses the time in a file's key; ok is false for any other key.
func keyTime(key string) (time.Time, bool) {
	name, ok := strings.CutPrefix(path.Base(key), namePrefix)
	if !ok {
		return time.Time{}, false
	}
	stamp, ok := strings.CutSuffix(name, ".json")
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(keyTimeFmt, stamp)
	return t, err == nil
}

// Load reads the matched file into dst.ProbSevere and returns one status per
// name. Each file is downloaded and decoded once however many sites and
// requests ask for it together, and the KeepFiles newest stay decoded. The
// objects are shared; the counts are each load's own.
func (o *Overlay) Load(ctx context.Context, m scan.Ref, names []string, dst *scan.Overlays) ([]scan.OverlayStatus, error) {
	f, err := o.file(ctx, m.Identity)
	if err != nil {
		return nil, err
	}
	ps := &scan.ProbSevere{ValidTime: f.ValidTime, Product: f.Product, Objects: f.Objects}
	dst.ProbSevere = ps
	sts := make([]scan.OverlayStatus, len(names))
	for i, n := range names {
		sts[i] = scan.ProbSevereStatus(n, ps.ValidTime, ps.Product, &ps.InView, &ps.Shown)
	}
	return sts, nil
}

// file is the decoded file at key: a kept one, or one download shared by
// every caller asking for it at once. The download runs under its own
// deadline, never the first caller's, so one request's deadline cannot fail
// another's.
func (o *Overlay) file(ctx context.Context, key string) (*File, error) {
	if f := o.cached(key); f != nil {
		return f, nil
	}
	v, err, _ := o.group.Do(key, func() (any, error) {
		if f := o.cached(key); f != nil {
			return f, nil
		}
		// Every caller waits on this download, so the first one's deadline
		// must not end it for the others: it gets its own.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()
		raw, err := o.b.Get(fctx, key)
		if err != nil {
			return nil, err
		}
		f, err := Decode(raw)
		if err != nil {
			return nil, err
		}
		o.keep(key, f)
		return f, nil
	})
	if err != nil {
		return nil, err
	}
	f, _ := v.(*File)
	return f, nil
}

func (o *Overlay) cached(key string) *File {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, k := range o.files {
		if k.key == key {
			return k.f
		}
	}
	return nil
}

// keep stores f unless KeepFiles newer files are kept; it then replaces the
// oldest, so an at= scan's old file never pushes out the live ones.
func (o *Overlay) keep(key string, f *File) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.files) < KeepFiles {
		o.files = append(o.files, kept{key, f})
		return
	}
	oldest := 0
	for i, k := range o.files {
		if k.f.ValidTime.Before(o.files[oldest].f.ValidTime) {
			oldest = i
		}
	}
	if f.ValidTime.After(o.files[oldest].f.ValidTime) {
		o.files[oldest] = kept{key, f}
	}
}
