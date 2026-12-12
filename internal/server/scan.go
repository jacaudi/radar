package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/scan"
)

// numericParams are the query parameters that parse as numbers.
func numericParams() []string {
	return []string{"width", "height", "range_km", "center_lat", "center_lon", "min_dbz"}
}

// pngOnlyParams are the query parameters that only mean something for the PNG
// renderer. Presence in the raw query string, not value, makes them supplied
// (app.py:40-42).
func pngOnlyParams() []string {
	return []string{"width", "height", "range_km", "center_lat", "center_lon", "view"}
}

// scanInput is GET /v1/scan/{site}. The tags carry the bounds and defaults of
// app.py:181-201; the defaults equal scan.DefaultRenderOptions, which a test
// pins. source, format and encoding are checked in the handler so their
// failures keep the order of app.py:202-211.
type scanInput struct {
	Site       string  `path:"site" doc:"A radar site: 3-letter code or ICAO identifier, any case, surrounding space ignored"`
	Source     string  `query:"source" default:"l2" doc:"Data source: l2 (Level II) or l3 (Level III)"`
	Product    string  `query:"product" maxLength:"32" doc:"Product; the source's default when omitted. Level II: base_reflectivity (default), velocity, correlation_coefficient, differential_reflectivity. Level III: N0B (default), N0Q, velocity, correlation_coefficient, differential_reflectivity. velocity is in knots, differential_reflectivity in dB, correlation_coefficient unitless. Any other value returns 400 listing the valid ones."`
	Format     string  `query:"format" default:"png" doc:"Output format: png or geojson"`
	Encoding   string  `query:"encoding" default:"raw" doc:"raw returns the payload under its own media type; base64 wraps payload and metadata in JSON"`
	Width      int     `query:"width" default:"1000" minimum:"200" maximum:"4000" doc:"PNG width in pixels"`
	Height     int     `query:"height" default:"1100" minimum:"200" maximum:"4000" doc:"PNG height in pixels"`
	RangeKM    float64 `query:"range_km" default:"150" minimum:"10" maximum:"460" doc:"PNG range in kilometres"`
	CenterLat  float64 `query:"center_lat" minimum:"-90" maximum:"90" doc:"PNG view centre latitude; any point on Earth, but views outside the basemap coverage boxes render without basemap layers"`
	CenterLon  float64 `query:"center_lon" minimum:"-180" maximum:"180" doc:"PNG view centre longitude; see center_lat"`
	View       string  `query:"view" maxLength:"32" doc:"A named PNG view, such as metro"`
	MinDBZ     float64 `query:"min_dbz" minimum:"-32" maximum:"95" doc:"GeoJSON reflectivity floor in dBZ; reflectivity products only (400 with any other product)"`
	Require    string  `query:"require" doc:"Serve only a full image: sweep (the newest image whose sweep spans 360°) or volume (the newest complete volume). Any other value, the empty value included, returns 400."`
	At         string  `query:"at" doc:"Serve the newest scan whose volume started at or before this RFC 3339 time (within 20 minutes), e.g. 2026-11-30T16:20:00Z; encode + as %2B. Any other value, the empty value included, returns 400."`
	Tilt       string  `query:"tilt" doc:"The tilt to serve: 1 is the lowest elevation angle (the default), 2 the next, and so on, counting distinct angles, so a repeated or split cut is one tilt. Level III reflectivity has tilts 1 to 6 (N0B, NAB, N1B, NBB, N2B, N3B: 0.5° to 3.1° in current VCPs); a Level II volume has its VCP's. Any value that is not a whole number of 1 or more, the empty value included, returns 400; a tilt the scan does not have returns 404 listing the tilts it has."`
	TrackLimit string  `query:"track_limit" doc:"How many storm cells a storm-track overlay draws. auto (the default): on a PNG the strongest by maximum reflectivity, at most 12 at the default size (scaled by map area, at least 3), none within 50 px of a stronger one, only cells on the map; in GeoJSON every cell. all: every cell. 1 to 50: the n strongest. Needs overlay=storm_tracks or storm_track_history; any other value, the empty value included, returns 400."`
	ProbMin    string  `query:"prob_min" doc:"The lowest ProbSevere, in percent, a prob_severe object needs to be drawn. auto (the default): 30 on a PNG; in GeoJSON every object. 0 to 100: that threshold in both formats. Needs overlay=prob_severe; any other value, the empty value included, returns 400."`
	Overlay    string  `query:"overlay" doc:"Draw overlays over the scan: a comma-separated list of names. storm_tracks and storm_track_history draw the storm-cell tracks of the radar's Level III NST, the newest whose volume started at or before the scan and at most 20 minutes earlier: storm_tracks each cell's current position, storm ID and forecast track; storm_track_history its current position, storm ID and past track; both everything. prob_severe draws the NOAA/CIMSS ProbSevere storm objects (contiguous US only) of the newest MRMS file timed at or before the scan and at most 20 minutes earlier: each object's outline coloured by its probability of any severe hazard in the next hour, labelled with it; GeoJSON adds every object's ProbSevere, ProbHail, ProbWind and ProbTor. The metadata's overlays member says, per name, whether it was drawn and from which volume or file. Any other value, the empty value included, returns 400."`
	// IfNoneMatch is here for the OpenAPI document; Resolve reads every field
	// line of it into ifNoneMatch.
	IfNoneMatch string `header:"If-None-Match" doc:"Entity tags from earlier responses (weak comparison). A listed tag that matches answers 304 Not Modified without rendering; * answers 304 only when the request would get a 200."`

	// present is the set of query keys the caller sent; see Resolve.
	present map[string]bool
	raw     map[string]string
	// ifNoneMatch is every If-None-Match field line the caller sent.
	ifNoneMatch []string
	// acceptEncoding is every Accept-Encoding field line the caller sent.
	acceptEncoding []string
}

// Resolve records which query keys the caller sent and what they sent. Huma
// fills every unsupplied parameter with its default (or zero) and treats an
// empty value as unsupplied, so only the raw query can tell ?width=1000 from
// nothing (app.py:213-218) and ?width= from nothing (a failed int parse in
// app.py). The optional floats center_lat, center_lon and min_dbz use it for
// "not supplied" too: Huma has no optional-parameter type without reflect,
// which library code may not import.
func (in *scanInput) Resolve(ctx huma.Context) []error {
	u := ctx.URL()
	q := u.Query()
	in.present = make(map[string]bool, len(q))
	in.raw = make(map[string]string, len(q))
	for k, v := range q {
		in.present[k], in.raw[k] = true, v[0]
	}
	ctx.EachHeader(func(name, value string) {
		switch {
		case strings.EqualFold(name, "If-None-Match"):
			in.ifNoneMatch = append(in.ifNoneMatch, value)
		case strings.EqualFold(name, "Accept-Encoding"):
			in.acceptEncoding = append(in.acceptEncoding, value)
		}
	})
	// Huma runs resolvers before it writes validation errors, so a request it
	// rejects still records what was asked.
	if rec := recordOf(ctx.Context()); rec != nil {
		rec.Scan = &ScanRecord{
			Site: in.Site, Source: in.choice("source", in.Source), Format: in.choice("format", in.Format),
			Product: in.Product, Require: in.raw["require"],
		}
	}
	var errs []error
	for _, k := range numericParams() {
		if in.present[k] && in.raw[k] == "" {
			errs = append(errs, &huma.ErrorDetail{Location: "query." + k, Message: "expected number"})
		}
	}
	// Huma parses floats with strconv.ParseFloat, which accepts NaN and hex
	// floats, and its bound check is false for NaN; FastAPI rejects both.
	for _, k := range floatParams() {
		if in.present[k] && in.raw[k] != "" && !finiteDecimal(in.raw[k]) {
			errs = append(errs, &huma.ErrorDetail{Location: "query." + k, Message: "expected a finite number"})
		}
	}
	return errs
}

// floatParams are the query parameters Huma parses as floats.
func floatParams() []string { return []string{"range_km", "center_lat", "center_lon", "min_dbz"} }

// finiteDecimal reports whether v is a finite decimal literal. A value that
// does not parse at all passes: Huma reports it.
func finiteDecimal(v string) bool {
	if strings.ContainsAny(v, "xXpP") {
		return false
	}
	f, err := strconv.ParseFloat(v, 64)
	return err != nil || !math.IsNaN(f) && !math.IsInf(f, 0)
}

// choice is the value of an enumerated parameter: what the caller sent, even
// when that is empty, else Huma's default.
func (in *scanInput) choice(name, dflt string) string {
	if in.present[name] {
		return in.raw[name]
	}
	return dflt
}

// require is the parsed require parameter; unset is the zero value. It is
// checked here, not by Huma tags, because Huma treats an empty value as unsent
// and a Huma-level rejection would not carry the design's detail text
// (design §4.1).
func (in *scanInput) require() (scan.Require, error) {
	if !in.present["require"] {
		return "", nil
	}
	r, ok := scan.ParseRequire(in.raw["require"])
	if !ok {
		return "", newAPIError(scan.Unsupported, "require must be sweep or volume")
	}
	return r, nil
}

// at is the parsed at parameter, UTC and whole seconds; unset is nil. Like
// require it is checked here, not by Huma tags, so the empty value is a 400
// with the design's detail text (at= design §4.1).
func (in *scanInput) at() (*time.Time, error) {
	if !in.present["at"] {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, in.raw["at"])
	t = t.UTC().Truncate(time.Second)
	// The zero time is refused too: the pipeline reads a zero bound as none.
	if err != nil || t.IsZero() {
		return nil, newAPIError(scan.Unsupported, "at must be an RFC 3339 time such as 2026-11-30T16:20:00Z (encode + as %2B)")
	}
	return &t, nil
}

// tilt is the parsed tilt parameter; unset is 0. Like require it is checked
// here, not by Huma tags, so the empty value is a 400 with the detail text.
// The canonical form only: a sign or a leading zero would be a second
// spelling of one tilt (issue #47).
func (in *scanInput) tilt() (int, error) {
	if !in.present["tilt"] {
		return 0, nil
	}
	v := in.raw["tilt"]
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || strconv.Itoa(n) != v {
		return 0, newAPIError(scan.Unsupported, "tilt must be a whole number of 1 or more, such as tilt=2")
	}
	return n, nil
}

// trackLimit is the parsed track_limit parameter; unset is nil. Like
// require it is checked here, so the empty value is a 400 with the detail
// text; the pipeline checks that a storm-track overlay was asked for.
func (in *scanInput) trackLimit() (*scan.TrackLimit, error) {
	if !in.present["track_limit"] {
		return nil, nil
	}
	l, ok := scan.ParseTrackLimit(in.raw["track_limit"])
	if !ok {
		return nil, newAPIError(scan.Unsupported, fmt.Sprintf("track_limit must be auto, all or a whole number from 1 to %d", scan.MaxTrackLimit))
	}
	return &l, nil
}

// probMin is the parsed prob_min parameter; unset is nil. Like track_limit
// it is checked here; the pipeline checks that the ProbSevere overlay was
// asked for.
func (in *scanInput) probMin() (*scan.ProbMin, error) {
	if !in.present["prob_min"] {
		return nil, nil
	}
	m, ok := scan.ParseProbMin(in.raw["prob_min"])
	if !ok {
		return nil, newAPIError(scan.Unsupported, "prob_min must be auto or a whole number from 0 to 100")
	}
	return &m, nil
}

// overlays is the overlay parameter split at its commas; unset is nil. The
// names are checked by the pipeline, which knows the configured overlays; an
// empty value is one empty name, so it is refused there too.
func (in *scanInput) overlays() []string {
	if !in.present["overlay"] {
		return nil
	}
	return strings.Split(in.raw["overlay"], ",")
}

// supplied lists the PNG-only parameters the caller sent.
func (in *scanInput) supplied() []string {
	var out []string
	for _, k := range pngOnlyParams() {
		if in.present[k] {
			out = append(out, k)
		}
	}
	return out
}

// optional is v when the caller sent the parameter and nil otherwise.
func (in *scanInput) optional(name string, v float64) *float64 {
	if !in.present[name] {
		return nil
	}
	return &v
}

