# Using the radarclient Go Client

This task guide and reference shows how to call a running radar service from
Go with the `radarclient` package. The import path is
`github.com/jacaudi/radar/radarclient`.

## Install

```bash
go get github.com/jacaudi/radar/radarclient
```

The module needs Go 1.26.10 or newer (`go.mod`). `radarclient` is the
module's only public package; everything else is internal. Import it once;
the site helpers are re-exported from the same package:

```go
import "github.com/jacaudi/radar/radarclient"
```

## Create a Client

```go
c, err := radarclient.New(radarclient.Config{
	BaseURL:   "http://localhost:8080",
	UserAgent: "my-app/1.0",
})
if err != nil {
	return err // bad configuration; New never panics
}
```

A `Client` is safe for concurrent use. Build one and share it.

| `Config` field | Default | Meaning |
|---|---|---|
| `BaseURL` | none, required | The service root, for example `http://radar:8080`. Must use `http` or `https`, have a host, and carry no query or fragment. Trailing slashes are trimmed. |
| `Timeout` | `radarclient.DefaultTimeout` (60 s) | The deadline for **each attempt**, headers and body together. Zero or negative selects the default. |
| `UserAgent` | empty, not sent | Sent as the `User-Agent` header when non-empty. |
| `Transport` | a clone of `http.DefaultTransport` | The base `http.RoundTripper`. Retries and OpenTelemetry tracing always wrap it. |

Things to know:

- **No redirects.** A 3xx answer is returned as an `*APIError` carrying that
  status, so a `BaseURL` that points at a proxy fails loudly.
- **Default transport.** TLS 1.3 minimum, a 5 s dial and handshake timeout,
  at most 10 idle and 25 total connections per host. There is deliberately no
  response-header timeout, because a render takes seconds before the first
  byte.
- **There is no `*http.Client` setting.** It would discard the retry policy.
  Set `Transport` to change proxies or TLS.
- **Overall deadline.** `Timeout` bounds one attempt. Bound the whole call
  with the `context.Context` you pass in.

Sources: `radarclient/client.go` (`Config`, `New`, `DefaultTimeout`,
`defaultBaseTransport`).

## Fetch a Scan

`PNG` and `GeoJSON` take a context, a site, and any number of options. Both
return a `*Scan`: `Data` holds the payload bytes and `Metadata` the parsed
envelope.

```go
ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
defer cancel()

png, err := c.PNG(ctx, "KATX",
	radarclient.WithSource(radarclient.SourceL2),
	radarclient.WithWidth(1200),
	radarclient.WithRangeKM(150),
)
if err != nil {
	return err
}
if err := os.WriteFile("katx.png", png.Data, 0o600); err != nil {
	return err
}

geo, err := c.GeoJSON(ctx, "KTLX",
	radarclient.WithSource(radarclient.SourceL3),
	radarclient.WithMinDBZ(20),
)
```

The site is checked locally first, in either identifier form (`ATX`, `KATX`,
any case). An unknown site returns `ErrUnknownSite` with no network request.

### Options

