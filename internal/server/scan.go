package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	Site      string  `path:"site" doc:"A radar site: 3-letter code or ICAO identifier, any case, surrounding space ignored"`
	Source    string  `query:"source" default:"l2" doc:"Data source: l2 (Level II) or l3 (Level III)"`
	Product   string  `query:"product" maxLength:"32" doc:"Product; the source's default when omitted"`
	Format    string  `query:"format" default:"png" doc:"Output format: png or geojson"`
	Encoding  string  `query:"encoding" default:"raw" doc:"raw returns the payload under its own media type; base64 wraps payload and metadata in JSON"`
	Width     int     `query:"width" default:"1000" minimum:"200" maximum:"4000" doc:"PNG width in pixels"`
	Height    int     `query:"height" default:"1100" minimum:"200" maximum:"4000" doc:"PNG height in pixels"`
	RangeKM   float64 `query:"range_km" default:"150" minimum:"10" maximum:"460" doc:"PNG range in kilometres"`
	CenterLat float64 `query:"center_lat" minimum:"-90" maximum:"90" doc:"PNG view centre latitude; any point on Earth, but views outside the basemap coverage boxes render without basemap layers"`
	CenterLon float64 `query:"center_lon" minimum:"-180" maximum:"180" doc:"PNG view centre longitude; see center_lat"`
	View      string  `query:"view" maxLength:"32" doc:"A named PNG view, such as metro"`
	MinDBZ    float64 `query:"min_dbz" minimum:"-32" maximum:"95" doc:"GeoJSON reflectivity floor in dBZ"`
	Require   string  `query:"require" doc:"Serve only a full image: sweep (the newest image whose sweep spans 360°) or volume (the newest complete volume). Any other value, the empty value included, returns 400."`
	At        string  `query:"at" doc:"Serve the newest scan whose volume started at or before this RFC 3339 time (within 20 minutes), e.g. 2026-11-30T16:20:00Z; encode + as %2B. Any other value, the empty value included, returns 400."`
	// IfNoneMatch is here for the OpenAPI document; Resolve reads every field
	// line of it into ifNoneMatch.
	IfNoneMatch string `header:"If-None-Match" doc:"Entity tags from earlier responses; a match (weak comparison, * included) answers 304 Not Modified without rendering"`

	// present is the set of query keys the caller sent; see Resolve.
	present map[string]bool
	raw     map[string]string
	// ifNoneMatch is every If-None-Match field line the caller sent.
	ifNoneMatch []string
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
		if strings.EqualFold(name, "If-None-Match") {
			in.ifNoneMatch = append(in.ifNoneMatch, value)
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
// uses the same shape with an application/json body. A 304 sets only Status
// and ETag: Huma writes no empty header.
type scanOutput struct {
	Status       int
	ContentType  string `header:"Content-Type"`
	Metadata     string `header:"X-Radar-Metadata"`
	ETag         string `header:"ETag"`
	CacheControl string `header:"Cache-Control"`
	Body         []byte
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
		Description: "Renders the site's most recent scan as a PNG image or as GeoJSON isobands. " +
			"With at=<RFC 3339 time>, it renders the newest scan whose volume started at or before that time, within 20 minutes. " +
			"The metadata envelope travels in the X-Radar-Metadata header; with encoding=base64 it " +
			"is also the metadata member of a JSON body.",
		Responses: map[string]*huma.Response{
			"200": {
				Description: "The rendered scan",
				Headers:     map[string]*huma.Param{"X-Radar-Metadata": {Description: "The metadata envelope as one line of JSON", Schema: &huma.Schema{Type: "string"}}},
				Content: map[string]*huma.MediaType{
					"image/png":            {Schema: &huma.Schema{Type: "string", Format: "binary"}},
					"application/geo+json": {Schema: &huma.Schema{Type: "string", Format: "binary"}},
					"application/json":     {Schema: &huma.Schema{Type: "object", Description: "encoding=base64: {data, metadata}"}},
				},
			},
		},
	}, s.scan)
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

	var fresh func(string) bool
	if len(in.ifNoneMatch) > 0 {
		fresh = func(v string) bool { return noneMatch(in.ifNoneMatch, entityTag(v, enc)) }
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
		Fresh:             fresh,
	})
	if err != nil {
		return nil, s.fail(ctx, source, format, err)
	}
	// A match the pipeline could not judge before rendering (an uncached
	// archive object) is judged here.
	tag := entityTag(res.Validator, enc)
	if res.NotModified || noneMatch(in.ifNoneMatch, tag) {
		s.m.Request(source, format, "ok")                       //nolint:contextcheck // metrics.Instruments records under its own background context
		s.m.RenderDuration(source, format, time.Since(started)) //nolint:contextcheck // as above
		return &scanOutput{Status: http.StatusNotModified, ETag: tag, CacheControl: cachePolicy(res)}, nil
	}

	// The header and the body are built before the request is counted ok: a
	// metadata that cannot be encoded is a failed request, not a served one.
	header, err := res.Metadata.Header()
	if err != nil {
		return nil, s.fail(ctx, source, format, err)
	}
	out := &scanOutput{Status: http.StatusOK, ContentType: res.MediaType, Metadata: header, ETag: tag, CacheControl: cachePolicy(res), Body: res.Payload}
	if enc == encodingBase64 {
		body, err := json.Marshal(base64Body{Data: base64.StdEncoding.EncodeToString(res.Payload), Metadata: res.Metadata})
		if err != nil {
			return nil, s.fail(ctx, source, format, fmt.Errorf("server: encode base64 body: %w", err))
		}
		out.ContentType, out.Body = "application/json", body
	}
	s.m.Request(source, format, "ok")                       //nolint:contextcheck // metrics.Instruments records under its own background context
	s.m.RenderDuration(source, format, time.Since(started)) //nolint:contextcheck // as above
	if rec := recordOf(ctx); rec != nil && rec.Scan != nil {
		rec.Scan.Served = new(res.Metadata)
	}
	return out, nil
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

// entityTag is the weak ETag of one representation: the pipeline's validator
// (the payload and what it was served for) and the encoding wrapping it. It is
// weak because a base64 body embeds data_age_seconds, so one tag covers bytes
// that differ in that member; If-None-Match compares weakly anyway (RFC 9110
// §8.8.3.2, §13.1.2).
func entityTag(validator string, enc encoding) string {
	sum := sha256.Sum256([]byte(validator + "|" + enc.String()))
	return `W/"` + hex.EncodeToString(sum[:16]) + `"`
}

// noneMatch reports whether any If-None-Match field line lists tag under the
// weak comparison (W/ ignored) or is *, which matches any current
// representation (RFC 9110 §13.1.2).
func noneMatch(lines []string, tag string) bool {
	opaque := strings.TrimPrefix(tag, "W/")
	for _, line := range lines {
		for t := range strings.SplitSeq(line, ",") {
			t = strings.TrimSpace(t)
			if t == "*" || strings.TrimPrefix(t, "W/") == opaque {
				return true
			}
		}
	}
	return false
}
