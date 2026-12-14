# Running the radar Container

This task guide builds, runs, configures and operates the radar container
image. The image is the **Go service** (`cmd/radar`): a static binary on a
distroless `nonroot` base, serving the `/v1/scan/{site}` contract and its error
envelope.

## 0. Prerequisites

- Docker or podman. No AWS credentials: both NOAA buckets are read unsigned.
- Memory: the service logs its worst case at startup, as
  `worst_case_resident_mb` — `CACHE_MAX_BYTES` plus 250 MB per render worker.
  Size the container limit above it. In a container the Go runtime also sets
  `GOMEMLIMIT` to 85% of the cgroup limit.
- No emulation is needed on Apple Silicon: the image is native on
  **linux/amd64** and **linux/arm64**.

## 1. Build

```bash
task build                # this machine's architecture, tagged radar:dev
task build:multiarch      # linux/amd64 + linux/arm64
```

`task build` first runs `task licenses`, which writes
`.github/licenses/THIRD_PARTY_LICENSES` (copied into the image as
`/THIRD_PARTY_LICENSES`, beside `/NOTICE`). The build context is the repository
root. The builder stage always runs on the build host and cross-compiles
(`CGO_ENABLED=0`), so a multi-arch build never emulates the Go toolchain; the
Go builder image must be 1.26.10 or newer (`GOTOOLCHAIN=local`, so an older one
fails rather than downloading a toolchain).

Overrides: `CONTAINER_CLI=podman`, `BUILD_FLAGS=…`, `IMAGE=…`. With docker,
`task build:multiarch` needs a buildx builder to push or load the manifest list
(`BUILD_FLAGS="--push"`). With podman it builds the manifest list `IMAGE`
(`task build:multiarch CONTAINER_CLI=podman BUILD_FLAGS="--format docker"`;
podman drops `HEALTHCHECK` from OCI-format images), pushed afterwards with
`podman manifest push`.

Version, commit and build date are stamped in at build time
(`VERSION`, `COMMIT`, `DATE` build
args; the `task` targets pass the commit and date).

## 2. Run

```bash
docker run -d --name radar-dev \
  -p 8080:8080 -p 9090:9090 --stop-timeout 60 \
  -e READY_FAIL_ON_QUEUE_FULL=false `# single-replica: no sibling to shed to` \
  radar:dev
