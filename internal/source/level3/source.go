package level3

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jacaudi/radar/internal/nexrad/nids"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

const (
	sourceName     = scan.SourceL3
	productN0B     = "N0B"
	productN0Q     = "N0Q"
	datePrefixFmt  = "2006_01_02"
	keyTimeFmt     = "2006_01_02_15_04_05"
	keyTimeFields  = 6 // YYYY MM DD HH MM SS, the trailing underscore-separated parts
	productsErrFmt = "product %q is not a Level III product"
)

// bucket is what Source needs of the Level III bucket; *s3.Client provides it.
type bucket interface {
	List(ctx context.Context, prefix, delimiter string) ([]s3.Object, []string, error)
	Get(ctx context.Context, key string) ([]byte, error)
}

// Source is the Level III source: discovery, download and decode of NIDS
// products.
type Source struct {
	b   bucket
	now func() time.Time // selects the two date prefixes
}

// New returns the Level III source reading from c. A nil c is usable for
// Decode only.
func New(c *s3.Client) *Source {
	if c == nil {
		return newSource(nil)
	}
	return newSource(c)
}

func newSource(b bucket) *Source { return &Source{b: b, now: time.Now} }

// Name is the source's identifier in refs and metadata.
func (*Source) Name() string { return sourceName }

// Products lists the products the source serves.
func (*Source) Products() []string { return []string{productN0B, productN0Q} }

// DefaultProduct is the product served when a request names none.
func (*Source) DefaultProduct() string { return productN0B }

// tiltCatalogue lists, per product, the keys of its tilts in order: tilt 1,
// the lowest, first (issue #47). Reflectivity's six tilts are one product
// code (153); in the VCPs in use on 2026-12-12 (12, 34, 35, 212, 215) they
// read 0.5°, 0.9°, 1.3°, 1.8°, 2.4° and 3.1°. A tilt here is the product's
// slot: VCPs 31 and 32 (not in use that day) make no NAB or NBB and put
// N1B-N3B at other angles, which elevation_deg then reports. A product
// without a row has one tilt, itself. A new product is a new row, not new
// logic.
func tiltCatalogue() map[string][]string {
	return map[string][]string{
		productN0B: {productN0B, "NAB", "N1B", "NBB", "N2B", "N3B"},
	}
}

// Tilts returns the keys of product's tilts, tilt 1 first, or nil when the
// source does not serve product. The pipeline lists and serves the key of the
// requested tilt as a product of its own.
func (s *Source) Tilts(product string) []string {
	if keys, ok := tiltCatalogue()[product]; ok {
		return keys
	}
	if slices.Contains(s.Products(), product) {
		return []string{product}
	}
	return nil
}

// tiltOf is the tilt of product key: its 1-based slot in its catalogue row,
// so the label follows what was served, however the request reached it. A
// product without a row is tilt 1.
func tiltOf(key string) int {
	for _, keys := range tiltCatalogue() {
		if i := slices.Index(keys, key); i >= 0 {
			return i + 1
		}
	}
	return 1
}

// checkProduct accepts a product the source serves and the key of any of its
// tilts.
func checkProduct(product string) error {
	for _, keys := range tiltCatalogue() {
		if slices.Contains(keys, product) {
			return nil
		}
	}
	if product != productN0B && product != productN0Q {
		return &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf(productsErrFmt, product)}
	}
	return nil
}

// Latest returns the newest scan of site, or nil when it has none. It is the
// last element of History by construction.
func (s *Source) Latest(ctx context.Context, site sites.Site, product string) (*scan.Ref, error) {
	refs, err := s.History(ctx, site, product, 1)
	if err != nil || len(refs) == 0 {
		return nil, err
	}
	return &refs[len(refs)-1], nil
}

// History returns the n newest scans of site, oldest first. It lists
// yesterday's UTC date prefix, then today's: keys embed the scan time
// zero-padded, so key order is chronological across both. A request for N0B
// never falls back to N0Q, so RequestedProduct always equals Product.
func (s *Source) History(ctx context.Context, site sites.Site, product string, n int) ([]scan.Ref, error) {
	if err := checkProduct(product); err != nil {
		return nil, err
	}
	if n < 1 {
		return nil, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("limit must be >= 1, got %d", n)}
	}
	now := s.now().UTC()
	var objs []s3.Object
	for _, day := range []time.Time{now.AddDate(0, 0, -1), now} {
		got, _, err := s.b.List(ctx, site.Code+"_"+product+"_"+day.Format(datePrefixFmt), "")
		if err != nil {
			return nil, err
		}
		objs = append(objs, got...)
	}
	slices.SortStableFunc(objs, func(a, b s3.Object) int { return strings.Compare(a.Key, b.Key) })
	objs = objs[max(0, len(objs)-n):]
	refs := make([]scan.Ref, len(objs))
	for i, o := range objs {
		refs[i] = refFor(site, product, o)
	}
	return refs, nil
}

