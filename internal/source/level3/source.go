package level3

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jacaudi/radar/internal/catalog"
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

// served is one product the source serves: its name in the product query
// parameter, the NWS keys its tilts are listed under
// (SSS_<key>_YYYY_MM_DD_HH_MM_SS), tilt 1 first, and the message code its
// files carry (ICD 2620001 table III).
type served struct {
	name string
	keys []string
	code int
}

// catalogue lists the served products in the order Products reports them,
// each with its tilts in order: tilt 1, the lowest, first (issue #47).
// Reflectivity is named by its key; the others by their catalog package name,
// the same on both sources (issue #48). Reflectivity's six tilts are one
// product code (153); in the VCPs in use on 2026-12-12 (12, 34, 35, 212, 215)
// they read 0.5°, 0.9°, 1.3°, 1.8°, 2.4° and 3.1°. A tilt here is the
// product's slot: VCPs 31 and 32 (not in use that day) make no NA or NB
// products and put N1-N3 at other angles, which elevation_deg then reports.
// Super-resolution velocity is published for the three lowest slots only
// (N0G, NAG, N1G; the bucket on 2026-12-12). A new product is a new row, not
// new logic.
//
//nolint:gochecknoglobals // an immutable product table; a pure var expression (go-standards §5.4)
var catalogue = []served{
	{productN0B, []string{productN0B, "NAB", "N1B", "NBB", "N2B", "N3B"}, nids.CodeN0B},
	{productN0Q, []string{productN0Q}, nids.CodeN0Q},
	{catalog.Velocity, []string{"N0G", "NAG", "N1G"}, nids.CodeN0G},
	{catalog.CorrelationCoefficient, []string{"N0C", "NAC", "N1C", "NBC", "N2C", "N3C"}, nids.CodeN0C},
	{catalog.DifferentialReflectivity, []string{"N0X", "NAX", "N1X", "NBX", "N2X", "N3X"}, nids.CodeN0X},
}

// Products lists the products the source serves.
func (*Source) Products() []string {
	out := make([]string, len(catalogue))
	for i := range catalogue {
		out[i] = catalogue[i].name
	}
	return out
}

// DefaultProduct is the product served when a request names none.
func (*Source) DefaultProduct() string { return productN0B }

// Tilts returns the keys of product's tilts, tilt 1 first, or nil when the
// source does not serve product. The pipeline lists the key of the requested
// tilt as a product of its own.
func (*Source) Tilts(product string) []string {
	if p, ok := lookup(product); ok {
		return slices.Clone(p.keys)
	}
	return nil
}

// lookup returns the catalogue entry of the product named name.
func lookup(name string) (served, bool) {
	i := slices.IndexFunc(catalogue, func(p served) bool { return p.name == name })
	if i < 0 {
		return served{}, false
	}
	return catalogue[i], true
}

// resolve takes what the pipeline lists, a product's name or the key of one
// of its tilts, to the key to list and the name to report as requested: the
// catalog package name for a catalog product at any tilt (velocity at tilt 3
// is N1G asked as velocity), else the key itself, so a reflectivity tilt is
// its own product (N1B in both, issue #47).
func resolve(product string) (key, requested string, err error) {
	for _, p := range catalogue {
		k := ""
		switch {
		case p.name == product:
			k = p.keys[0]
		case slices.Contains(p.keys, product):
			k = product
		default:
			continue
		}
		if _, ok := catalog.Lookup(p.name); ok {
			return k, p.name, nil
		}
		return k, k, nil
	}
	return "", "", &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf(productsErrFmt, product)}
}