```

| Port | Serves |
|---|---|
| 8080 (`PORT`) | the API: `/v1/scan/{site}`, `/health`, `/ready`, `/openapi.json`, `/docs` |
| 9090 (`ADMIN_PORT`) | `/metrics` only |

**`/metrics` is on the admin port, not 8080.** Publish 9090 only to your
scraper, and keep it off any ingress.

On `SIGTERM` the service marks itself not ready, waits `SHUTDOWN_DRAIN_SECONDS`
for the endpoint to be withdrawn, then stops accepting requests and lets
in-flight renders finish for up to `SHUTDOWN_TIMEOUT_SECONDS`. Keep the
orchestrator's grace period (`--stop-timeout`, `terminationGracePeriodSeconds`)
above their sum (25 s at the defaults); 60 s leaves headroom.

The image has no shell and no curl. Logs are JSON on stdout, at `LOG_LEVEL`.

Every `GET` (or `HEAD`) `/v1/scan/{site}` request writes one line,
`"msg":"scan"`, after its response:

```json
{"time":"…","level":"INFO","msg":"scan","method":"GET","path":"/v1/scan/KATX","status":200,"duration_ms":1853,"bytes":518364,"site":"KATX","source":"l2","format":"png","product":"N0B","scan_time":"2026-12-03T20:01:02Z","data_age_seconds":50.7,"complete":true}
```

- A string field with no value is left out, not written as `""`. Numbers and
  booleans are always written, so `0` and `false` are real values.
- `error` is the envelope's code (`unknown_site`, `queue_full`, …), absent on
  success. `scan_time`, `data_age_seconds` and `complete` appear only when a
  scan was served.
- `product` is the served product on success and the requested one on failure
  (absent means the source's default). `require` is absent when not sent;
  `source` and `format` are absent only when sent empty.
- `method`, `path`, `site` and the other request strings are logged as sent,
  cut to 128 bytes.
- `bytes` is the body the handler wrote; a `HEAD` request logs it too, though
  none is sent.
- `status` is the first status the response carried. It is `0` only when the
  handler aborted without writing anything.
- The level is `WARN` when the service failed (the line then carries `cause`,
  and `s3_code`/`s3_status` for an S3 error; `s3_code` is absent when S3 sent
  none) or a scan answered any other 5xx
  (`decode_failed`, `queue_full`). A client that hung up mid-render is `INFO`
  with `client_gone: true`. Every other scan is `INFO`.
- `/health`, `/ready`, `/docs`, `/openapi.json`, unknown routes and
  wrong-method requests (such as `POST /v1/scan/KATX`, a 405) log
  `"msg":"request"` at `DEBUG` only, so probes never reach `INFO`. A panic on
  any of them is `WARN`.

## 3. Configuration

Configuration is **environment-only**. Every variable below is optional; the
defaults are declared once in `internal/config`. A variable that is set but
**blank** is refused at startup, as is any invalid value or out-of-range
number: the process logs the reason and exits non-zero rather than starting
degraded.

```bash
docker run --rm -e PORT=notanumber radar:dev; echo "exit=$?"     # exit=1
docker run --rm -e CACHE_MAX_BYTES= radar:dev; echo "exit=$?"    # exit=1 (set but empty)
```

### Server and Data

| Variable | Default | Meaning |
|---|---|---|
| `PORT` | `8080` | API port |
| `ADMIN_PORT` | `9090` | `/metrics` port |
| `LOG_LEVEL` | `INFO` | `DEBUG`, `INFO`, `WARNING`, `ERROR`, `CRITICAL` |
| `S3_BUCKET_L2` | `unidata-nexrad-level2-chunks` | Level II bucket |
| `S3_BUCKET_L2_ARCHIVE` | `unidata-nexrad-level2` | Level II archive bucket, read only for `at=` |
| `S3_BUCKET_L3` | `unidata-nexrad-level3` | Level III bucket |
| `S3_BUCKET_MRMS` | `noaa-mrms-pds` | MRMS bucket, read only for `overlay=prob_severe` |
| `AWS_REGION` | `us-east-1` | bucket region |
| `DISCOVERY_TTL_SECONDS` | `30` | how long a discovered latest scan is reused |
| `MAX_PAYLOAD_BYTES` | `67108864` | largest response payload |
| `CACHE_MAX_BYTES` | `268435456` | payload cache size |
| `CACHE_MAX_ENTRIES` | `256` | payload cache entries |
| `RANGE_LIMIT_KM` | `230` | range clip, 10–460 |

### Rendering and Queue

| Variable | Default | Meaning |
|---|---|---|
| `RENDER_WORKERS` | `min(4, CPUs)`, at least 1 | concurrent renders; no upper limit when set |
| `RENDER_QUEUE_DEPTH` | `2 × RENDER_WORKERS` | waiting renders admitted beyond the workers |
| `RENDER_QUEUE_TIMEOUT` | `10` | seconds a request waits for a worker, 0.1–40 |
| `GEOJSON_MIN_DBZ` | `20` | GeoJSON capture floor; `?min_dbz=` overrides it per request (GeoJSON and reflectivity only), range -32..95 |
| `GEOJSON_DBZ_LEVELS` | `20,80,5` | reflectivity contour start, stop (exclusive), step; other products have fixed levels |
| `GEOJSON_DECIMATE` | `1` | GeoJSON gate decimation |

PNG styling, all optional: `RENDER_DPI` (100), `RENDER_BORDER_PX` (15),
`RENDER_VMIN` (5), `RENDER_VMAX` (75), `RENDER_CMAP` (`NWSRef`) (these three
and the clutter settings apply to reflectivity only),
`RENDER_CLUTTER_FILTER` (true), `RENDER_CLUTTER_MIN_DBZ` (15),
`RENDER_CLUTTER_MIN_RHOHV` (0.85), `RENDER_DESPECKLE_SIZE` (10),
`RENDER_CITIES_MAX_SCALERANK` (8), and the booleans `RENDER_SHOW_LAKES`,
`_BORDERS`, `_CITIES`, `_COUNTIES`, `_ROADS`, `_PEAKS`, `_COLORBAR`,
`_SCALE_BAR`, `_NORTH_ARROW`, `_FOOTER`, `_RADAR_MARKER` and
`RENDER_DECONFLICT_LABELS`, all true by default.

### Readiness, Prewarm and Shutdown

| Variable | Default | Meaning |
|---|---|---|
| `READY_REQUIRE_SOURCES` | `l2,l3` | which source checks gate readiness |
| `READY_CACHE_SECONDS` | `30` | refresher interval for network checks; older than 3× is `stale` and failing |
| `READY_FAIL_ON_QUEUE_FULL` | `true` | whether sustained saturation flips readiness |
| `READY_QUEUE_SATURATED_SECONDS` | `15` | hysteresis window, in both directions |
| `PREWARM_TARGETS` | unset (off) | `SITE:source:format,…`, e.g. `KATX:l2:png,TLX:l3:geojson`; sites resolve as in the API |
| `PREWARM_INTERVAL_SECONDS` | `30` | how often prewarm polls for new scans |
| `PREWARM_MIN_RERENDER_SECONDS` | `120` | minimum gap between renders of one target |
| `SHUTDOWN_DRAIN_SECONDS` | `5` | wait after going not-ready, before closing the listeners |
| `SHUTDOWN_TIMEOUT_SECONDS` | `20` | how long in-flight requests get to finish |

## 4. Exercise It with curl

**Health** — touches no dependency:

```bash
curl -s http://localhost:8080/health
# {"status":"ok","version":"development","uptime_seconds":3.583}
```

**A Level II PNG.** `-D -` prints the headers; `X-Radar-Metadata` carries the
site, product, scan time, bbox, data age and whether the volume was complete:

```bash
curl -s --max-time 120 -D - -o katx.png \
  "http://localhost:8080/v1/scan/KATX?source=l2&format=png"