| Option | Applies to | Meaning |
|---|---|---|
| `WithSource(SourceL2 or SourceL3)` | both | Level II or Level III data. Unset uses the service default, `l2`. |
| `WithProduct(string)` | both | One of the `Product…` constants: `ProductBaseReflectivity` (Level II default); `ProductN0B` (Level III default) or `ProductN0Q`; on both sources `ProductVelocity` (kt), `ProductCorrelationCoefficient` (unitless) and `ProductDifferentialReflectivity` (dB). A product the source does not serve is `ErrUnsupported`. An empty string is ignored. See [Radar products](schema/products.md). |
| `WithEncoding(EncodingRaw or EncodingBase64)` | both | How the service wraps the answer; see below. |
| `WithRequire(RequireSweep or RequireVolume)` | both | Serve only a full image: `RequireSweep` a 360° sweep, `RequireVolume` a complete volume. An empty string is ignored. An older service ignores the parameter and may still serve a partial. |
| `WithAt(time.Time)` | both | Serve the newest scan whose volume started at or before the time, within 20 minutes; else `ErrNoRecentScan`, also with `WithRequire` when no volume in the window meets it. Sent in UTC, whole seconds. More than a minute ahead of the service's clock is `ErrUnsupported`. The zero time is ignored. An older service ignores the parameter and serves the newest scan. |
| `WithTilt(int)` | both | Serve the n-th distinct elevation angle, 1 the lowest. Level III reflectivity has tilts 1 to 6 (`N0B`, `NAB`, `N1B`, `NBB`, `N2B`, `N3B`), each the product's slot; a Level II volume has its VCP's. Below 1, or past a Level III product's tilts, is `ErrUnsupported`; a tilt the scan does not have is `ErrNoRecentScan`. Zero is ignored. An older service ignores the parameter and serves tilt 1. |
| `WithOverlays(...Overlay)` | both | Draw overlays over the scan. `OverlayStormTracks` draws the radar's storm cells with their forecast tracks, `OverlayStormTrackHistory` with their past tracks, and both together draw both. The tracks come from the newest NST whose volume started at or before the scan, at most 20 minutes earlier, so the newest scan usually gets the previous volume's. `OverlayProbSevere` outlines the NOAA/CIMSS ProbSevere storm objects (contiguous US only) of the newest MRMS file timed at or before the scan, at most 20 minutes earlier, coloured and labelled by their probability of any severe hazard; see `WithProbMin`. `Metadata.Overlays` says whether they were drawn. No overlays is ignored. An unknown name is `ErrUnsupported`. An older service ignores the parameter and draws nothing. |
| `WithProbMin(ProbMin)` | both | The lowest ProbSevere, in percent, an object of `OverlayProbSevere` needs to be drawn: `ProbMinAuto` (the default: 30 on a PNG; in GeoJSON every object) or `ProbMinPercent(n)`, 0 to 100, for both formats. Without `OverlayProbSevere`, or out of range, it is `ErrUnsupported`. An empty value is ignored. An older service ignores the parameter. |
| `WithTrackLimit(TrackLimit)` | both | How many storm cells `WithOverlays`' storm tracks draw: `TrackLimitAuto` (the default: on a PNG the strongest by maximum reflectivity, at most 12 at the default size scaled by map area, none within 50 px of a stronger one; in GeoJSON every cell), `TrackLimitAll`, or `TrackLimitN(n)` for the n strongest, 1 to 50. Without a storm-track overlay, or out of range, it is `ErrUnsupported`. An empty value is ignored. An older service ignores the parameter and draws every cell. |
| `WithWidth(int)`, `WithHeight(int)` | PNG | Pixels, 200 to 4000. Service defaults 1000 and 1100. |
| `WithRangeKM(float64)` | PNG | Plotted range, 10 to 460 km. Service default 150. |
| `WithCenter(lat, lon)` | PNG | Re-centres the map; both values are always sent together. |
| `WithMinDBZ(float64)` | GeoJSON | Isoband floor, -32 to 95. Omit it to use the service's `GEOJSON_MIN_DBZ`. Reflectivity products only: with any other product it is `ErrUnsupported`. |

A PNG-only option passed to `GeoJSON`, or `WithMinDBZ` passed to `PNG`, is a
compile error rather than a 400 from the service. The client does not repeat
the service's numeric bounds: an out-of-range value returns an error that
matches `ErrUnsupported`. The client has no option for the service's `view`
parameter.

### Raw or Base64 Encoding

`EncodingRaw` (the default) returns the payload under its own media type with
the metadata in the `X-Radar-Metadata` header. `EncodingBase64` returns one
JSON body holding both. `Scan.Data` is byte-identical either way, so use
base64 only when something between you and the service cannot carry binary.

Sources: `radarclient/options.go`, and the bounds in `internal/server/scan.go`.

## Read the Metadata

```go
m := png.Metadata
fmt.Println(m.Site, m.ICAO, m.Source, m.Product, m.ScanTime, m.DataAgeSeconds)
```