// scanOutput is the raw encoding: the payload bytes under their own media
// type, with the metadata in a header (app.py:277-281). The base64 encoding
// uses the same shape with an application/json body. A 304 leaves the
// representation's own fields empty: Huma writes no empty header. The header
// fields are hidden from the generated document, which would replace their
// descriptions; registerScan declares them (scanHeaderDocs).
type scanOutput struct {
	Status          int
	ContentType     string `header:"Content-Type" hidden:"true"`
	ContentEncoding string `header:"Content-Encoding" hidden:"true"`
	ContentLength   string `header:"Content-Length" hidden:"true"`
	Metadata        string `header:"X-Radar-Metadata" hidden:"true"`
	ETag            string `header:"ETag" hidden:"true"`
	CacheControl    string `header:"Cache-Control" hidden:"true"`
	Vary            string `header:"Vary" hidden:"true"`
	Body            []byte
}

const (
	// cacheLatest is a 200 or 304 that can change: max-age matches the 30 s
	// DISCOVERY_TTL default, the service's own look for a newer scan; a cache
	// may serve it stale while it revalidates, and while the service fails
	// (RFC 5861). No s-maxage, which forbids serving stale (RFC 9111
	// §5.2.2.10), and no public, needless without Authorization (RFC 9111 §3).
	cacheLatest = "max-age=30, stale-while-revalidate=60, stale-if-error=300"
	// cachePinned is an at= scan that can no longer change
	// (pipeline.Response.Final): a day, so a release that redraws it is seen
	// the next day, and immutable, so a browser does not revalidate it
	// (RFC 8246).
	cachePinned = "max-age=86400, immutable"
)

// cachePolicy is the Cache-Control of a 200 or 304 for res.
func cachePolicy(res pipeline.Response) string {
	if res.Final {
		return cachePinned
	}
	return cacheLatest
}

// base64Body is the base64 encoding's JSON body; the members keep this order
// (app.py:269-274).
type base64Body struct {
	Data     string        `json:"data"`
	Metadata scan.Metadata `json:"metadata"`
}

// encoding is the query parameter's two values.
type encoding int

const (
	encodingRaw encoding = iota
	encodingBase64
)

func (e encoding) String() string {
	if e == encodingBase64 {
		return "base64"
	}
	return "raw"
}

func parseEncoding(v string) (encoding, bool) {
	switch v {
	case "raw":
		return encodingRaw, true
	case "base64":
		return encodingBase64, true
	}
	return 0, false
}

func (s *service) registerScan(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "getScan",
		Method:      http.MethodGet,
		Path:        "/v1/scan/{site}",
		Summary:     "A scan of a radar site: the latest, or the one at a given time",
		Errors:      errorStatuses(),
		Description: "Renders the site's most recent scan as a PNG image or as GeoJSON isobands. " +
			"With at=<RFC 3339 time>, it renders the newest scan whose volume started at or before that time, within 20 minutes. " +
			"The metadata envelope travels in the X-Radar-Metadata header; with encoding=base64 it " +
			"is also the metadata member of a JSON body.\n\n" + scanCacheDescription,
		Responses: map[string]*huma.Response{
			"200": {
				Description: "The rendered scan",
				Headers:     scanHeaderDocs(),
				Content: map[string]*huma.MediaType{
					"image/png":            {Schema: &huma.Schema{Type: "string", Format: "binary"}},
					"application/geo+json": {Schema: &huma.Schema{Type: "string", Format: "binary"}},
					"application/json":     {Schema: &huma.Schema{Type: "object", Description: "encoding=base64: {data, metadata}"}},
				},
			},
			"304": {
				Description: "Not Modified: an If-None-Match tag matches the representation this request would get. No body.",
				Headers:     scanHeaderDocs("ETag", "Cache-Control", "Vary", "Access-Control-Allow-Origin", "Access-Control-Expose-Headers"),
			},
		},
	}, s.scan)
	// Huma builds each error response with the envelope's schema; only its
	// words and headers are added.
	responses := api.OpenAPI().Paths["/v1/scan/{site}"].Get.Responses
	for _, status := range errorStatuses() {
		if r := responses[strconv.Itoa(status)]; r != nil {
			r.Description += ": the {error, detail} envelope, with Cache-Control: no-store and the CORS headers."
			r.Headers = scanHeaderDocs("Access-Control-Allow-Origin", "Access-Control-Expose-Headers")
		}
	}
}