```

Expect an `image/png` of about 300 KB, 1000×1238 at the defaults. A cache miss
took about 1.8 s on the reference scans; a hit is milliseconds.

The requested `height` (default 1100) is the map's. The colour bar (0.50 in)
and footer (0.88 in) are added beneath it, and scale with `RENDER_DPI`.
`RENDER_SHOW_COLORBAR=false` and `RENDER_SHOW_FOOTER=false` remove one each;
with the footer off its line moves to a 0.30 in strip above the map. The image
carries the scan time, never an age: it is cached, so read `data_age_seconds`
in the header, recomputed on every request. A copy an HTTP cache replays is
older than its `data_age_seconds`; [HTTP caching](schema/scan-http-caching.md#data-age-under-caching)
has the whole cache contract.

**A Level III GeoJSON**:

```bash
curl -s --max-time 60 -D - -o katx.geojson \
  "http://localhost:8080/v1/scan/KATX?source=l3&format=geojson"
jq '.type, (.features | length), .features[0].properties' katx.geojson
curl -s "http://localhost:8080/v1/scan/KSGF?source=l3&format=geojson&min_dbz=35"
```

**A full image only.** A Level II scan can be partial, a pie slice of the
sweep. `require=sweep` serves the newest image whose sweep spans 360°, and
`require=volume` the newest whose volume is complete (nearly always one volume
behind, since the newest is rarely done). Without `require` nothing changes:

```bash
curl -s -o katx.png "http://localhost:8080/v1/scan/KATX?require=sweep"
```

Any other value, an empty one included, is `400 unsupported` (`require must be
sweep or volume`). When no recent scan qualifies the answer is `404
no_recent_scan` (`no l2 scan for ATX meets require=sweep`), never a partial
image. Level III scans are always whole, so `require` does nothing there.

**A past scan.** `at` serves the newest scan whose volume started at or before
`at`, within 20 minutes:

```bash
curl -s -o katx.png "http://localhost:8080/v1/scan/KATX?at=2026-11-30T16:20:00Z"
```

`at` is RFC 3339; encode a `+` offset as `%2B`. Anything else, an empty value
and the zero time `0001-01-01T00:00:00Z` included, is `400 unsupported` (`at must be an RFC 3339 time such as
2026-11-30T16:20:00Z (encode + as %2B)`); more than a minute ahead of the
service's clock is `400 unsupported` (`at is in the future`). When no volume
started in the 20 minutes up to `at` the answer is `404 no_recent_scan` (`no l2
scan for ATX in the 20 minutes up to 2026-11-30T16:20:00Z`); with `require` set,
also when none in the window meets it (`… meets require=volume`). Works with
`require` and either source.

A Level II image shows one sweep, which can start minutes after its volume: the
request above serves the 16:17:08 volume, and `scan_time` reads 16:20:46. Level
II reaches back to about 2016-06-02 (older volumes stored only as `.gz` return
`502 decode_failed`); the exact cut-over varies by site. `data_age_seconds` counts from the object's upload, and
for archive objects from before about August 2025 that is the date the bucket
was copied, not the scan's.

Within 30 minutes of now the answer comes from the live view and can change as
it catches up. That view can trail S3 by `DISCOVERY_TTL_SECONDS`, by 10 minutes
in its stale-fallback state, or for a prewarmed target by about 3 minutes at
the defaults, so right after an outage an `at` near now can be 404 for a while.
An aborted volume takes about 6 minutes to reach the archive, so an `at` inside
one two or more volumes back gets the volume before it, or 404.
`require=volume` there trusts the chunks' end marker. Older than 30 minutes, an
`at` always resolves to the same scan. An archive ingest stall longer than that
30-minute live window would make the service serve an older volume without an
error; none has been seen (809 of 809 volumes reached the archive within 0–2 s).

Deploy the service before clients send `at`: an older release ignores the
parameter and silently serves the newest scan.

**A higher tilt.** `tilt` picks the elevation angle: `1` is the lowest (the
default), `2` the next, and so on. It counts distinct angles, so the SAILS
repeats of the lowest angle and the paired scans below 1.8° are one tilt each.
Level III reflectivity has six tilts, `N0B`, `NAB`, `N1B`, `NBB`, `N2B` and
`N3B` (0.5°, 0.9°, 1.3°, 1.8°, 2.4° and 3.1° under the VCPs in use in December
2026). A Level II volume has as many as its VCP: 9 in VCP 35, 15 in VCP 215.

```bash
curl -s -o katx-t3.png "http://localhost:8080/v1/scan/KATX?tilt=3"
```

The image's footer (`KATX  •  1.3° (tilt 3) base reflectivity  •  …`) and
the `X-Radar-Metadata` header (`"elevation_deg":1.2744140625,"tilt":3`) name the
served tilt and its angle. A Level III tilt is served as its own product, so
`product` reads `N1B` for `tilt=3`. Level III upper tilts are made once per
volume, so the newest can be a volume older than the newest `N0B`. A Level
III tilt is the product's slot: VCPs 31 and 32 make no `NAB` or `NBB` and put
`N1B`–`N3B` at other angles, so there `tilt=2` serves the newest `NAB` of
today or yesterday, which can be hours old. Check `scan_time`;
`elevation_deg` always reports the served angle.

Anything other than a whole number of 1 or more, an empty value included, is
`400 unsupported` (`tilt must be a whole number of 1 or more, such as
tilt=2`), and so is a Level III tilt past the product's (`tilt must be 1 to 6
for l3 product N0B (N0B NAB N1B NBB N2B N3B)`). A tilt the VCP does not have
is `404 no_recent_scan` listing the ones it has (`VCP 35 has no tilt 10; its
tilts are 1=0.5° 2=0.9° …`). A Level II volume still being written may not
have reached the tilt yet: the newest complete volume before it is served
instead. The `404` (`the volume has not scanned tilt 9 (8.0°); it has 1=0.5°
…`) stands when there is no such volume, and when a complete volume lacks the
tilt, as when AVSET ends a volume before its top tilts. `require` judges the
served tilt's sweep. With `at`, only the newest volume steps back this way: a
past volume without the tilt is the `404`. `tilt=1` is the request
without one, with the same cache entry and ETag.

**Other products.** `product` selects what is drawn. Both sources serve
`velocity` (kt), `correlation_coefficient` and `differential_reflectivity`
(dB) besides their reflectivity defaults:

```bash
curl -s -o katx-vel.png "http://localhost:8080/v1/scan/KATX?product=velocity"
curl -s -o katx-cc.geojson "http://localhost:8080/v1/scan/KATX?source=l3&product=correlation_coefficient&format=geojson"
```

Each product has its own colour scale, unit and GeoJSON bands. Only
reflectivity is floored and clutter-filtered, so `min_dbz` with another product
is `400 unsupported`. Level II velocity is not dealiased; Level III's is.
`tilt` works with them too: Level III serves `velocity` at tilts 1–3
(`N0G`, `NAG`, `N1G`) and the dual-pol products at tilts 1–6, so
`?source=l3&product=correlation_coefficient&tilt=3` serves `N1C`.
[Radar products](schema/products.md) lists the products, their scales and
the sources of the scale points.

**Storm tracks.** `overlay` draws the radar's own storm-cell tracks (Level
III NST, product 58) over the scan, from either source and in either format.
Two names choose what is drawn; both draw each cell's current position and
storm ID:

| `overlay=` | Adds |
|---|---|
| `storm_tracks` | the forecast track: positions at 15, 30, 45 and 60 minutes |
| `storm_track_history` | the past track: up to ten past positions |
| `storm_tracks,storm_track_history` | both |

```bash
curl -s -D - -o lsx.png \
  "http://localhost:8080/v1/scan/KLSX?source=l3&at=2025-05-16T19:52:00Z&overlay=storm_tracks"
```

- **Which tracks.** The newest NST whose volume started at or before the scan,
  at most 20 minutes earlier. An NST is published about six minutes after its
  volume starts, so the newest scan usually gets the previous volume's tracks,
  5 to 10 minutes older than the echoes; an `at=` scan gets its own volume's.
- **The PNG** draws each cell's current position as an open circle with the
  storm ID beside it. The forecast is a solid line with a dot at each of the
  15, 30, 45 and 60 minute positions the radar forecast. The past track is a
  dashed line with a cross at each past position. A new cell has neither
  track. Storm IDs are placed before city names and never overlap a label or
  marker.
- **The GeoJSON** adds Point and LineString features after the isobands, in
  the same `features` array, each with `"layer":"storm_tracks"`, `storm_id` and
  `kind`: `current` always, `forecast_track` and `forecast` with
  `storm_tracks`, `past_track` and `past` with `storm_track_history`. The
  current and forecast points carry `minutes` (0, 15, 30, …), and every
  current point the cell's `max_dbz` (`null` when the product has none). Filter on
  `layer` to style them apart. The isobands are unchanged.
- **How many cells.** `track_limit` decides, so an outbreak does not bury the
  image in lines:
  - `auto`, the default: on a PNG, the strongest cells by maximum reflectivity
    (block 2's DBZM; the product's list order breaks ties), only cells on the
    map, at most 12 at the default size (scaled by map area, at least 3), and
    none within 50 px of a stronger kept cell. In GeoJSON every cell, since a
    client filters its own data.
  - `all`: every cell.
  - `1` to `50`: the n strongest; on a PNG, the n strongest on the map.

  `track_limit` without `overlay=storm_tracks` or `storm_track_history` is
  `400 unsupported`, and so is any other value (`track_limit must be auto,
  all or a whole number from 1 to 50`). `auto` is the request without it,
  with the same cache entry and ETag.
- **The metadata** reports each requested name, in name order:
  `"overlays":[{"name":"storm_tracks","drawn":true,"volume_time":
  "2025-05-16T19:49:43Z","cells":36,"shown":12}]`, where `shown` is how many
  of the `cells` were drawn; or `"drawn":false` when the radar published no
  NST in those 20 minutes. A volume without storms is drawn with
  `"cells":0`. Both names read the same NST, listed and downloaded once.

**ProbSevere.** `overlay=prob_severe` draws NOAA/CIMSS ProbSevere over the
scan: the machine-learning nowcast, per storm object, of the probability of
severe hail, severe wind, a tornado and any of those in the next hour
([CIMSS ProbSevere v3](https://cimss.ssec.wisc.edu/probsevere/ps/),
[file format](https://cimss.ssec.wisc.edu/probsevere/wp-content/uploads/sites/29/2025/11/ProbSevere_v3_FileDescription.docx.pdf)).
It is an MRMS product, not a NEXRAD one: one national file every two minutes,
covering the contiguous US only. The service reads it from the NOAA Open Data
Dissemination bucket `noaa-mrms-pds` (`S3_BUCKET_MRMS`,
[registry](https://registry.opendata.aws/noaa-mrms-pds/)), which keeps every
file since 2020-10-14, so `at=` works for it too.

```bash
curl -s -D - -o ilx.png \
  "http://localhost:8080/v1/scan/KILX?at=2026-06-17T22:02:00Z&overlay=prob_severe"
```

![ProbSevere objects over KILX on 2026-06-17](images/prob-severe-kilx.png)

- **Which file.** The newest file timed at or before the scan's start (a Level
  II volume's start, a Level III cut's time), at most 20 minutes earlier, as
  for the storm tracks. Files are timed every two minutes. On a quiet day they
  reach the bucket a median 105 s later, so a live scan gets a file two to
  four minutes older than its start. On a busy day the feed can fall behind by
  5 to 19 minutes (2026-06-25 evening); the outlines are then that much older
  than the echoes, which `valid_time` shows.
  Each file is downloaded once for every site and request, and the three
  newest stay decoded.
- **The PNG** outlines each object in the colour of its ProbSevere, the
  probability of any severe hazard, on a dark edge, and labels it with that
  number. The colours follow the order of the NWS AWIPS ProbSevere display:
  grey at 0%, violet, blue, light blue, pale at 50%, pink, then magenta from
  70%. Objects are never filled, so the reflectivity under them reads as it
  is. Labels are placed after storm IDs and before city names, and never
  overlap a label or marker.
- **The GeoJSON** adds a Polygon feature per object after the isobands (and
  after any storm-track features), with `"layer":"prob_severe"`, `id` and
  `prob_severe`, `prob_hail`, `prob_wind` and `prob_tor` in percent. It holds
  the objects over the scan's extent (every gate with data, whatever
  `min_dbz`).
- **Which objects.** `prob_min` decides, so a busy day does not bury the image:
  - `auto`, the default: on a PNG, objects at 30% or more; in GeoJSON every
    object, since a client filters its own data.
  - `0` to `100`: objects at that ProbSevere or more, in both formats.

  `prob_min` without `overlay=prob_severe` is `400 unsupported`, and so is any
  other value (`prob_min must be auto or a whole number from 0 to 100`).
  `auto` is the request without it, with the same cache entry and ETag.
- **The metadata** reports
  `"overlays":[{"name":"prob_severe","drawn":true,"valid_time":"2026-06-17T21:58:39Z","product":"ProbSevere 3.0","objects":17,"shown":7}]`:
  the file's time and version, how many objects met the view (the PNG's map,
  or the scan's extent in GeoJSON) and how many were drawn; or `"drawn":false`
  when no file is in those 20 minutes. A site outside the contiguous US is
  drawn with `"objects":0`.

The value is a comma-separated list of names; an empty value, an empty name or
an unknown one is `400 unsupported` (`overlay must be a comma-separated list of
[prob_severe storm_track_history storm_tracks]`). Without `overlay` every response is byte for byte what it
was. A corrupt NST or ProbSevere file is `502 decode_failed`, as a corrupt scan
is; a failed listing or download of one fails the request as one of the scan
would. The image is not served without the overlays it was asked for.

**Site identifiers** are interchangeable and case-insensitive (`ATX`, `KATX`,
`katx`).

**Errors.** Every error body is `{"error": <code>, "detail": <text>}` with a
code from a closed set of six:

```bash
curl -s "http://localhost:8080/v1/scan/ZZZ"
# 400  {"error":"unknown_site","detail":"unknown radar site"}
curl -s "http://localhost:8080/v1/scan/KATX?format=geojson&width=1000"
# 400  {"error":"unsupported", ...}
```

**The API description.** The OpenAPI document is at
<http://localhost:8080/openapi.json> and the interactive docs at
<http://localhost:8080/docs>.

## 5. Operating It

**Rate limits belong at the ingress.** The service sheds load only by queue
admission (`queue_full`); it does not limit clients. Put per-client request-rate
limits at the ingress in front of `/v1/scan`, and keep port 9090 off any
ingress.

**Concurrent misses** for the same scan share one render, so parallel clients
do not multiply the work.

### Probes

`/health` is **liveness**: no dependency, no I/O. `/ready` is **readiness**:
`200` when every required check passes, `503` otherwise, with the same
document naming each dependency and why it failed (`Cache-Control: no-store`).

```bash
curl -s http://localhost:8080/ready | jq '.status, (.checks[] | {name, status, detail})'
```

Checks: `sites_table`, `basemap_data`, `smoke_render` (renders a fixture to
PNG and GeoJSON), `smoke_decode_l2` (decodes a Level II fixture), `s3_l2`,
`s3_l3`, `s3_mrms` and `render_queue`. `smoke_decode_l2` and the `s3_l2` and
`s3_l3` checks gate readiness only for the sources in
`READY_REQUIRE_SOURCES`; `s3_mrms` never gates, because only the ProbSevere
overlay reads it. A check that does not gate still runs and is still
reported. The `render_queue` denominator is
`RENDER_WORKERS + RENDER_QUEUE_DEPTH`, the same number as
`radar_render_queue_capacity`.

**Do not wire a restart policy or a container healthcheck to `/ready`.** It
reports not-ready on sustained queue saturation by design; that withdraws the
replica so siblings absorb traffic, while a restart would destroy every
in-flight render. **Single-replica deployments set
`READY_FAIL_ON_QUEUE_FULL=false`**, since there is no sibling to shed to.

The smoke checks and the first S3 checks take seconds at startup:

```yaml
startupProbe:
  httpGet: { path: /ready, port: 8080 }
  periodSeconds: 5
  failureThreshold: 30
livenessProbe:
  httpGet: { path: /health, port: 8080 }
  periodSeconds: 10
  timeoutSeconds: 5
  failureThreshold: 6
readinessProbe:
  httpGet: { path: /ready, port: 8080 }
  periodSeconds: 5
  failureThreshold: 2
```

A required bucket unreachable at rollout exhausts the startup probe and
restarts the container; if boot-time S3 flakiness is likely, narrow
`READY_REQUIRE_SOURCES`, raise `failureThreshold`, or probe `/health` at
startup and let the readiness probe alone withdraw the endpoint.

### Container Healthcheck, Version

The image's `HEALTHCHECK` runs `/radar healthcheck`, which GETs `/health` on
`PORT` and exits non-zero on anything but 200 (the image has no curl).

```bash
docker run --rm radar:dev version            # development
docker run --rm radar:dev version --json     # {"version":…,"commit":…,"date":…}
docker exec radar-dev /radar healthcheck; echo $?
docker run --rm radar:dev --help             # every command
```

With no command the binary serves (`radar serve` is the explicit form). The
same binary carries the developer tools `radar perf` and `radar frames`, which
the taskfile runs from the repository root. Exit codes are 0, 1 for a failure,
and 2 for a usage error such as an unknown command.

### Metrics

`GET http://localhost:9090/metrics` serves Prometheus text exposition.

