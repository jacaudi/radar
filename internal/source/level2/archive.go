package level2

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

const (
	// archiveStampLayout is the stamp in an archive volume's base name,
	// <ICAO>20261130_161708_V06.
	archiveStampLayout = "20060102_150405"
	// archiveDayLayout is the day prefix of the archive bucket, YYYY/MM/DD/.
	archiveDayLayout = "2006/01/02/"
	mdmSuffix        = "_MDM"
	notConfigured    = "the Level II archive is not configured"
)

// archiveVolume is the key that stands for one volume stamp.
type archiveVolume struct {
	t   time.Time
	obj s3.Object
}

// NewestIn returns the newest archived volume of site whose start lies in
// [from, to], or nil when there is none. It lists each UTC day of the window,
// oldest first; the ref is Superseded when a listed volume started after to.
func (s *Source) NewestIn(ctx context.Context, site sites.Site, product string, from, to time.Time) (*scan.Ref, error) {
	if err := checkProduct(product); err != nil {
		return nil, err
	}
	if s.archive == nil {
		return nil, &scan.Error{Code: scan.Internal, Detail: notConfigured}
	}
	if from.After(to) {
		return nil, nil //nolint:nilnil // nil means no volume in the window
	}
	var (
		best  *archiveVolume
		later bool // the listing holds a volume after to
	)
	last := to.UTC().Truncate(24 * time.Hour)
	for day := from.UTC().Truncate(24 * time.Hour); !day.After(last); day = day.AddDate(0, 0, 1) {
		objs, _, err := s.archive.List(ctx, day.Format(archiveDayLayout)+site.ICAO+"/", "")
		if err != nil {
			return nil, err
		}
		for _, v := range archiveVolumes(objs, site.ICAO) {
			later = later || v.t.After(to)
			if v.t.Before(from) || v.t.After(to) {
				continue
			}
			if best == nil || v.t.After(best.t) {
				best = &v
			}
		}
	}
	if best == nil {
		return nil, nil //nolint:nilnil // nil means no volume in the window
	}
	return &scan.Ref{
		Source:           sourceName,
		Site:             site,
		Product:          productL2,
		RequestedProduct: productL2,
		Identity:         best.t.Format(stampLayout),
		ScanTime:         best.t,
		UploadedAt:       best.obj.LastModified,
		Locator:          []string{best.obj.Key},
		Archive:          true,
		Superseded:       later,
	}, nil
}

// archiveVolumes keeps one key per volume stamp of icao: the key whose suffix
// is _Vnn wins, otherwise the first in key order. _MDM keys and base names
// that are not <icao><stamp><suffix> are skipped.
func archiveVolumes(objs []s3.Object, icao string) []archiveVolume {
	objs = slices.Clone(objs)
	slices.SortStableFunc(objs, func(a, b s3.Object) int { return strings.Compare(a.Key, b.Key) })
	var (
		out       []archiveVolume
		preferred []bool
	)
	index := map[time.Time]int{}
	for _, o := range objs {
		t, suffix, ok := parseArchiveKey(o.Key, icao)
		if !ok {
			continue
		}
		i, seen := index[t]
		switch {
		case !seen:
			index[t] = len(out)
			out = append(out, archiveVolume{t: t, obj: o})
			preferred = append(preferred, isVersionSuffix(suffix))
		case !preferred[i] && isVersionSuffix(suffix):
			out[i].obj, preferred[i] = o, true
		}
	}
	return out
}

// parseArchiveKey splits a volume key's base name into its UTC stamp and the
// suffix after it.
func parseArchiveKey(key, icao string) (time.Time, string, bool) {
	rest, ok := strings.CutPrefix(baseName(key), icao)
	if !ok || len(rest) < len(archiveStampLayout) {
		return time.Time{}, "", false
	}
	t, err := time.Parse(archiveStampLayout, rest[:len(archiveStampLayout)])
	if err != nil {
		return time.Time{}, "", false
	}
	suffix := rest[len(archiveStampLayout):]
	if strings.HasSuffix(suffix, mdmSuffix) {
		return time.Time{}, "", false
	}
	return t.UTC(), suffix, true
}

// isVersionSuffix reports whether suffix is exactly _V and two ASCII digits.
func isVersionSuffix(suffix string) bool {
	return len(suffix) == 4 && suffix[:2] == "_V" && isDigit(suffix[2]) && isDigit(suffix[3])
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }
