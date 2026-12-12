package radarclient

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Source selects Level II volume chunks or Level III NIDS products. The wire
// is case-sensitive (?source=L2 returns 400), which the typed constants
// close.
type Source string

const (
	// SourceL2 selects Level II volume chunks.
	SourceL2 Source = "l2"
	// SourceL3 selects Level III NIDS products.
	SourceL3 Source = "l3"
)

// String returns the wire value.
func (s Source) String() string { return string(s) }

// Require names the completeness a scan must have to be served: a full
// sweep, or the whole volume. Defined here, not imported, because this
// package must not depend on the service's internal packages.
type Require string

const (
	// RequireSweep asks for a complete sweep.
	RequireSweep Require = "sweep"
	// RequireVolume asks for a complete volume.
	RequireVolume Require = "volume"
)

// String returns the wire value.
func (r Require) String() string { return string(r) }

// Encoding is a transport detail: raw returns the payload under its own
// media type with metadata in a header; base64 wraps both in one JSON body.
// Scan.Data is byte-identical either way.
type Encoding string

const (
	// EncodingRaw returns the payload under its own media type, with the
	// metadata envelope in the X-Radar-Metadata header.
	EncodingRaw Encoding = "raw"
	// EncodingBase64 wraps the payload and the metadata in one JSON body.
	EncodingBase64 Encoding = "base64"
)

// String returns the wire value.
func (e Encoding) String() string { return string(e) }

// PNGOption is an option Client.PNG accepts.
//
// Its method is unexported, so the interface is sealed: a consumer cannot
// implement it in its own package.
//
// There are two option interfaces rather than one because the service rejects
// a PNG-only parameter on a GeoJSON request AND min_dbz on a PNG request,
// both with 400 unsupported (service.py:200-218). Two interfaces make that a
// compile error instead of a network round trip:
//
//	cannot use radarclient.WithRangeKM(230) (value of struct type
//	radarclient.PNGOnlyOption) as radarclient.GeoJSONOption value ...
//	(missing method applyGeoJSON)
type PNGOption interface{ applyPNG(q url.Values) }

// GeoJSONOption is an option Client.GeoJSON accepts. It is sealed the same
// way PNGOption is.
type GeoJSONOption interface{ applyGeoJSON(q url.Values) }

// Each option writes straight into the request's url.Values. A parameter is
// in the query string exactly when its option was called, because key
// presence IS the "was it supplied" fact — there is no parallel struct of
// fields plus set-flags to keep in step. A tenth parameter is therefore one
// new constructor and nothing else.
//
// The constructors return the three concrete types below rather than the
// interfaces (go-standards §12: accept interfaces, return structs). Their one
// field is unexported, so a consumer still cannot build an option of its own.

// SharedOption is an option valid for both formats: it satisfies PNGOption
// and GeoJSONOption. WithSource, WithProduct, WithEncoding, WithRequire,
// WithAt and WithTilt return it. The zero value is a no-op.
type SharedOption struct{ setShared func(url.Values) }

func (o SharedOption) applyPNG(q url.Values)     { applyOption(o.setShared, q) }
func (o SharedOption) applyGeoJSON(q url.Values) { applyOption(o.setShared, q) }

// PNGOnlyOption is an option valid only for Client.PNG. WithWidth,
// WithHeight, WithRangeKM and WithCenter return it. The zero value is a
// no-op.
type PNGOnlyOption struct{ setPNG func(url.Values) }

func (o PNGOnlyOption) applyPNG(q url.Values) { applyOption(o.setPNG, q) }

// GeoJSONOnlyOption is an option valid only for Client.GeoJSON. WithMinDBZ
// returns it. The zero value is a no-op.
type GeoJSONOnlyOption struct{ setGeoJSON func(url.Values) }

func (o GeoJSONOnlyOption) applyGeoJSON(q url.Values) { applyOption(o.setGeoJSON, q) }

// applyOption runs set against q. A nil set is a zero-valued option, which
// writes nothing.
func applyOption(set func(url.Values), q url.Values) {
	if set != nil {
		set(q)
	}
}

// formatFloat renders a float the way the wire wants it: 230, not
// 230.000000.
func formatFloat(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// WithSource selects the data source. Unset means the service's default.
func WithSource(s Source) SharedOption {
	return SharedOption{setShared: func(q url.Values) { q.Set("source", string(s)) }}
}

// The products the service serves, for WithProduct. The names are matched
// case-sensitively. Each source has its own default and reflectivity names;
// the others are the same words on both sources.
const (
	// ProductBaseReflectivity is Level II base reflectivity, its default.
	ProductBaseReflectivity = "base_reflectivity"
	// ProductN0B is Level III super-resolution base reflectivity (NWS product
	// N0B, code 153), its default.
	ProductN0B = "N0B"
	// ProductN0Q is Level III base reflectivity at 1 km gates (N0Q, code 94).
	ProductN0Q = "N0Q"
	// ProductVelocity is base radial velocity in knots: on Level II from the
	// lowest Doppler cut, as recorded (not dealiased); on Level III the NWS
	// N0G product (code 154), dealiased by the radar's processor.
	ProductVelocity = "velocity"
	// ProductCorrelationCoefficient is the correlation coefficient
	// (unitless; Level III N0C, code 161).
	ProductCorrelationCoefficient = "correlation_coefficient"
	// ProductDifferentialReflectivity is differential reflectivity in dB
	// (Level III N0X, code 159).
	ProductDifferentialReflectivity = "differential_reflectivity"
)

// WithProduct names the product to serve, one of the Product constants. The
// vocabulary is source-specific and matched case-sensitively: Level II serves
// base_reflectivity, Level III N0B and N0Q, and both serve velocity,
// correlation_coefficient and differential_reflectivity. It is an untyped
// string, not an enum, so a product the service adds later needs no client
// release. A product the source does not serve is 400 unsupported, whose
// detail lists the valid ones.
//
// The empty string is a no-op: the service already treats an empty product
// as unset (service.py:119).
func WithProduct(p string) SharedOption {
	return SharedOption{setShared: func(q url.Values) {
		if p == "" {
			return
		}
		q.Set("product", p)
	}}
}

// WithRequire asks the service for a scan that is complete to the given
// level. Unset means the service's default (the newest scan, which may be
// partial).
//
// A service older than this release ignores the parameter and may serve a
// partial sweep (design §4.8). The client does not validate the value: the
// service answers 400 unsupported for anything but sweep or volume, which
// surfaces as ErrUnsupported.
//
// The empty string is a no-op, as with WithProduct: require= is never sent.
func WithRequire(r Require) SharedOption {
	return SharedOption{setShared: func(q url.Values) {
		if r == "" {
			return
		}
		q.Set("require", string(r))
	}}
}

// WithAt asks for the scan at a past time instead of the newest one: the
// newest volume that started at or before t, and no more than 20 minutes
// before it. When no volume started in that window the service answers 404,
// which surfaces as ErrNoRecentScan; with WithRequire set, it also answers 404
// when no volume in the window meets the requirement. Unset means the newest
// scan.
//
// t is sent in UTC as RFC 3339 with whole seconds; sub-second precision is
// dropped. The client does not check t: the service answers 400 unsupported
// when t is more than a minute after the service's clock, which surfaces as
// ErrUnsupported.
//
// A service older than this release ignores the parameter and serves the
// newest scan, so deploy the service before relying on it.
//
// The zero time.Time is a no-op, as with WithRequire: at= is never sent.
func WithAt(t time.Time) SharedOption {
	return SharedOption{setShared: func(q url.Values) {
		if t.IsZero() {
			return
		}
		q.Set("at", t.UTC().Format(time.RFC3339))
	}}
}

// WithTilt asks for the n-th tilt of the scan instead of the lowest: 1 is the
// lowest elevation angle, 2 the next, and so on, counting distinct angles, so
// a repeated or split cut is one tilt. Level III reflectivity has tilts 1 to
// 6 (N0B, NAB, N1B, NBB, N2B, N3B); a Level II volume has its VCP's. The
// served tilt and its angle come back as Metadata.Tilt and
// Metadata.ElevationDeg.
//
// The client does not check n: the service answers 400 unsupported for a
// tilt below 1 or past a Level III product's tilts, which surfaces as
// ErrUnsupported, and 404 for a tilt the scan does not have, which surfaces
// as ErrNoRecentScan. When the newest Level II volume has not reached the
// tilt yet, the service serves the newest volume that has.
//
// A service older than this release ignores the parameter and serves the
// lowest tilt; Metadata.Tilt is then 0.
//
// Zero is a no-op, as with WithRequire: tilt= is never sent.
func WithTilt(n int) SharedOption {
	return SharedOption{setShared: func(q url.Values) {
		if n == 0 {
			return
		}
		q.Set("tilt", strconv.Itoa(n))
	}}
}

// Overlay names something the service can draw over a scan. Defined here,
// not imported, because this package must not depend on the service's
// internal packages.
type Overlay string

// The storm-cell tracks of the radar's Level III NST. Both draw each cell's
// current position (with its storm ID on the PNG); on the PNG the forecast is
// a solid line with a dot at each position and the past track a dashed line
// with a cross at each. In GeoJSON they are Point and LineString features
// with "layer":"storm_tracks" after the isobands.
const (
	// OverlayStormTracks adds the forecast track: positions at 15, 30, 45
	// and 60 minutes, as many as the radar forecast.
	OverlayStormTracks Overlay = "storm_tracks"
	// OverlayStormTrackHistory adds the past track: up to ten past positions.
	OverlayStormTrackHistory Overlay = "storm_track_history"
)

// OverlayProbSevere draws the NOAA/CIMSS ProbSevere storm objects of the
// MRMS feed (contiguous US only): the newest file timed at or before the
// scan, at most 20 minutes earlier. On the PNG each object is outlined in a
// colour of its probability of any severe hazard in the next hour (grey,
// violet, blue, pale, pink, magenta as it rises) and labelled with it; by
// default only objects at 30% or more are drawn (WithProbMin). In GeoJSON
// each object is a Polygon feature with "layer":"prob_severe", its id and
// prob_severe, prob_hail, prob_wind and prob_tor in percent.
const OverlayProbSevere Overlay = "prob_severe"

// WithOverlays asks the service to draw overlays over the scan. Unset draws
// none. The storm tracks drawn are the newest whose volume started at or
// before the scan, at most 20 minutes earlier, so the newest scan usually
// gets the previous volume's; the ProbSevere file is the newest timed at or
// before the scan, at most 20 minutes earlier. Metadata.Overlays says whether
// each was drawn and from which volume or file.
//
// The client does not validate the names: the service answers 400
// unsupported for a name it does not know, which surfaces as ErrUnsupported.
// A service older than this release ignores the parameter and draws nothing,
// so deploy the service before relying on it.
//
// The names are sent sorted and once each, so one set is one URL to a cache.
// No overlays is a no-op, as with WithRequire: overlay= is never sent.
func WithOverlays(overlays ...Overlay) SharedOption {
	return SharedOption{setShared: func(q url.Values) {
		if len(overlays) == 0 {
			return
		}
		names := make([]string, len(overlays))
		for i, o := range overlays {
			names[i] = string(o)
		}
		// Sorted and once, so one set is one URL to a cache.
		slices.Sort(names)
		q.Set("overlay", strings.Join(slices.Compact(names), ","))
	}}
}

// TrackLimit is how many storm cells a storm-track overlay draws.
type TrackLimit string

const (
	// TrackLimitAuto is the service's default: on a PNG the strongest cells
	// by maximum reflectivity, at most 12 at the default size (scaled by map
	// area, at least 3), none within 50 px of a stronger one; in GeoJSON
	// every cell.
	TrackLimitAuto TrackLimit = "auto"
	// TrackLimitAll draws every cell.
	TrackLimitAll TrackLimit = "all"
)

// TrackLimitN keeps the n strongest cells; the service accepts 1 to 50.
func TrackLimitN(n int) TrackLimit { return TrackLimit(strconv.Itoa(n)) }

// WithTrackLimit sets how many storm cells WithOverlays' storm tracks draw.
// The service answers 400 unsupported, surfacing as ErrUnsupported, for a
// value outside auto, all and 1 to 50, and when no storm-track overlay is
// asked for. Metadata.Overlays reports Cells and how many were Shown. A
// service older than this release ignores the parameter and draws every
// cell.
//
// The empty string is a no-op, as with WithRequire: track_limit= is never
// sent.
func WithTrackLimit(l TrackLimit) SharedOption {
	return SharedOption{setShared: func(q url.Values) {
		if l == "" {
			return
		}
		q.Set("track_limit", string(l))
	}}
}

// ProbMin is the lowest ProbSevere, in percent, an object of
// OverlayProbSevere needs to be drawn.
type ProbMin string

// ProbMinAuto is the service's default: 30% on a PNG; in GeoJSON every
// object.
const ProbMinAuto ProbMin = "auto"

// ProbMinPercent draws objects at n% or more, in both formats; the service
// accepts 0 to 100.
func ProbMinPercent(n int) ProbMin { return ProbMin(strconv.Itoa(n)) }

// WithProbMin sets the lowest ProbSevere an object of OverlayProbSevere needs
// to be drawn. The service answers 400 unsupported, surfacing as
// ErrUnsupported, for a value outside auto and 0 to 100, and when
// OverlayProbSevere is not asked for. Metadata.Overlays reports how many
// Objects met the view and how many were Shown. A service older than this
// release ignores the parameter.
//
// The empty string is a no-op, as with WithRequire: prob_min= is never sent.
func WithProbMin(m ProbMin) SharedOption {
	return SharedOption{setShared: func(q url.Values) {
		if m == "" {
			return
		}
		q.Set("prob_min", string(m))
	}}
}

// WithEncoding selects the response encoding. Unset means the service's
// default of raw (app.py:188).
func WithEncoding(e Encoding) SharedOption {
	return SharedOption{setShared: func(q url.Values) { q.Set("encoding", string(e)) }}
}

// WithWidth sets the PNG width in pixels. The service enforces 200-4000
// (app.py:189) and answers 400 unsupported outside it; this client does not
// duplicate the bound.
func WithWidth(w int) PNGOnlyOption {
	return PNGOnlyOption{setPNG: func(q url.Values) { q.Set("width", strconv.Itoa(w)) }}
}

// WithHeight sets the PNG height in pixels. Separate from WithWidth because
// the wire defaults the two independently (app.py:189-190): bundling them
// would force a caller wanting only width to reproduce DEFAULT_HEIGHT.
func WithHeight(h int) PNGOnlyOption {
	return PNGOnlyOption{setPNG: func(q url.Values) { q.Set("height", strconv.Itoa(h)) }}
}

// WithRangeKM sets the PNG's plotted range. The service enforces 10-460.
func WithRangeKM(km float64) PNGOnlyOption {
	return PNGOnlyOption{setPNG: func(q url.Values) { q.Set("range_km", formatFloat(km)) }}
}

// WithCenter re-centres the PNG. Both halves are written together: the wire
// accepts either alone and substitutes the radar's own coordinate for the
// missing one (png.py:73-74), and a half-set centre is meaningless — so this
// makes it unrepresentable rather than merely discouraged.
func WithCenter(lat, lon float64) PNGOnlyOption {
	return PNGOnlyOption{setPNG: func(q url.Values) {
		q.Set("center_lat", formatFloat(lat))
		q.Set("center_lon", formatFloat(lon))
	}}
}

// WithMinDBZ sets the GeoJSON isoband floor. Omitting this call omits the
// parameter, and the service then folds ITS OWN configured default into the
// cache key — that is the tri-state this mechanism preserves. An explicit
// WithMinDBZ(0) is sent as min_dbz=0 and is distinguishable from omission.
// It applies to the reflectivity products only; with any other product the
// service answers 400 unsupported (ErrUnsupported).
func WithMinDBZ(dbz float64) GeoJSONOnlyOption {
	return GeoJSONOnlyOption{setGeoJSON: func(q url.Values) { q.Set("min_dbz", formatFloat(dbz)) }}
}