// NewestIn returns the newest product of site whose key time lies in
// [from, to], or nil when there is none. It lists each UTC day of the window,
// oldest first; the ref is Superseded when a listed product is after to.
func (s *Source) NewestIn(ctx context.Context, site sites.Site, product string, from, to time.Time) (*scan.Ref, error) {
	if err := checkProduct(product); err != nil {
		return nil, err
	}
	if from.After(to) {
		return nil, nil //nolint:nilnil // nil means no product in the window
	}
	var (
		best  *s3.Object
		bestT time.Time
		later bool // the listing holds a product after to
	)
	last := to.UTC().Truncate(24 * time.Hour)
	for day := from.UTC().Truncate(24 * time.Hour); !day.After(last); day = day.AddDate(0, 0, 1) {
		objs, _, err := s.b.List(ctx, site.Code+"_"+product+"_"+day.Format(datePrefixFmt), "")
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			t := scanTimeFromKey(o.Key, o.LastModified)
			later = later || t.After(to)
			if t.Before(from) || t.After(to) {
				continue
			}
			if best == nil || t.After(bestT) {
				best, bestT = &o, t
			}
		}
	}
	if best == nil {
		return nil, nil //nolint:nilnil // nil means no product in the window
	}
	ref := refFor(site, product, *best)
	ref.Superseded = later
	return &ref, nil
}

// refFor is the ref of the NIDS object o.
func refFor(site sites.Site, product string, o s3.Object) scan.Ref {
	return scan.Ref{
		Source:           sourceName,
		Site:             site,
		Product:          product,
		RequestedProduct: product,
		Identity:         o.Key,
		ScanTime:         scanTimeFromKey(o.Key, o.LastModified),
		UploadedAt:       o.LastModified,
		Complete:         true, // a NIDS object is whole or absent
		Locator:          []string{o.Key},
	}
}

// scanTimeFromKey parses the SSS_PPP_YYYY_MM_DD_HH_MM_SS stamp of key (UTC);
// it returns fallback, the object's LastModified, when the key has none.
func scanTimeFromKey(key string, fallback time.Time) time.Time {
	parts := strings.Split(key, "_")
	if len(parts) < keyTimeFields+1 {
		return fallback
	}
	t, err := time.Parse(keyTimeFmt, strings.Join(parts[len(parts)-keyTimeFields:], "_"))
	if err != nil {
		return fallback
	}
	return t
}

// Download fetches the object ref points at.
func (s *Source) Download(ctx context.Context, ref scan.Ref) ([]byte, error) {
	if len(ref.Locator) != 1 {
		return nil, &scan.Error{Code: scan.Internal, Detail: "object download failed"}
	}
	return s.b.Get(ctx, ref.Locator[0])
}

// Decode turns a downloaded NIDS product into the sweep to render. Azimuth is
// each radial's start angle, as Py-ART's Level III reader reports it;
// Elevation is the product's elevation for every ray; ScanTime is the
// volume-scan start. REF is rays×gates, NaN-padded; RHO is nil.
func (*Source) Decode(ctx context.Context, raw []byte, ref scan.Ref) (*scan.DecodedScan, error) {
	p, err := nids.Decode(ctx, raw)
	if err != nil {
		return nil, err
	}
	rays := len(p.Radials)
	out := &scan.DecodedScan{
		Site:             ref.Site,
		Source:           sourceName,
		Product:          ref.Product,
		RequestedProduct: ref.RequestedProduct,
		ScanTime:         p.ScanTime.UTC(),
		UploadedAt:       ref.UploadedAt,
		ElevationDeg:     p.Elevation,
		Tilt:             tiltOf(ref.Product),
		VCP:              p.VCP,
		Complete:         ref.Complete,
		RadarLat:         p.Lat,
		RadarLon:         p.Lon,
		Azimuth:          make([]float64, rays),
		Elevation:        make([]float64, rays),
		FirstGateM:       p.FirstGateM,
		GateSpacingM:     p.GateSpacingM,
		NGates:           p.NGates,
		REF:              make([]float32, rays*p.NGates),
	}
	nan := float32(math.NaN())
	for i, r := range p.Radials {
		out.Azimuth[i], out.Elevation[i] = r.Start, p.Elevation
		row := out.REF[i*p.NGates : (i+1)*p.NGates]
		n := copy(row, r.Values)
		for j := n; j < len(row); j++ {
			row[j] = nan
		}
	}
	return out, nil
}