| Field | Type | Meaning |
|---|---|---|
| `Site`, `ICAO` | `string` | The three-letter and four-letter site codes. |
| `Source` | `Source` | Compares with `SourceL2` and `SourceL3`. |
| `Product`, `RequestedProduct` | `string` | What was served and what was asked for. Level III serves `ProductVelocity`, `ProductCorrelationCoefficient` and `ProductDifferentialReflectivity` from NWS products (`N0G`, `N0C`, `N0X` at tilt 1; `N1C` for `ProductCorrelationCoefficient` with `WithTilt(3)`), and then `Product` names that key while `RequestedProduct` keeps the product's name. Otherwise they are equal: a request for `N0B` never falls back to `N0Q`, and `N0Q` is served only when asked for by name. A Level III reflectivity tilt above 1 is its own product: `WithTilt(3)` reads `N1B` in both. |
| `Format` | `string` | `png` or `geojson`. |
| `ScanTime` | `time.Time` | The scan time, in UTC. |
| `ElevationDeg` | `float64` | The served sweep's elevation angle. |
| `Tilt` | `int` | The served sweep's tilt: its 1-based index among the scan's distinct angles. 0 from a service older than tilts. |
| `VCP` | `int` | The volume coverage pattern. |
| `BBox` | `[]float64` | The extent of the data, not of the rendered view. Nil is a normal value (for example an empty GeoJSON). |
| `DataAgeSeconds` | `float64` | Age of the scan, recomputed on every request. |
| `Complete` | `bool` | Whether the volume was complete. |
| `ServiceVersion` | `string` | The service build that answered. |
| `Overlays` | `[]OverlayStatus` | One per overlay asked for with `WithOverlays`, in name order; nil without. `Drawn` is false when the radar published nothing to draw, which for the newest scan's storm tracks is not rare. A drawn storm-track status has the `VolumeTime` its tracks are from, its `Cells` (zero for a volume without storms) and how many of them were `Shown` under `WithTrackLimit`. A service older than `track_limit` sends no `shown`, so `Shown` is 0 there even for a drawn overlay. A drawn ProbSevere status has the file's `ValidTime` and `Product` (such as `ProbSevere 3.0`), how many `Objects` met the view (the PNG's map, or the scan's extent in GeoJSON) and how many of them were `Shown` under `WithProbMin`. |

Source: `radarclient/metadata.go`. A response with a missing or malformed
metadata envelope is a plain error, not an `*APIError`.

## Handle Errors

Every failure the service reports is an `*APIError` with the service's
`Code`, a short `Detail` and the HTTP `Status`. It unwraps to one of six
sentinels, so branch with `errors.Is` and read the detail with `errors.As`:

```go
_, err := c.PNG(ctx, "KATX")
var apiErr *radarclient.APIError
switch {
case err == nil:
case errors.Is(err, radarclient.ErrQueueFull):
	// the service is saturated; try again later
case errors.Is(err, radarclient.ErrNoRecentScan):
	// the site has no fresh data
case errors.As(err, &apiErr):
	fmt.Println(apiErr.Code, apiErr.Status, apiErr.Detail)
default:
	// a transport failure, or a response the client could not read
}
```

| Sentinel | Wire code | Status |
|---|---|---|
| `ErrUnknownSite` | `unknown_site` | 400, also raised locally |
| `ErrUnsupported` | `unsupported` | 400 |
| `ErrNoRecentScan` | `no_recent_scan` | 404 |
| `ErrDecodeFailed` | `decode_failed` | 502 |
| `ErrQueueFull` | `queue_full` | 503 |
| `ErrInternal` | `internal`, or any unknown code | 500, or any other failure status |

Transport failures are wrapped with the method and path only, never the full
URL, and keep their cause, so `errors.Is(err, context.DeadlineExceeded)` works.

### What Is Retried

Retries depend on the HTTP status, not the error code. Delays start at up to
1 s, double up to 30 s, and an integer `Retry-After` header replaces them.

| Outcome | Attempts in total |
|---|---|
| Network error, 500, 408 or 429 | 4 |
| 503 (`queue_full`) | 2 |
| Everything else, including 400, 404, 502 and 504 | 1 |

A cancelled context stops the retries at once, and a timeout while reading
the body is returned without a retry. Sources: `radarclient/errors.go`,
`internal/httpretry/transport.go`.

## Site Helpers

```go
radarclient.IsValidSite("katx")      // true
radarclient.NormalizeSite(" katx ")  // "KATX"
code, km := radarclient.NearestSite(47.6, -122.3) // closest site's code, and distance in km
```

`NearestSite` returns the three-letter code, which you can pass straight to
`PNG` or `GeoJSON`. The table holds 163 sites. Sources: `radarclient/sites.go`,
`internal/sites/sites.go`, `internal/sites/sites.json`.

[← Back to README](../README.md)