// rowOf returns the catalogue entry holding key and key's 1-based tilt in
// it; ok is false for a key of no row.
func rowOf(key string) (p served, tilt int, ok bool) {
	for _, p := range catalogue {
		if i := slices.Index(p.keys, key); i >= 0 {
			return p, i + 1, true
		}
	}
	return served{}, 0, false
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
// zero-padded, so key order is chronological across both. product is a
// product's name or one of its tilt keys (resolve); Product is the key listed
// (N0G for velocity) and RequestedProduct the name resolve reports. A request
// for N0B never falls back to N0Q.
func (s *Source) History(ctx context.Context, site sites.Site, product string, n int) ([]scan.Ref, error) {
	k, requested, err := resolve(product)
	if err != nil {
		return nil, err
	}
	if n < 1 {
		return nil, &scan.Error{Code: scan.Unsupported, Detail: fmt.Sprintf("limit must be >= 1, got %d", n)}
	}
	now := s.now().UTC()
	var objs []s3.Object
	for _, day := range []time.Time{now.AddDate(0, 0, -1), now} {
		got, _, err := s.b.List(ctx, site.Code+"_"+k+"_"+day.Format(datePrefixFmt), "")
		if err != nil {
			return nil, err
		}
		objs = append(objs, got...)
	}
	slices.SortStableFunc(objs, func(a, b s3.Object) int { return strings.Compare(a.Key, b.Key) })
	objs = objs[max(0, len(objs)-n):]
	refs := make([]scan.Ref, len(objs))
	for i, o := range objs {
		refs[i] = refFor(site, k, requested, o)
	}
	return refs, nil
}

// NewestIn returns the newest product of site whose key time lies in
// [from, to], or nil when there is none. It lists each UTC day of the window,
// oldest first; the ref is Superseded when a listed product is after to.
func (s *Source) NewestIn(ctx context.Context, site sites.Site, product string, from, to time.Time) (*scan.Ref, error) {
	k, requested, err := resolve(product)
	if err != nil {
		return nil, err
	}
	return s.newestIn(ctx, site, k, requested, from, to)
}

// newestIn is NewestIn for the product key k, asked for as requested, for any
// key: the storm-track overlay's NST included, which the source does not
// serve as a scan.
func (s *Source) newestIn(ctx context.Context, site sites.Site, k, requested string, from, to time.Time) (*scan.Ref, error) {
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
		objs, _, err := s.b.List(ctx, site.Code+"_"+k+"_"+day.Format(datePrefixFmt), "")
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
	ref := refFor(site, k, requested, *best)
	ref.Superseded = later
	return &ref, nil
}

// codeMatches reports whether a file of message code may be served for ref:
// the code of the catalogue row its served key (or else its requested name)
// belongs to; either reflectivity code when it names neither (a ref built
// without a product, as some callers of Decode do).
func codeMatches(ref scan.Ref, code int) bool {
	if p, _, ok := rowOf(ref.Product); ok {
		return p.code == code
	}
	if p, ok := lookup(ref.RequestedProduct); ok {
		return p.code == code
	}
	return code == nids.CodeN0B || code == nids.CodeN0Q
}

// tiltOf is the tilt of product key: its 1-based slot in its catalogue row,
// so the label follows what was served, however the request reached it. A
// key of no row is tilt 1.
func tiltOf(key string) int {
	if _, tilt, ok := rowOf(key); ok {
		return tilt
	}
	return 1
}

// refFor is the ref of the NIDS object o, listed under key for the product
// requested: Product is the key that was served.
func refFor(site sites.Site, key, requested string, o s3.Object) scan.Ref {
	return scan.Ref{
		Source:           sourceName,
		Site:             site,
		Product:          key,
		RequestedProduct: requested,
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
// volume-scan start. REF is rays×gates, NaN-padded, in the product's unit
// (velocity in knots); RHO is nil. A file whose code is not the requested
// product's is decode_failed; with no requested product, any reflectivity
// code is accepted.
func (*Source) Decode(ctx context.Context, raw []byte, ref scan.Ref) (*scan.DecodedScan, error) {
	p, err := nids.Decode(ctx, raw)
	if err != nil {
		return nil, err
	}
	if !codeMatches(ref, p.Code) {
		return nil, &scan.Error{Code: scan.DecodeFailed, Detail: fmt.Sprintf("Level III product code %d is not %s", p.Code, cmp.Or(ref.Product, ref.RequestedProduct))}
	}
	convert := func(v float32) float32 { return v }
	if spec, ok := catalog.Lookup(ref.RequestedProduct); ok {
		convert = spec.FromSource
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
		n := min(len(row), len(r.Values))
		for j, v := range r.Values[:n] {
			row[j] = convert(v)
		}
		for j := n; j < len(row); j++ {
			row[j] = nan
		}
	}
	return out, nil
}