| Family | Type | Labels |
|---|---|---|
| `radar_requests_total` | counter | `source`, `format`, `outcome` |
| `radar_render_duration_seconds` | histogram | `source`, `format` |
| `radar_discovery_duration_seconds` | histogram | `source` |
| `radar_discovery_fallback_total` | counter | `source`, `reason` |
| `radar_require_served_total` | counter | `source`, `require`, `rung` |
| `radar_prewarm_total` | counter | `site`, `source`, `format`, `outcome` |
| `radar_prewarm_published_age_seconds` | gauge | `site`, `source`, `format` |
| `radar_dependency_up` | gauge | `name`, `kind` |
| `radar_dependency_check_duration_seconds` | gauge | `name` |
| `radar_dependency_last_success_timestamp_seconds` | gauge | `name` |
| `radar_render_queue_depth`, `_capacity`, `radar_render_workers_busy` | gauge | — |
| `radar_cache_bytes`, `radar_cache_entries` | gauge | — |
| `radar_labels_dropped_total` | counter | — |

`rung` is `newest`, `earlier_snapshot` or `history` for the `require` ladder, and
`at` when the `at=` resolution itself picked the scan (the previous volume or an
archive volume); a scan the require ladder picks counts under the ladder's
rungs. An `at=` request without `require` is not counted.

Synchronous families appear only after something records on them, so an idle
service exposes the gauges alone. `radar_render_duration_seconds` times the
whole request, so a cache hit and a cold render make a bimodal distribution;
do not read p99 as render cost. Exclude the transient startup check by name:
`radar_dependency_up{name!="bootstrap"} == 0`.

## 6. Smoke Test and Viewer

```bash
task smoke    # build, run the image, check the wire (eight checks), then the map
task viewer   # 20 consecutive scans on an OpenStreetMap basemap
```

See `tools/viewer/README.md`. `task perf` times the four cache-miss stages on
the pinned scans; `task perf:check` reruns the Go benchmarks and fails on a
slowdown above 10% against the committed baseline.

## 7. Tear Down

```bash
docker rm -f radar-dev
```

[← Back to README](../README.md)
