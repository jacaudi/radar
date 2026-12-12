# HTTP Caching for `/v1/scan`

This page is the cache contract of `GET /v1/scan/{site}`: which `Cache-Control`
each answer carries, how the `ETag` is built, when the service answers `304`,
how GeoJSON is compressed, the CORS headers, and the canonical URL a cache
should see. The OpenAPI document at `/openapi.json` declares the same headers.

## Cache-Control

| Answer | `Cache-Control` |
|---|---|
| `200` or `304` for the latest scan, or for an `at=` scan that can still change | `max-age=30, stale-while-revalidate=60, stale-if-error=300` |
| `200` or `304` for an `at=` scan that can no longer change | `max-age=86400, immutable` |
| Every `4xx` and `5xx` (`queue_full` keeps `Retry-After: 2`) | `no-store` |

- **Latest.** `max-age=30` matches the 30 s default of `DISCOVERY_TTL_SECONDS`,
  the service's own interval for looking for a newer scan. A cache may serve the
  stored copy for 60 s more while it revalidates, and for 300 s while the
  service fails ([RFC 5861](https://www.rfc-editor.org/rfc/rfc5861.html)).
- **Pinned.** An `at=` answer is pinned only when all four hold:
  1. `at` is more than 30 minutes ago. Past that point a past `at` always
     resolves to the same scan, from the archive. Inside it, the answer comes
     from the live view and can still move as that view catches up.
  2. The served scan is `complete`.
  3. The archive listing that found the scan also holds a later volume of the
     site. That listing covers the UTC day of `at`, so when the next volume
     starts after midnight the answer stays on the short policy.
  4. Every overlay the request named was drawn (`"drawn":true` in the
     metadata's `overlays`). An overlay's product can be published after
     the scan, and the answer then changes.

  The pin assumes, as `at=` itself does, that volumes reach the archive in
  the order they started: a volume that arrived after a later one would
  leave the wrong scan pinned for the day.

  `immutable` tells a browser not to revalidate during the day
  ([RFC 8246](https://www.rfc-editor.org/rfc/rfc8246.html)). A day, and not a
  year, lets a release that redraws the scan reach callers the next day.
- **Errors.** A `404 no_recent_scan` would otherwise be cacheable by default
  ([RFC 9110 §15.1](https://www.rfc-editor.org/rfc/rfc9110.html#section-15.1)),
  and a cached one would hide the scan that arrives seconds later.

There is no `s-maxage`, which forbids serving stale
([RFC 9111 §5.2.2.10](https://www.rfc-editor.org/rfc/rfc9111.html#section-5.2.2.10)),
and no `public`, which requests without `Authorization` do not need
([RFC 9111 §3](https://www.rfc-editor.org/rfc/rfc9111.html#section-3)).

## ETag

Every `200` and `304` carries a weak entity tag: `W/"<32 hex digits>"`, with
`-gzip` inside the quotes for gzip-coded GeoJSON. The hash covers:

- what identifies the rendered payload: source, site, product, requested
  product, format, the scan's identity and how much of the volume it holds,
  size, range, centre and dBZ floor;
- the tilt, when a tilt other than 1 was asked for (`tilt=1` shares the tag of
  the request without one);
- the `overlay` names requested, sorted and without repeats, and the object
  each one matched, such as the NST file of `storm_tracks` (or none): the tag
  changes when the NST for the scan is published, and `overlay=a,b`,
  `overlay=b,a` and `overlay=a,a,b` share one;
- `track_limit`, when it is not `auto` (`track_limit=auto` shares the tag of
  the request without one);
- `prob_min`, when it is not `auto` (`prob_min=auto` shares the tag of the
  request without one). The ProbSevere file matched is part of the overlay
  names' entry above, so the tag changes when a newer file for the scan
  reaches the bucket;
- the `require` value it was served under;
- the service version, so a release that draws the same scan differently gets
  a new tag;
- a digest of the service's configuration, so a style change does too;
- `encoding` (`raw` or `base64`): one payload, two bodies.

It leaves out `data_age_seconds`, `at` (two `at` values that resolve to one
scan share a tag) and every unknown query parameter.

The tag is weak because one tag covers bodies that are not byte-identical. A
`base64` body embeds `data_age_seconds`, which changes on every response. One
render repeated in two processes on one machine gives identical bytes, but the
service runs on both amd64 and arm64, where Go may round floating point
differently ([The Go spec, Floating-point operators](https://go.dev/ref/spec#Floating_point_operators)).
`If-None-Match` compares weakly anyway
([RFC 9110 §13.1.2](https://www.rfc-editor.org/rfc/rfc9110.html#section-13.1.2)).

## Conditional Requests

A request whose `If-None-Match` lists the tag of the representation it would
get is answered `304 Not Modified` with no body. The comparison is weak: `W/`
is ignored, and any tag in the list can match. `*` matches whatever the
request would get, so it is a `304` only when that is a `200`; a request that
would fail gets the error
([RFC 9110 §13.2.1](https://www.rfc-editor.org/rfc/rfc9110.html#section-13.2.1)).

- The `304` carries `ETag`, `Cache-Control`, `Vary` (raw GeoJSON only) and the
  CORS headers. It leaves out `Content-Type` and `X-Radar-Metadata`
  ([RFC 9110 §15.4.5](https://www.rfc-editor.org/rfc/rfc9110.html#section-15.4.5)).
- An explicit tag is checked once the scan is found and before it is rendered,
  so the matching scan is neither downloaded nor rendered. With `require`,
  newer scans that fail it are still judged first, as without a tag. Two
  answers do render: `*`, and an `at=` scan read from the archive that the
  service has not rendered yet, whose completeness is in the file the pinned
  policy needs.
- A tag of the other content coding is not a match: a gzip tag sent without
  `Accept-Encoding: gzip` gets a full `200`.
- The service sends no `Last-Modified` and ignores `If-Modified-Since`.
- The Go client, `radarclient`, sends no conditional header, so it never sees a
  `304`.

## Compression

Raw GeoJSON (`format=geojson`, `encoding=raw`) is the one representation that
is compressed.

- It is sent with `Content-Encoding: gzip` when `Accept-Encoding` lets gzip
  through: `gzip` or `x-gzip` with a non-zero weight, or else `*` with one.
  Without `Accept-Encoding`, or with `identity` only, it is sent uncompressed.
  The decoded body is byte-identical to the uncompressed one.
- Every raw GeoJSON `200` and `304`, compressed or not, carries
  `Vary: Accept-Encoding`
  ([RFC 9110 §12.5.5](https://www.rfc-editor.org/rfc/rfc9110.html#section-12.5.5)).
- PNG is already deflate-compressed, and `base64` is not GeoJSON's media type:
  neither is compressed, and neither carries `Vary`.
- Compression runs on every GeoJSON `200`, so it uses gzip's fastest level:
  on an 11.5 MB storm GeoJSON it gives 31.9% of the size in about 80 ms, where
  the default level gives 29.8% in about 160 ms.
- Brotli is not offered. On the same GeoJSON, brotli at quality 4 and 6 is
  only 2.1% and 7.7% smaller than gzip's default level at 3.8 and 7.2 times
  its time, and at quality 11 it takes 42 s.

A gateway in front of the service should not compress GeoJSON again, and must
pass the `ETag` through unchanged.

## CORS

Every `/v1/scan` response, whatever its format, encoding or status, carries:

```
Access-Control-Allow-Origin: *
Access-Control-Expose-Headers: X-Radar-Metadata, ETag
```

A map page on another origin (MapLibre, Leaflet) can then read the image, the
GeoJSON, the error envelope, `X-Radar-Metadata` and `ETag`. `*` needs no
`Vary: Origin`. A plain `GET` with no custom request header is not
preflighted, so there is no `OPTIONS` handler
([Fetch, CORS protocol](https://fetch.spec.whatwg.org/#http-cors-protocol)).
The browser's own cache revalidates with `If-None-Match` for the page. A page
script that sets `If-None-Match` itself sends a header that is not
CORS-safelisted, so the browser preflights it, and the preflight gets
`405`.

## HEAD

`HEAD /v1/scan/{site}` answers with the status and every header field `GET`
would, `Content-Length` included, and no body
([RFC 9110 §9.3.2](https://www.rfc-editor.org/rfc/rfc9110.html#section-9.3.2)).
It finds and renders the scan as `GET` does.

## Canonical URL

A cache keys on the URL as a string, so one image should have one URL:

- the site upper case, in one form: `KATX` and `ATX` are two URLs for one
  image. `radar frames` uses the four-letter ICAO;
- the query parameters sorted by name, as Go's `url.Values.Encode` sorts and
  escapes them (`radarclient` builds its queries that way);
- defaults left out: `source=l2`, `format=png`, `encoding=raw`, `width=1000`,
  `height=1100`, `range_km=150`, `tilt=1`;
- no unknown parameters. The service ignores them, but each one is a separate
  cache entry in front of it;
- `at` in UTC, RFC 3339 with `Z` and whole seconds;
- `overlay` names sorted and listed once;
- `track_limit=auto` and `prob_min=auto` left out: they are the defaults.

The pinned URL of a scan is `at=<scan_time>`, with `scan_time` taken from
`X-Radar-Metadata`. It resolves to the same scan, because `at` serves the
newest volume that started at or before it. `radar frames --from` fetches its
frame that way:

```
/v1/scan/KATX?at=2026-12-11T23%3A24%3A41Z&format=geojson&source=l3
```

## Data Age Under Caching

`data_age_seconds` in `X-Radar-Metadata` is the scan's age when the service
produced the response. A cache replays the stored header, so a cached copy is
older than it says. Compute the true age from `scan_time`, or add the HTTP
`Age` a cache sends
([RFC 9111 §5.1](https://www.rfc-editor.org/rfc/rfc9111.html#section-5.1)).