// errorStatuses are the HTTP statuses of the six error codes, sorted.
func errorStatuses() []int {
	codes := scan.ErrorCodes()
	out := make([]int, 0, len(codes))
	for _, c := range codes {
		out = append(out, c.Status())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// scanCacheDescription is the cache contract in the operation's
// description; docs/schema/scan-http-caching.md has the whole of it.
const scanCacheDescription = "Caching: a 200 carries a weak ETag and Cache-Control: max-age=30, stale-while-revalidate=60, stale-if-error=300, " +
	"or max-age=86400, immutable for an at= scan that can no longer change. An If-None-Match tag that matches answers 304 without rendering; " +
	"* answers 304 only when the request would get a 200. " +
	"Raw GeoJSON is gzip-compressed when Accept-Encoding allows it and carries Vary: Accept-Encoding. " +
	"Every error carries Cache-Control: no-store. Every response lets any origin read it and its X-Radar-Metadata and ETag. " +
	"data_age_seconds is the age when the service produced the response: a cached copy is older, so compute the age from scan_time."

// scanHeaderDocs documents the named /v1/scan response header fields, or
// every one when no name is given.
func scanHeaderDocs(names ...string) map[string]*huma.Param {
	docs := map[string]string{
		"X-Radar-Metadata": "The metadata envelope as one line of JSON. Its data_age_seconds is the age when the service produced the response; a cached copy is older.",
		"ETag": `A weak entity tag, W/"<hash>", with -gzip inside the quotes for gzip-coded GeoJSON. ` +
			"The same scan, options, encoding, content coding and service version give the same tag; unknown query parameters do not change it.",
		"Cache-Control": "max-age=30, stale-while-revalidate=60, stale-if-error=300; or max-age=86400, immutable for an at= scan " +
			"resolved more than 30 minutes after at, complete, with a later volume in the archive and every requested overlay drawn.",
		"Vary":                          "Accept-Encoding, on raw GeoJSON only.",
		"Content-Encoding":              "gzip, on raw GeoJSON when Accept-Encoding allows it.",
		"Access-Control-Allow-Origin":   "*, on every /v1/scan response.",
		"Access-Control-Expose-Headers": "X-Radar-Metadata, ETag, on every /v1/scan response.",
	}
	if len(names) == 0 {
		names = slices.Collect(maps.Keys(docs))
	}
	out := make(map[string]*huma.Param, len(names))
	for _, n := range names {
		out[n] = &huma.Param{Description: docs[n], Schema: &huma.Schema{Type: "string"}}
	}
	return out
}

// scan is GET /v1/scan/{site}.
func (s *service) scan(ctx context.Context, in *scanInput) (*scanOutput, error) {
	source, format := in.choice("source", in.Source), in.choice("format", in.Format)
	enc, ok := parseEncoding(in.choice("encoding", in.Encoding))
	if !ok {
		return nil, newAPIError(scan.Unsupported, "encoding must be raw or base64")
	}
	if !slices.Contains(pipeline.SourceNames(), source) {
		return nil, newAPIError(scan.Unsupported, fmt.Sprintf("source must be one of %v", pipeline.SourceNames()))
	}
	if formats := s.p.Formats(); !slices.Contains(formats, format) {
		return nil, newAPIError(scan.Unsupported, fmt.Sprintf("format must be one of %v", formats))
	}

	req, err := in.require()
	if err != nil {
		return nil, err
	}
	at, err := in.at()
	if err != nil {
		return nil, err
	}
	tilt, err := in.tilt()
	if err != nil {
		return nil, err
	}
	limit, err := in.trackLimit()
	if err != nil {
		return nil, err
	}
	probMin, err := in.probMin()
	if err != nil {
		return nil, err
	}

	rp := newRepresentation(format, enc, in.acceptEncoding)
	// Fresh sees explicit tags only: * matches whatever the request would
	// get, so it is judged once Serve succeeded, never on a payload a
	// require has yet to pass (RFC 9110 §13.2.1).
	var fresh func(string) bool
	if len(in.ifNoneMatch) > 0 {
		fresh = func(v string) bool { return noneMatch(in.ifNoneMatch, rp.tag(v), false) }
	}

	ctx, cancel := context.WithTimeout(ctx, s.st.deadline)
	defer cancel()
	started := time.Now()
	res, err := s.p.Serve(ctx, pipeline.Request{
		Site: in.Site, Source: source, Product: in.Product, Format: format,
		Opts: scan.RenderOptions{
			Width: in.Width, Height: in.Height, RangeKM: in.RangeKM,
			CenterLat: in.optional("center_lat", in.CenterLat), CenterLon: in.optional("center_lon", in.CenterLon), View: in.View,
		},
		SuppliedPNGParams: in.supplied(),
		MinDBZ:            in.optional("min_dbz", in.MinDBZ),
		Require:           req,
		At:                at,
		Tilt:              tilt,
		Fresh:             fresh,
		Overlays:          in.overlays(),
		TrackLimit:        limit,
		ProbMin:           probMin,
	})
	if err != nil {
		return nil, s.fail(ctx, source, format, err)
	}
	// A match the pipeline could not judge before rendering (an uncached
	// archive object) is judged here.
	tag := rp.tag(res.Validator)
	if res.NotModified || noneMatch(in.ifNoneMatch, tag, true) {
		s.served(ctx, source, format, started, res)
		return &scanOutput{Status: http.StatusNotModified, ETag: tag, CacheControl: cachePolicy(res), Vary: rp.vary}, nil
	}

	// The header and the body are built before the request is counted ok: a
	// metadata that cannot be encoded is a failed request, not a served one.
	header, err := res.Metadata.Header()
	if err != nil {
		return nil, s.fail(ctx, source, format, err)
	}
	contentType, body, err := rp.body(res)
	if err != nil {
		return nil, s.fail(ctx, source, format, err)
	}
	out := &scanOutput{
		Status: http.StatusOK, ContentType: contentType, ContentEncoding: rp.coding,
		ContentLength: strconv.Itoa(len(body)), Metadata: header,
		ETag: tag, CacheControl: cachePolicy(res), Vary: rp.vary, Body: body,
	}
	s.served(ctx, source, format, started, res)
	return out, nil
}

// served counts the request ok and puts what it served in the access record.
// A 304 has metadata only when it was answered from the cache.
func (s *service) served(ctx context.Context, source, format string, started time.Time, res pipeline.Response) {
	s.m.Request(source, format, "ok")                       //nolint:contextcheck // metrics.Instruments records under its own background context
	s.m.RenderDuration(source, format, time.Since(started)) //nolint:contextcheck // as above
	if rec := recordOf(ctx); rec != nil && rec.Scan != nil && res.Metadata.Site != "" {
		rec.Scan.Served = new(res.Metadata)
	}
}

// fail counts the request under its error code and maps err to the envelope.
// The code is the outcome label: there is no separate S3 counter, because an
// S3 failure and an oversized payload are both internal (app.py:242-252). An
// internal outcome puts its cause in the access record.
func (s *service) fail(ctx context.Context, source, format string, err error) error {
	e := classify(err)
	s.m.Request(source, format, string(e.Code)) //nolint:contextcheck // metrics.Instruments records under its own background context
	// A client that hung up is counted but not reported: it is not a failure of
	// the service. A deadline is, so only the request context's own Canceled
	// is skipped.
	disconnected := errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled)
	if rec := recordOf(ctx); rec != nil {
		rec.ClientGone = disconnected
		if e.Code == scan.Internal && !disconnected {
			rec.Cause = err
		}
	}
	return e
}

// representation is how a served payload goes on the wire: its encoding, its
// content coding and the Vary that coding needs.
type representation struct {
	enc    encoding
	coding string // "" or codingGzip
	vary   string // "Accept-Encoding" when the coding depends on it
}

// newRepresentation picks the representation of a request. Raw GeoJSON is
// the one compressed (issue #51): PNG is deflate-compressed already, and
// base64 is not GeoJSON's media type.
func newRepresentation(format string, enc encoding, acceptEncoding []string) representation {
	rp := representation{enc: enc}
	if format == geoJSONFormat && enc == encodingRaw {
		rp.vary = "Accept-Encoding"
		if acceptsGzip(acceptEncoding) {
			rp.coding = codingGzip
		}
	}
	return rp
}

// tag is the weak ETag of the representation of the payload validator names:
// the validator (the payload and what it was served for), the encoding and
// the content coding, a "-gzip" suffix inside the quotes, so each coding has
// its own tag (RFC 9110 §8.8.1, §8.8.3.3). It is weak because a base64 body
// embeds data_age_seconds, so one tag covers bytes that differ in that
// member; If-None-Match compares weakly anyway (RFC 9110 §8.8.3.2, §13.1.2).
func (rp representation) tag(validator string) string {
	sum := sha256.Sum256([]byte(validator + "|" + rp.enc.String()))
	suffix := ""
	if rp.coding != "" {
		suffix = "-" + rp.coding
	}
	return `W/"` + hex.EncodeToString(sum[:16]) + suffix + `"`
}

// body is the media type and the bytes of res in this representation.
func (rp representation) body(res pipeline.Response) (contentType string, body []byte, err error) {
	contentType, body = res.MediaType, res.Payload
	if rp.enc == encodingBase64 {
		body, err = json.Marshal(base64Body{Data: base64.StdEncoding.EncodeToString(res.Payload), Metadata: res.Metadata})
		if err != nil {
			return "", nil, fmt.Errorf("server: encode base64 body: %w", err)
		}
		contentType = "application/json"
	}
	if rp.coding == codingGzip {
		if body, err = gzipped(body); err != nil {
			return "", nil, err
		}
	}
	return contentType, body, nil
}

const (
	// geoJSONFormat is the format parameter's GeoJSON value.
	geoJSONFormat = "geojson"
	// codingGzip is the gzip content coding (RFC 9110 §8.4.1.3).
	codingGzip = "gzip"
)

// acceptsGzip reports whether the Accept-Encoding field lines let gzip
// through: gzip (or x-gzip) with a non-zero weight, else * with one. No field
// gets the uncompressed body, as most servers do, though RFC 9110 §12.5.3
// would allow any coding; an unreadable weight counts as zero.
func acceptsGzip(lines []string) bool {
	gz, star := -1.0, -1.0
	for _, line := range lines {
		for item := range strings.SplitSeq(line, ",") {
			name, params, _ := strings.Cut(item, ";")
			q := 1.0
			for p := range strings.SplitSeq(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
					continue
				}
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || math.IsNaN(f) || f < 0 {
					f = 0
				}
				q = f
			}
			switch strings.ToLower(strings.TrimSpace(name)) {
			case codingGzip, "x-gzip":
				gz = max(gz, q)
			case "*":
				star = max(star, q)
			}
		}
	}
	if gz >= 0 {
		return gz > 0
	}
	return star > 0
}

// gzipped is b under the gzip content coding. It runs on every GeoJSON 200,
// outside the render queue, so it takes the fastest level: 32% of an 11.5 MB
// storm GeoJSON in about 80 ms on one core, where the default level gives
// 30% in about 160 ms.
func gzipped(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, fmt.Errorf("server: gzip: %w", err)
	}
	if _, err := zw.Write(b); err != nil {
		return nil, fmt.Errorf("server: gzip: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("server: gzip: %w", err)
	}
	return buf.Bytes(), nil
}

// noneMatch reports whether any If-None-Match field line lists tag under the
// weak comparison (W/ ignored) or, with star, is *, which matches any current
// representation (RFC 9110 §13.1.2).
func noneMatch(lines []string, tag string, star bool) bool {
	opaque := strings.TrimPrefix(tag, "W/")
	for _, line := range lines {
		for t := range strings.SplitSeq(line, ",") {
			t = strings.TrimSpace(t)
			if (star && t == "*") || strings.TrimPrefix(t, "W/") == opaque {
				return true
			}
		}
	}
	return false
}
