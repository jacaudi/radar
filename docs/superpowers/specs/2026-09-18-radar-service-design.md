# radar — unified NEXRAD service

**Date:** 2026-09-18
**Status:** Approved design, pending implementation plan
**Supersedes:** `dras/renderer/` (dras-renderer) and `stormglass/radar/` (radar sidecar)

## 1. Purpose

DRAS and Stormglass each grew a Python NEXRAD sidecar. They share their entire
plumbing — FastAPI on Python 3.12, Py-ART decoding, matplotlib on the Agg
backend, anonymous boto3 against Unidata's public NEXRAD buckets, a
`find newest object → download → decode → return metadata envelope` pipeline,
a cartopy-driven multi-stage Docker build pinned to 3.12, and a Go parent that
consumes them over HTTP — and diverge only in what they read and what they
emit.

This project extracts both into one service that owns the shared core once,
and treats the data source and the output format as independent, pluggable
dimensions.

### 1.1 What the two sidecars are today

| | DRAS `renderer/` | Stormglass `radar/` |
|---|---|---|
| Source | NEXRAD Level II (`unidata-nexrad-level2-chunks`, us-east-1) | NEXRAD Level III NIDS (`unidata-nexrad-level3`) |
| Output | base64 PNG + metadata envelope | GeoJSON isobands, 5-dBZ bands |
| API | `GET /render/{station}`, `/healthz`, `/metrics` on :8080 | `GET /radar?site=&product=`, `/healthz` on :8081 |
| Size | ~1,550 LOC src, ~1,150 LOC test, 13 modules | 175 LOC src, 34 LOC test, 2 files |
| Packaging | uv + hatchling, `src/` layout, mypy strict, ruff | pinned `requirements.txt`, flat, untyped |
| Caching | in Python: LRU PNG cache + parallel metadata LRU, global render lock | none; lives in Go `radar.Proxy` (LRU 8, 5-min TTL, 64-MiB body cap) |
| Consumer | Go `internal/renderer`, implements `image.Source` | Go `internal/radar.Proxy` → browser/MapLibre |

### 1.2 Convergence and divergence

**Converged, independently invented twice:**

1. Identical stack and pipeline shape.
2. Identical error vocabulary — `no_recent_scan`, `decode_failed`, `internal`
   are byte-identical strings in both, mapped to the same statuses (502 for
   decode) with one exception noted in §6.
3. Identical Docker problem solved twice: multi-stage, pinned to 3.12 because
   cartopy publishes no wheels past cp313 and must compile against GEOS/PROJ,
   non-root, `MPLBACKEND=Agg`.
4. Identical consumer shape: a Go parent with an HTTP client, an LRU cache,
   and typed error mapping, reaching the sidecar by URL env var.

**Genuinely divergent:**

1. **Output medium.** Server-rendered raster (cartopy basemap + `furniture.py`
   annotations, ~900 LOC present only in DRAS) versus vector contours for
   client-side rendering (`geojsoncontour`, present only in Stormglass).
2. **Product level.** Level II volumes versus Level III NIDS: two decoders,
   two key-naming schemes, very different payload sizes.
3. **Where state lives.** DRAS's Python owns caching, Prometheus metrics, and
   `data_age_seconds`; Stormglass's Python is stateless and Go owns the LRU,
   TTL, N0B→N0Q fallback, and body cap.
4. **Where site knowledge lives.** Stormglass has the WSR-88D site coordinate
   table and nearest-site selection in Go (`internal/radar/sites.go`,
   `select.go`); DRAS derives geometry from the Level II file plus
   `station_views.py` presets.
5. **Engineering baseline.** DRAS has a uv lockfile, strict mypy, 11 test
   modules, Prometheus metrics, and a retry-aware client. Stormglass has none
   of those.

Roughly 85% of the plumbing is shared; roughly 100% of the rendering is
disjoint. That shape drives the architecture in §2.

## 2. Architecture

One repository, `github.com/jacaudi/radar`, holding a Python service and a Go
client module. Go tooling ignores the Python tree, so they coexist without
conflict.

```
radar/
  sites.json                  # single source of truth for WSR-88D site codes + coords
  go.mod                      # module github.com/jacaudi/radar
  client/                     # package radarclient (go:embed sites.json)
  service/
    pyproject.toml            # uv + hatchling, src layout, mypy strict, ruff
    uv.lock
    Dockerfile
    src/radar_service/
      app.py        # FastAPI wiring, routes, request validation
      config.py     # env-driven Config
      cache.py      # byte-budgeted LRU (payload + metadata)
      archive/
        __init__.py # key layout contract + ArchiveStore protocol + URI parsing
        local.py    # LocalStore  (temp + fsync + rename)
        s3.py       # S3Store     (conditional PutObject)
      errors.py     # ServiceError + the code set in §6
      health.py     # dependency checks (§7)
      telemetry/
        __init__.py # MeterProvider + LoggerProvider wiring, sink 0/1 (§8)
        logging.py  # single-line JSON formatter, third-party logger capture
        metrics.py  # instrument definitions (one set, two readers)
        traces.py   # TracerProvider, JsonLinesSpanExporter, fastapi+botocore instrumentation
      sites.py      # loads sites.json; nearest-site + allowlist
      version.py
      model.py      # ScanRef, DecodedScan, RenderOptions, Payload, Metadata
      sources/
        base.py     # Source protocol
        level2.py   # chunks-bucket discovery, volume assembly, Py-ART archive read
        level3.py   # NIDS prefix discovery, Py-ART level3 read, N0B→N0Q fallback
      renderers/
        base.py     # Renderer protocol
        png.py      # cartopy plot (from dras_renderer/render.py)
        geojson.py  # tricontourf → geojsoncontour (from stormglass radar/decode.py)
        basemap.py  # png.py's private dependency
        furniture.py# png.py's private dependency
    scripts/cartopy_cache.py  # build-time Natural Earth prewarm
    tests/
  docs/
```

### 2.1 The seams

Two protocols here, and a third (`ArchiveStore`) in §2.6. Each has two real
implementors on day one, so every one of these abstractions is earned rather
than speculative.

**`Source`** — owns everything about where bytes come from:

```python
class Source(Protocol):
    name: str                      # "l2" | "l3"
    products: frozenset[str]       # this source's product vocabulary
    default_product: str

    def latest(self, site: str, product: str) -> ScanRef | None: ...
    def download(self, ref: ScanRef) -> bytes: ...
    def decode(self, raw: bytes, ref: ScanRef) -> DecodedScan: ...
```

- `level2` assembles a volume from the chunks bucket and reads it with
  `pyart.io.read_nexrad_archive`.
- `level3` scans the flat `SSS_PPP_YYYY_MM_DD_HH_MM_SS` key prefix for today
  and yesterday (UTC), reads with `pyart.io.read_nexrad_level3`, and parses the
  site code from the NIDS text header's AWIPS ID.

**`Renderer`** — owns everything about what goes on the wire:

```python
class Renderer(Protocol):
    name: str                       # "png" | "geojson"
    media_type: str                 # "image/png" | "application/geo+json"
    accepts_view_options: bool

    def render(self, scan: DecodedScan, opts: RenderOptions) -> bytes: ...
```

Adding a third source or a third renderer is a new file plus one registry
entry, never an edit to an existing sibling.

### 2.2 The full matrix

All four combinations are supported in v1:

| | `format=png` | `format=geojson` |
|---|---|---|
| `source=l2` | DRAS today | new |
| `source=l3` | new | Stormglass today |

This is possible because Py-ART normalizes both feeds into a `Radar` object.
Making it *correct* is the main engineering work of this project: `DecodedScan`
must be genuinely source-agnostic.

```python
@dataclass(frozen=True)
class DecodedScan:
    radar: Any            # pyart.core.Radar
    site: str             # 3-char site code, e.g. "TLX"
    source: str           # "l2" | "l3"
    product: str          # source-specific product name
    scan_time: datetime   # tz-aware UTC
    elevation_deg: float
    vcp: int | None       # None on the l3 path — see §2.3
    field_name: str       # the Radar field the renderers read
    uploaded_at: datetime # S3 LastModified, for data_age_seconds
```

Both sources resolve to a single sweep before handing over: `level2` selects
the lowest elevation sweep matching the requested product; `level3` products
are already single-sweep.

### 2.3 Consequences of the full matrix

1. **`vcp` is nullable.** A Level II volume header carries the VCP number; a
   Level III NIDS product does not expose it equivalently. The l3 path reports
   `"vcp": null` rather than fabricating a value. The Go client types it
   `*int` (DRAS's current client reads a plain `int` and must be updated).
2. **`product` is source-specific vocabulary, not a shared enum.** `l2` accepts
   `base_reflectivity` (default); `l3` accepts `N0B` (default) and `N0Q`. Each
   source validates its own catalog. Forcing a single shared name across two
   genuinely different product catalogs would be a fake abstraction.
3. **L2→GeoJSON is the risky cell.** A Level II sweep carries far more gates
   than a decimated NIDS product, so contouring it yields a denser
   FeatureCollection than the 19,471,933-byte N0B payload already measured in
   production (Stormglass issue #185). The GeoJSON renderer therefore exposes
   `GEOJSON_DECIMATE` (gate stride, default 1) and `GEOJSON_DBZ_LEVELS`
   (default `range(5, 80, 5)`, matching today's behavior). **The implementation
   plan must measure an actual L2→GeoJSON payload before this cell is declared
   done**, and set a default stride from that measurement rather than a guess.
4. **PNG-only options are rejected, not ignored.** `width`, `height`,
   `range_km`, `center_lat`, `center_lon`, and `view` with `format=geojson`
   return `400 unsupported`. Silent ignoring hides caller bugs.

### 2.4 Caching

Caching consolidates into Python. One LRU keyed on:

```
(source, site, product, format, scan-identity, render-opts)
```

where scan identity is the newest chunk time (l2) or the newest object key
(l3). `encoding` is deliberately **not** part of the key — it is a transport
concern applied on the way out, so raw and base64 requests share one cached
payload. Design carried over from DRAS: a payload cache plus a parallel metadata
cache, with `data_age_seconds` recomputed on every hit so a cached response
reports current age, clamped at 0 to absorb NTP skew against S3's clock.

**The bound is in bytes, not entries.** Stormglass's Go proxy capped entries at
8 precisely because a single GeoJSON body can be ~19.5 MB; DRAS caps at 100
entries because a PNG is small. A unified cache holding both must budget
`CACHE_MAX_BYTES` (default 512 MiB, matching Stormglass's existing worst-case
bound of 8 × 64 MiB) and evict on bytes, with `CACHE_MAX_ENTRIES` as a
secondary cap.

**The global render lock is replaced, not removed.** DRAS serializes every
render behind one `threading.Lock` solely because `cachetools` is not
thread-safe. With four combinations that lock becomes the bottleneck. The cache
instead owns a small lock around its own reads and writes, and renders run
concurrently — but *bounded*, per §2.5. The lock is incidental backpressure
today (concurrency of exactly one); deleting it without a replacement would
leave renders to asyncio's default executor at `min(32, cpu_count + 4)`
threads, which for cartopy renders holding decoded volumes is an OOM kill
rather than a slowdown.

Consequently Stormglass's Go-side LRU, TTL, and body cap are removed, and the
N0B→N0Q fallback moves into `level3.py` — it is a Level III product-selection
rule, not a client concern.

### 2.5 Render queue and backpressure

A render is seconds-scale and memory-heavy. Concurrency must be bounded, and
the bound must degrade into an explicit, actionable response rather than into
an OOM kill.

**Bounded worker pool with a bounded queue.** A fixed executor of
`RENDER_WORKERS` threads (default `min(4, cpu_count)`) fronted by a queue of
`RENDER_QUEUE_DEPTH` slots (default `2 × RENDER_WORKERS`).

Admission rules:

1. **Cache hits bypass the queue entirely.** They are cheap, and this means a
   hot site keeps being served at full speed while the miss path is saturated.
2. **Queue has a free slot** → the request is enqueued and waits up to
   `RENDER_QUEUE_TIMEOUT` (default 10s).
3. **Queue is full, or the wait times out** → `503 queue_full` immediately,
   with `Retry-After: 2`. Failing fast is better than holding the caller for
   its full 30-second client timeout to deliver the same answer.

`queue_full` is a first-class error code (§6). The Go client maps it to
`ErrQueueFull` and its retry transport already honors `Retry-After`, so a
saturated service produces backoff at the caller rather than a hot potato.

**Sustained queue saturation flips `/ready` to not_ready, on by default.**

- `READY_FAIL_ON_QUEUE_FULL` (default **`true`**).
- When enabled, `/ready` reports `not_ready` with the failing check
  `{"name":"render_queue","status":"fail","detail":"queue_full"}` only after
  the queue has been continuously full for `READY_QUEUE_SATURATED_SECONDS`
  (default 15), and recovers only after it has been below full for the same
  duration.

Two properties do the load-bearing work here, and neither is optional:

1. **Symmetric hysteresis.** A naive "full ⇒ not_ready" flips on the instant
   the queue fills, traffic is withdrawn, the queue drains in seconds, the
   probe goes green, traffic floods back, and it fills again — a loop with a
   period of seconds that reads as an outage on every dashboard. Requiring 15
   continuous seconds of saturation in *both* directions turns that into a
   signal about sustained overload rather than about one burst.
2. **The request path never waits on readiness.** A saturated service still
   answers immediately with `503 queue_full` + `Retry-After`, whether or not
   the probe has flipped. Readiness withdrawal is load *shedding*, not the
   error path; the caller always gets an actionable answer.

The `render_queue` check is always reported in `/ready`'s body and always
exported to Prometheus, independent of whether it is gating status.

The default is `true` because `radar` is deployed as its **own standalone
Service**, not as a sidecar container inside a consumer's Pod (§10). In that
topology readiness withdrawal is real load balancing: a saturated replica is
taken out of the Service's endpoints, its siblings absorb the traffic, and no
unrelated workload is affected. That is the shape the service should behave
well in without configuration.

**Where operators should override to `false`.** One case: a **single-replica
deployment**, where there is no sibling to shed to and withdrawing the only
endpoint converts a slowdown into a hard outage. Stormglass's Compose stack and
any single-replica Kubernetes values set it `false`; see §10 Phase 3. Raise the
replica count and the default becomes correct again.

### 2.6 Raw archive

Optional, off by default. When `ARCHIVE_URI` is set, every **raw source
payload** the service downloads is stored before it is decoded. The point is to
accumulate a personal archive of the source data — not of rendered outputs — so
any output can be regenerated from it later, including formats and options that
did not exist when the scan was captured.

**What is archived:** the bytes exactly as fetched — the assembled Level II
volume or the Level III NIDS object. Never the decoded object, never the
rendered PNG or GeoJSON. Rendered output is reproducible; the source bytes are
not, because NOAA's real-time buckets age out.

#### Destination: a URI, not a path

`ARCHIVE_URI` accepts a local directory or an S3 bucket, distinguished by
scheme:

```
ARCHIVE_URI=/data/archive                  # local (bare path)
ARCHIVE_URI=file:///data/archive           # local (explicit)
ARCHIVE_URI=s3://my-radar-archive/nexrad   # S3, optional key prefix
```

An unrecognized scheme is a startup failure, not a fallback to local — quietly
writing to a directory named `s3:` would be the worst possible outcome.

#### The key layout is one contract, shared by both backends

Defined once in `archive/__init__.py` and used by the writer, the sweeper, and any
future reader (§12):

```
{source}/{site}/{YYYY}/{MM}/{DD}/{site}_{product}_{scan_time}.{ext}

l2/TLX/2026/09/18/TLX_base_reflectivity_20260918T143207Z.ar2v
l3/TLX/2026/09/18/TLX_N0B_20260918T143112Z.nids
```

Appended to the local directory or to the S3 prefix, unchanged. Date components
come from `scan_time` in UTC, so a day's directory holds that day's scans
regardless of when they were fetched, and an archive stays byte-for-byte
portable between the two backends — `aws s3 sync` in either direction just
works.

#### `ArchiveStore`: the third earned seam

```python
class ArchiveStore(Protocol):
    backend: str                                  # "local" | "s3"
    def verify_writable(self) -> str: ...         # startup probe; returns a detail string
    def put_if_absent(self, key: str, data: bytes) -> PutOutcome: ...
    def iter_keys_before(self, cutoff: date) -> Iterator[str]: ...
    def delete(self, key: str) -> None: ...
```

Two implementors on day one — `LocalStore` and `S3Store` — so, like `Source`
and `Renderer`, the abstraction has a second implementor rather than a
hypothetical one. The three semantics each backend must honor are identical;
only the mechanics differ:

| | `LocalStore` | `S3Store` |
|---|---|---|
| Atomic write | temp file in the same dir, `fsync`, `os.replace` | a single `PutObject` is already atomic; payloads are ~10–20 MB, far under the 5 GB single-part limit, so no multipart |
| Idempotence | `os.path.exists` then write | `PutObject` with `IfNoneMatch: "*"`; a `412 PreconditionFailed` *is* `skipped_exists` |
| Startup probe | `mkdir -p`, then write and delete a probe file | write and delete a `.radar-archive-probe` object |
| Sweeper | walk date directories, unlink, prune empty dirs | `list_objects_v2` by prefix, `delete_objects` in batches |

On S3 the conditional `PutObject` collapses the exists-check and the write into
one atomic request, which is also what makes concurrent replicas safe. If a
non-AWS S3-compatible backend rejects the conditional header as unimplemented,
the store logs once and falls back to `HeadObject` + `PutObject` for the rest
of the process lifetime — degradation in one branch, not a configuration knob.

#### Credentials are separate from the read path

The **read** path is deliberately anonymous (`UNSIGNED`) against NOAA's public
buckets. The **archive** destination is a private bucket that needs real
credentials, so `S3Store` builds its own boto3 client from the standard AWS
credential chain — environment, instance role, or web identity — never from
anything in code or in the image. `ARCHIVE_S3_ENDPOINT_URL` and
`ARCHIVE_S3_REGION` cover MinIO, R2, and other S3-compatible targets.

#### Write semantics (both backends)

1. **Only on a real fetch.** A cache hit never re-downloads, so it never
   re-archives. One copy per distinct scan falls out of this naturally.
2. **Idempotent.** The same scan requested in two different formats archives
   once, and two replicas racing on the same scan produce one object.
3. **Atomic.** An interrupted write leaves no object rather than a truncated
   one a later reader would trust.
4. **Off the request path.** Archiving runs after the response bytes are
   produced and never blocks or fails a render. A runtime failure — disk full,
   expired credentials, bucket policy change, network partition — is logged at
   `ERROR`, counted, and otherwise ignored. S3 writes additionally get a
   bounded timeout and a small retry budget of their own, so a slow bucket
   cannot pile up background work.

#### Fail loud at startup, best-effort at runtime

If `ARCHIVE_URI` is set, the service runs `verify_writable()` at startup and
**refuses to start** if it fails. For S3 that means an actual write-and-delete,
not a `HeadBucket` — reachability and authentication are not write permission,
and write permission is the whole point. Silently failing to archive when
archiving was explicitly requested is the worst outcome: you would discover the
gap only when you went looking for data that was never saved.

Once running, the distinction inverts. A live service that cannot archive keeps
serving, because rendering does not depend on the archive.

#### Growth is the operator's real constraint

A Level II volume is roughly 10–20 MB and a site produces one every 4–6
minutes, so one continuously-polled site is on the order of **2–4 GB/day**.

`ARCHIVE_RETENTION_DAYS` (default `0`, keep everything) enables an hourly
sweeper that deletes scans older than the window. The default keeps everything
because silently deleting a personal archive is worse than filling storage the
operator deliberately pointed at it — but the number is in §5 and in the
deployment docs so the choice is made with eyes open.

**On S3, prefer a bucket lifecycle rule to the sweeper.** It is server-side,
costs no `LIST`/`DELETE` requests, and keeps working when the service is down.
The sweeper exists so both backends behave identically, not because it is the
best tool on S3; the deployment docs say so.

#### Metrics

```
radar_archive_writes_total{backend="s3",source="l2",outcome="written|skipped_exists|error"} 412
radar_archive_bytes_written_total{backend="s3",source="l2"} 6.1e9
radar_archive_last_write_timestamp_seconds{backend="s3",source="l2"} 1.758...e9
radar_archive_write_duration_seconds_bucket{backend="s3",le="1.0"} 401
radar_archive_sweeper_deleted_total{backend="s3"} 0
```

An `archive_dest` check appears in `/ready` when archiving is enabled,
reporting the backend and its last known writability (plus free space for
`local`). It is `required: false` — a broken archive destination is an
operational problem worth alerting on, not a reason to take the service out of
rotation.

### 2.7 Site table

`sites.json` at the repo root is the single source of truth: the 163 WSR-88D
site codes and coordinates currently living in
`stormglass/internal/radar/sites.go`. Go embeds it with `go:embed`; Python
loads it at import. One file, three consumers (service validation, Go
`NearestSite`, Go `IsValidSite`), no hand-synced copies.

The service validates `{site}` against this table before any S3 call — this is
the SSRF allowlist guard Stormglass's `handleRadar` relies on today, and it
moves with the table.

## 3. Wire contract v1

```
GET /v1/scan/{site}
      ?source=l2|l3
      &product=<source-specific>
      &format=png|geojson
      &encoding=raw|base64
      [&range_km&width&height&center_lat&center_lon&view]    # png only

GET /health    GET /ready    GET /metrics
```

Defaults: `source=l2`, `format=png`, `encoding=raw`, `product` per source.

### 3.1 Success responses

**`encoding=raw` (default)** — native media type, metadata in a header:

- `format=png` → `200 image/png`, raw PNG bytes
- `format=geojson` → `200 application/geo+json`, the FeatureCollection, which
  retains its own `metadata` member for browser consumers exactly as today

Both carry `X-Radar-Metadata`, a compact single-line JSON object:

```json
{"site":"TLX","source":"l2","product":"base_reflectivity","format":"png",
 "scan_time":"2026-09-18T14:32:07Z","elevation_deg":0.5,"vcp":212,
 "bbox":[-99.1,34.3,-96.2,36.5],"data_age_seconds":74.2,
 "service_version":"1.4.0"}
```

A few hundred bytes, comfortably inside every relevant header limit.

**`encoding=base64`** — `200 application/json`:

```json
{"data": "<base64 of the payload bytes>", "metadata": { ...as above... }}
```

The header is sent as well, for consistency. base64 applies uniformly to both
formats; base64'd GeoJSON is mildly redundant but a special case costs more
than it saves.

Rationale for raw as the default: it drops base64's 33% inflation on every
PNG, and it lets Stormglass's `handleRadar` continue streaming a multi-megabyte
GeoJSON body straight through to the browser without re-wrapping it.

### 3.2 Error responses

`application/json`, always `{"error": "<code>", "detail": "<human text>"}`.
Codes in §6.

## 4. Go client

Module `github.com/jacaudi/radar`, package `github.com/jacaudi/radar/client`
(`radarclient`).

```go
c := radarclient.New(radarclient.Config{
    BaseURL:   "http://radar:8080",
    Timeout:   30 * time.Second,   // per attempt, not per call
    UserAgent: "dras/1.2.3",
})

scan, err := c.PNG(ctx, "TLX", radarclient.PNGOptions{
    Source: radarclient.SourceL2, RangeKM: 230, Width: 1200, Height: 1200,
})
scan, err := c.GeoJSON(ctx, "TLX", radarclient.GeoJSONOptions{
    Source: radarclient.SourceL3, Product: "N0B",
})

// scan.Data is []byte for PNG, json.RawMessage for GeoJSON.
// scan.Metadata is the parsed X-Radar-Metadata object.

radarclient.NearestSite(lat, lon)   // (code string, distanceKm float64)
radarclient.IsValidSite(code)       // SSRF allowlist guard
```

Sentinels, checkable with `errors.Is`: `ErrUnknownSite`, `ErrNoRecentScan`,
`ErrDecodeFailed`, `ErrUnsupported`, `ErrQueueFull`, `ErrInternal`.

Properties:

- **Carries DRAS's retry transport.** Per-attempt timeouts with exponential
  backoff over transient 5xx, 408/429, and network-layer errors, honoring
  `Retry-After` — which is what makes `queue_full` (§2.5) produce real backoff
  at the caller instead of a hot potato. Stormglass has no retry today; this is
  a straight upgrade for it.
- **Propagates trace context.** The retry transport is wrapped in
  `otelhttp.NewTransport`, which injects W3C `traceparent` when the caller has
  a `TracerProvider` configured and is a no-op when it does not (§8.3).
  Stormglass, which already runs a collector, gets end-to-end traces
  immediately; DRAS, which does not, pays nothing.
- **No cache.** The service owns caching (§2.4).
- **`Encoding` is a transport detail.** `Options.Encoding` defaults to raw; the
  client decodes base64 transparently so `scan.Data` is bytes either way.
- **No `image.Source` adapter.** That is a DRAS concept; DRAS keeps its own
  thin adapter locally.

## 5. Configuration

Twelve-factor: environment only, validated at startup, process refuses to start
on invalid config.

| Variable | Default | Meaning |
|---|---|---|
| `PORT` | `8080` | HTTP listener |
| `LOG_LEVEL` | `INFO` | stdlib level name |
| `S3_BUCKET_L2` | `unidata-nexrad-level2-chunks` | override for testing only |
| `S3_BUCKET_L3` | `unidata-nexrad-level3` | override for testing only |
| `AWS_REGION` | `us-east-1` | bucket region |
| `CACHE_MAX_BYTES` | `536870912` | byte budget for the payload cache |
| `CACHE_MAX_ENTRIES` | `256` | secondary entry cap |
| `GEOJSON_DECIMATE` | `1` | gate stride for contouring (see §2.3) |
| `GEOJSON_DBZ_LEVELS` | `5:80:5` | `start:stop:step` in dBZ |
| `RENDER_WORKERS` | `min(4, cpu_count)` | bounded render executor size (§2.5) |
| `RENDER_QUEUE_DEPTH` | `2 × RENDER_WORKERS` | queue slots in front of the executor |
| `RENDER_QUEUE_TIMEOUT` | `10` | seconds a request waits for a worker before `queue_full` |
| `ARCHIVE_URI` | _(unset)_ | archive destination (§2.6): a local path, `file://`, or `s3://bucket/prefix`. Startup fails if unwritable or the scheme is unknown |
| `ARCHIVE_RETENTION_DAYS` | `0` | `0` keeps everything; above 0, an hourly sweeper deletes older scans. On S3, prefer a lifecycle rule |
| `ARCHIVE_S3_ENDPOINT_URL` | _(unset)_ | S3-compatible endpoint for the archive only (MinIO, R2); never affects the anonymous read path |
| `ARCHIVE_S3_REGION` | value of `AWS_REGION` | region for the archive bucket |
| `READY_REQUIRE_SOURCES` | `l2,l3` | which source checks gate `/ready` (§7.3) |
| `READY_CACHE_SECONDS` | `30` | TTL on network readiness checks |
| `READY_FAIL_ON_QUEUE_FULL` | `true` | sustained queue saturation flips `/ready`; set `false` for single-replica deploys (§2.5) |
| `READY_QUEUE_SATURATED_SECONDS` | `15` | hysteresis window in both directions for the above |

S3 access is anonymous (`UNSIGNED`) against public buckets; no credentials are
read or required.

## 6. Error model

One code set, carried forward from what both services already use, plus
`unknown_site`, `unsupported`, and `queue_full`.

| Code | Status | Meaning |
|---|---|---|
| `unknown_site` | 400 | site not in `sites.json` (also the SSRF guard) |
| `unsupported` | 400 | bad source/product/format combo, or a PNG option on a GeoJSON request |
| `no_recent_scan` | 404 | no object found for site+product, after the l3 N0B→N0Q fallback |
| `decode_failed` | 502 | Py-ART could not read the bytes |
| `queue_full` | 503 | render queue saturated or wait timed out (§2.5); sent with `Retry-After` |
| `internal` | 500 | S3 failure, render failure, anything unclassified |

**One deliberate behavior change.** Stormglass's sidecar returns **503** for
`no_recent_scan` and its `handleRadar` maps `ErrNoRecentScan` to 503 as well.
The unified service standardizes on **404** — the resource genuinely does not
exist, the service is not unavailable. Stormglass's own HTTP layer is free to
keep presenting 503 to the browser; only the sidecar-facing status changes, and
the Go client's `ErrNoRecentScan` sentinel keeps both sides decoupled from the
number.

Error bodies never leak S3 keys, bucket names, or stack traces; `detail` is a
short human string, and the underlying exception is logged server-side.

## 7. Health and readiness

Three endpoints with distinct jobs. `/ready` must never be wired as a liveness
probe — a transient S3 outage would otherwise restart a perfectly healthy
process in a loop.

### 7.1 `GET /health` — liveness

Process is alive and the event loop is responsive. Touches no dependency,
performs no I/O, and is always cheap.

```json
{"status": "ok", "version": "1.4.0", "uptime_seconds": 8213.4}
```

Always `200` unless the process has latched a fatal internal state, in which
case `503`. A `/health` failure means "restart me".

### 7.2 `GET /ready` — readiness, with every upstream dependency enumerated

`200` when every *required* check passes; `503` otherwise, with a body naming
exactly which check failed and why.

```json
{
  "status": "not_ready",
  "version": "1.4.0",
  "checks": [
    {"name":"sites_table",   "kind":"static",  "required":true,  "status":"pass", "detail":"163 sites loaded",                    "latency_ms":0.1,  "checked_at":"2026-09-18T14:31:02Z"},
    {"name":"pyart_import",  "kind":"static",  "required":true,  "status":"pass", "detail":"pyart 2.2.5, matplotlib Agg",         "latency_ms":0.0,  "checked_at":"2026-09-18T14:31:02Z"},
    {"name":"mpl_configdir", "kind":"static",  "required":true,  "status":"pass", "detail":"/tmp/matplotlib writable",            "latency_ms":0.2,  "checked_at":"2026-09-18T14:31:02Z"},
    {"name":"cartopy_cache", "kind":"static",  "required":true,  "status":"pass", "detail":"4 Natural Earth layers readable",     "latency_ms":1.8,  "checked_at":"2026-09-18T14:31:02Z"},
    {"name":"smoke_render",  "kind":"startup", "required":true,  "status":"pass", "detail":"png+geojson rendered from fixture",   "latency_ms":2140, "checked_at":"2026-09-18T14:31:04Z"},
    {"name":"s3_l2",         "kind":"network", "required":true,  "status":"fail", "detail":"list unidata-nexrad-level2-chunks: connect timeout", "latency_ms":5001, "checked_at":"2026-09-18T14:33:40Z"},
    {"name":"s3_l3",         "kind":"network", "required":true,  "status":"pass", "detail":"list unidata-nexrad-level3 ok",       "latency_ms":88,   "checked_at":"2026-09-18T14:33:40Z"},
    {"name":"render_queue",  "kind":"live",    "required":true,  "status":"pass", "detail":"3/8 queued, 4/4 workers busy",        "latency_ms":0.0,  "checked_at":"2026-09-18T14:33:41Z"},
    {"name":"archive_dest",  "kind":"static",  "required":false, "status":"pass", "detail":"s3://my-radar-archive/nexrad writable",  "latency_ms":41.0, "checked_at":"2026-09-18T14:33:41Z"}
  ]
}
```

`archive_dest` is present only when `ARCHIVE_URI` is set.

**The upstream dependencies, and why each is checked:**

1. **`s3_l2`** — anonymous `list_objects_v2` with `MaxKeys=1` against
   `unidata-nexrad-level2-chunks`. Network dependency; no Level II request can
   succeed without it.
2. **`s3_l3`** — the same against `unidata-nexrad-level3`. Separate check
   because the two buckets fail independently and each gates a different
   source.
3. **`cartopy_cache`** — the pre-warmed Natural Earth shapefiles must be
   present *and readable under the runtime uid*. This is not hypothetical:
   DRAS issues #107 and #108 were exactly this failure, where a uid-coupled
   cache path made every PNG render fail at first request in production while
   the image built and started green.
4. **`mpl_configdir`** — `MPLCONFIGDIR` (`/tmp/matplotlib`) must be writable,
   the other half of the same class of failure (DRAS issue #101).
5. **`pyart_import`** — Py-ART, cartopy, and matplotlib actually imported, with
   the Agg backend active, and their versions reported.
6. **`sites_table`** — `sites.json` parsed and non-empty. A truncated table
   would silently reject valid sites as `unknown_site`.
7. **`smoke_render`** — at startup, render both a PNG and a GeoJSON from a
   committed fixture and latch the result. This is the check that catches the
   failure class Stormglass's own Dockerfile warns about: cartopy compiled from
   source records no `DT_NEEDED` for `libstdc++` while requiring a C++ symbol
   from it, so **the image builds and starts green and fails only at first
   render**. A startup smoke render converts that into a boot-time failure that
   a readiness probe can see.

**Check kinds, and where each is evaluated:**

- `static` — evaluated at startup, memoized. A failed static check is retried
  by the background refresher, so a fixed permission recovers without a
  restart.
- `startup` — evaluated once during startup, latched. Never re-run (it is
  expensive).
- `network` — evaluated by a **background refresher task** every
  `READY_CACHE_SECONDS` (default 30), each with a 5-second timeout. Never
  evaluated on the request path.
- `live` — read from in-process state, free. Only `render_queue` is of this
  kind; it is `required: true` unless `READY_FAIL_ON_QUEUE_FULL=false`, per
  §2.5.

**No check of any kind runs inline on a probe request.** The handler reads the
latest snapshot and returns; see §7.6. If a `network` result is older than
3 × `READY_CACHE_SECONDS`, it is reported with `"stale": true` and treated as
failing — a refresher that has stopped is itself a problem — but the probe
still answers immediately rather than blocking to find out.

### 7.3 Partial-dependency readiness

`READY_REQUIRE_SOURCES` controls which source checks are `required`. This is
not speculative: DRAS uses only Level II and Stormglass uses only Level III, so
a Level III bucket outage should not take a DRAS-only deployment out of
rotation. A non-required check still runs and is still reported — it just does
not flip the overall status.

### 7.4 Metrics and probe wiring

Every check is exported to Prometheus so failures are visible before a probe
flips:

```
radar_dependency_up{name="s3_l2",kind="network"} 0
radar_dependency_check_duration_seconds{name="s3_l2"} 5.001
radar_dependency_last_success_timestamp_seconds{name="s3_l2"} 1.758...e9

radar_render_queue_depth 3
radar_render_queue_capacity 8
radar_render_workers_busy 4
radar_render_queue_wait_seconds_bucket{le="1.0"} 412
radar_requests_total{outcome="queue_full"} 17
```

The queue metrics matter more than the readiness coupling: they make
saturation visible and alertable well before it would ever flip a probe, which
is the outcome readiness-based shedding is usually reached for in the first
place.

Because Py-ART and cartopy imports plus the smoke render take tens of seconds,
deployments need a **startup probe** on `/ready` with a generous failure
threshold, a **liveness probe** on `/health`, and a **readiness probe** on
`/ready`. Container `HEALTHCHECK` for Compose uses `/health`. Exact probe
values go in the deployment docs.

### 7.5 Breaking change for both parents

Both sidecars serve `/healthz` today; the unified service does not. DRAS's
chart probes `/healthz`, and Stormglass's Dockerfile `HEALTHCHECK` probes
`/healthz` on :8081. Both must be updated at cutover — this is a checklist item
in §10, not a surprise.

### 7.6 Probes must never be starved by render load

**The failure this prevents:** the service is busy but perfectly healthy,
`/health` takes too long to answer because renders have consumed something it
needs, the liveness probe fails its threshold, and Kubernetes restarts a
working process — killing every in-flight render and making the overload worse
on the next pod. A service that gets killed for being busy is worse than one
that is merely slow, so probe responsiveness is a hard requirement here, not a
nice-to-have.

Six mechanisms, each closing a specific path by which a render could delay a
probe:

1. **Zero CPU work on the event loop.** Every decode and render runs in a
   worker thread. A single synchronous Py-ART or matplotlib call left on the
   loop stalls *every* endpoint, `/health` included, and no amount of probe
   tuning saves it. This is the one that actually kills services, and it gets
   an explicit test (§9).
2. **A dedicated render executor, separate from asyncio's default.** Renders
   run in their own `ThreadPoolExecutor` of `RENDER_WORKERS` threads — not via
   bare `asyncio.to_thread`, which would share the default executor with
   everything else in the process. Saturating the render pool therefore cannot
   starve unrelated work.
3. **Probe handlers touch neither pool.** `/health` is pure in-memory. `/ready`
   reads the background refresher's latest snapshot (§7.2). Neither dispatches
   to an executor, performs I/O, or awaits a lock held by a render.
4. **Connection headroom.** Uvicorn's `--limit-concurrency` is set above
   `RENDER_QUEUE_DEPTH + RENDER_WORKERS` so the queue returns `503 queue_full`
   (§2.5) *before* in-flight requests can exhaust the connection pool. Probes
   must always be able to get a connection; a fast rejection is what
   guarantees it.
5. **Probe routes bypass request middleware.** `/health`, `/ready`, and
   `/metrics` are registered ahead of and exempt from any middleware on the
   render path, so nothing on a probe's path can do work proportional to load.
6. **Generous liveness thresholds, because the GIL is not fully escapable.**
   Py-ART, numpy, and matplotlib release the GIL for much of their work but
   not all of it, so heavy render load can still add tens of milliseconds of
   jitter to the event loop. That is survivable — but only if liveness is not
   tuned tight. The deployment docs specify `periodSeconds: 10`,
   `timeoutSeconds: 5`, `failureThreshold: 6` on `/health`: roughly a minute
   of sustained unresponsiveness before a restart, which is long enough that a
   restart means something is genuinely wrong rather than merely busy.

Readiness may be tuned more aggressively than liveness, because its failure
withdraws traffic (recoverable) rather than killing the process
(not recoverable, and it destroys in-flight renders).

**This is verified under load, not asserted.** §9 carries a test that holds
the render pool and queue fully saturated while asserting `/health` and
`/ready` both answer within their probe timeouts.

## 8. Observability

Every signal has exactly **two sinks**. Sink 0 is unconditional, local, and
dependency-free. Sink 1 is optional, remote, and OTLP.

| Signal | Sink 0 — always on | Sink 1 — opt-in |
|---|---|---|
| Logs | single-line JSON on stdout | OTLP logs → collector |
| Metrics | `GET /metrics`, Prometheus text | OTLP metrics → collector |
| Traces | completed spans as single-line JSON on stdout, at `DEBUG` | OTLP spans → collector |

Traces are the one signal with no *scrapeable* local sink — you cannot expose
a span the way `/metrics` exposes a counter. Their sink 0 is instead the same
stdout stream the logs use: each completed span is emitted as one JSON line
carrying `trace_id`, `span_id`, `parent_span_id`, start, duration, status, and
attributes, which is enough to reconstruct the tree offline with no collector
in the picture (§8.3).

Note this is a stronger claim than "log lines carry `trace_id`". Correlation
IDs on ordinary log records let you *group* a request's output; they do not
give you a span tree or per-stage timings. The span events do. Both exist, and
they are different things.

**The governing rule: a sink-1 failure is never an application failure.** It
does not fail startup, does not block or slow a request, does not flip
`/ready`, and does not crash the process. When sink 1 is broken the service
degrades to sink 0, which by construction cannot itself depend on anything
remote.

### 8.1 Logs

**Sink 0 — stdout.** One event per line, strict single-line JSON, UTF-8. No
multi-line records anywhere, ever; that is what makes the stream safe to parse
by line.

```json
{"ts":"2026-09-18T14:32:07.412Z","level":"INFO","logger":"radar.service","msg":"render complete","site":"TLX","source":"l2","format":"png","product":"base_reflectivity","scan_time":"2026-09-18T14:32:07Z","data_age_seconds":74.2,"duration_ms":2140,"cache":"miss","trace_id":"4bf92f...","span_id":"00f067..."}
```

- **Exceptions are flattened**, not dumped. The traceback becomes a single
  `exception` string field with escaped newlines. A stack trace that breaks
  the one-event-per-line rule defeats the format.
- **Third-party loggers are captured**, not left to their own formats. Uvicorn
  (including its access log), Py-ART, matplotlib, and botocore are all
  reattached to the JSON handler at startup with propagation disabled on their
  own handlers. This is the most common way a "structured logging" service
  ends up emitting plaintext lines in production, so it is an explicit
  requirement with a test, not an assumption. The same wiring **floors their
  level at `WARNING`** (uvicorn's access log excepted, which stays at `INFO`),
  so `LOG_LEVEL=DEBUG` stays usable instead of drowning in botocore — see
  §8.3.
- **No format knob.** Single-line JSON is the contract, not a preference.
  `LOG_LEVEL` is the only logging control.
- **Trace correlation fields are always populated.** Spans are created whether
  or not sink 1 is on (§8.3), so `trace_id` and `span_id` are present on every
  request-scoped line and group that request's output in plain `jq`.

**Sink 1 — OTLP logs.** A batching OTLP log handler attached alongside the
stdout handler, never instead of it. Every record still goes to stdout
regardless of sink 1's state.

### 8.2 Metrics

**Sink 0 — `GET /metrics`.** Prometheus text exposition, always served,
requiring nothing external.

**Sink 1 — OTLP push.** A periodic exporting reader pushing to the collector.

**One instrument set, two readers.** Both sinks are fed by a single
OpenTelemetry `MeterProvider` with two `MetricReader`s attached — a
`PrometheusMetricReader` backing `/metrics` and a
`PeriodicExportingMetricReader` for OTLP. Instruments are defined exactly once.
The alternative — `prometheus_client` for the scrape endpoint plus a separate
OTLP path — would define every counter twice and guarantee eventual drift,
since "what we measure" is shared knowledge, not shared shape.

**Migration caveat, stated plainly:** the OTel Prometheus exporter applies its
own name mangling (unit suffixes, `_total` handling), so DRAS's three existing
metric names (`REQUESTS_TOTAL`, `RENDER_DURATION`, `S3_ERRORS_TOTAL`) may not
survive byte-identically. The implementation plan must emit the actual
`/metrics` output and record a before/after name mapping in the deployment
docs. This is small and contained — Stormglass's sidecar has no metrics at all
today — but it is a real rename, not a no-op.

### 8.3 Traces

**Spans are always created; only export is optional.** A `TracerProvider` is
installed unconditionally. With `ENABLE_OTEL=false` no span processor is
attached, so spans are built and dropped — cheap, and crucially the trace
context still exists, which is what puts `trace_id` on every log line. With
`ENABLE_OTEL=true` a `BatchSpanProcessor` + OTLP exporter is attached. Nothing
about the application code differs between the two.

**The span tree mirrors the §3 pipeline**, so a trace reads as the design:

```
GET /v1/scan/{site}                      [server span]
├─ queue.wait                            ← time spent waiting for a worker (§2.5)
├─ cache.lookup                          ← hit/miss as an attribute
├─ source.latest                         ← S3 discovery
│  └─ S3.ListObjectsV2                   ← botocore instrumentation, free
├─ source.download
│  └─ S3.GetObject
├─ source.decode                         ← Py-ART
├─ render                                ← cartopy or contour
└─ archive.put                           ← local write or S3 PutObject
```

`queue.wait` as its own span is deliberate: the bounded queue in §2.5 is the
part of this design most likely to surprise someone under load, and a trace
that separates "waiting for a worker" from "actually rendering" answers that
question directly instead of leaving it inside one opaque duration.

Span attributes carry the same vocabulary as the metadata envelope — `site`,
`source`, `product`, `format`, `cache`, `scan_time`, `data_age_seconds`,
`bytes` — so traces, logs, and `X-Radar-Metadata` all say the same words.

**Instrumentation comes from libraries, not hand-rolled spans**, where it
exists: `opentelemetry-instrumentation-fastapi` for the server span and
`opentelemetry-instrumentation-botocore` for every S3 call. The latter is the
biggest win available here — S3 is the dominant external dependency and its
latency becomes visible for free.

**Context propagates in from callers.** The service accepts W3C `traceparent`,
so a span created in DRAS or Stormglass becomes the parent of the render. The
Go client (§4) wraps its retry transport in `otelhttp.NewTransport`, which
injects `traceparent` when the caller has a `TracerProvider` configured and is
a no-op when it does not — so Stormglass, which already runs a collector, gets
end-to-end traces immediately, and DRAS, which does not, pays nothing.

Sampling uses the standard `OTEL_TRACES_SAMPLER` variables, defaulting to
`parentbased_always_on`: this service handles renders per minute, not requests
per second, so sampling away any of them loses more than it saves.

#### Sink 0 for traces: span events on stdout

A span processor writes each completed span to stdout as **one JSON line**, in
the same stream and the same single-line discipline as the logs:

```json
{"ts":"2026-09-18T14:32:09.552Z","kind":"span","name":"source.download","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","span_id":"00f067aa0ba902b7","parent_span_id":"1a2b3c4d5e6f7081","start":"2026-09-18T14:32:08.310Z","duration_ms":1242,"status":"OK","attrs":{"site":"TLX","source":"l2","bytes":19471933}}
```

`parent_span_id` plus `duration_ms` is what makes this a real trace sink
rather than correlation: the tree and every stage's timing reconstruct from
the log stream alone, with `jq` and no collector.

OTel's stock `ConsoleSpanExporter` is unusable for this — it pretty-prints
multi-line JSON, which breaks the one-event-per-line contract in §8.1. A small
`JsonLinesSpanExporter` replaces it.

**Span lines are `DEBUG`-level, emitted on the `radar.trace` logger.** They do
not appear at the default `LOG_LEVEL=INFO`; `LOG_LEVEL=DEBUG` is the only
control, and there is no separate knob.

This is the right level for two reasons. Eight span lines per request is real
noise in a stream people actually read. And a per-request summary at `INFO`
would duplicate what is already there — the `render complete` record in §8.1
carries duration, cache outcome, and `data_age_seconds` for exactly that
purpose. The spans add the *decomposition*, which is a debugging concern.

So traces' sink 0 is **available without a collector but off at the default
level**, which is a deliberate asymmetry with logs and metrics: turning it on
costs one env var and no infrastructure, and it is what you reach for when you
are debugging a slow render and have no collector to hand.

**`LOG_LEVEL=DEBUG` must stay usable**, which it is not if it also unleashes
botocore. Noisy third-party loggers — `botocore`, `urllib3`, `matplotlib`,
`pyart` — are floored at `WARNING` regardless of `LOG_LEVEL`, so raising the
level surfaces this service's own detail and its span tree without drowning
them. Uvicorn's access log stays at `INFO`. This pairs with the
third-party-logger capture in §8.1: the same wiring that forces their *format*
also pins their *level*.

### 8.4 Sink-1 failure semantics

Spelled out, because "best effort" is too vague to implement against:

1. **Never fails startup.** `ENABLE_OTEL=true` with an unreachable collector
   starts normally. The service logs one WARN to sink 0 and runs.
2. **Never blocks a request.** Export is batched on a background thread; the
   request path never awaits an exporter.
3. **Never flips `/ready`.** An `otel_exporter` check is reported in `/ready`
   with `required: false`.
4. **Never crashes.** An explicit OTel error handler catches exporter
   exceptions at the SDK boundary and routes them to sink 0.
5. **Bounded memory.** A fixed-size queue per signal with drop-oldest, so a
   dead collector sheds records instead of growing the heap.
6. **Rate-limited complaints.** A dead collector would otherwise emit an error
   per batch forever. Only *state transitions* are logged at WARN — healthy →
   failing, failing → healthy — plus a periodic summary with the drop count.

**Sink 1's health is observable through sink 0**, which is the property that
makes the whole arrangement trustworthy:

```
radar_otel_export_failures_total{signal="logs|metrics|traces"} 43
radar_otel_dropped_records_total{signal="logs|metrics|traces"} 1180
radar_otel_last_export_success_timestamp_seconds{signal="logs|metrics|traces"} 1.758...e9
```

Those counters are served on `/metrics` — the sink that cannot fail — so a
broken exporter is always visible somewhere that does not depend on the
exporter.

### 8.5 Why this differs from `ARCHIVE_URI`

A misconfigured `ARCHIVE_URI` **fails startup** (§2.6) while a misconfigured
OTLP endpoint **does not**. That is deliberate, not an inconsistency: the
archive is the only copy of data that NOAA's buckets will age out, so failing
to write it is unrecoverable and silence is the worst outcome. Telemetry has a
fully functional sink 0 that loses nothing an operator cannot still see, so
refusing to boot over a remote collector would trade a complete service for a
partial observability gap.

### 8.6 Configuration

Standard OTel environment variables are honored rather than reinvented, and
`ENABLE_OTEL` matches Stormglass's existing fleet convention.

| Variable | Default | Meaning |
|---|---|---|
| `ENABLE_OTEL` | `false` | turn sink 1 on for all three signals |
| `OTEL_SERVICE_NAME` | `radar` | resource attribute |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | _(unset)_ | collector address; required when `ENABLE_OTEL=true` |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` | matches Stormglass's `:4317` collector |
| `OTEL_EXPORTER_OTLP_HEADERS` | _(unset)_ | auth headers, standard format |
| `OTEL_RESOURCE_ATTRIBUTES` | _(unset)_ | extra resource attributes |
| `OTEL_METRIC_EXPORT_INTERVAL` | `60000` | push interval, ms |
| `OTEL_EXPORT_TIMEOUT` | `10000` | per-export timeout, ms |
| `OTEL_QUEUE_SIZE` | `2048` | per-signal bounded queue; drop-oldest past this |
| `OTEL_TRACES_SAMPLER` | `parentbased_always_on` | standard OTel sampler selection |

Trace sink 0 has no variable of its own: span lines are `DEBUG` records on the
`radar.trace` logger, so `LOG_LEVEL=DEBUG` turns them on (§8.3). It is
independent of `ENABLE_OTEL` — sink 0 works with no collector configured,
which is the point of it.

`ENABLE_OTEL=true` with no `OTEL_EXPORTER_OTLP_ENDPOINT` **is** a startup
failure — it is a contradictory configuration, not a remote outage, and §8.4's
tolerance is for the latter.

## 9. Testing

- **Port both existing suites.** DRAS's 11 test modules
  (`test_service`, `test_render`, `test_render_route`, `test_s3`, `test_cache`,
  `test_basemap`, `test_furniture`, `test_metrics`, `test_decode`,
  `test_app_health`, `test_station_views`) cover most of the core already;
  Stormglass's `test_decode.py` covers the contour path.
- **Matrix tests.** All four cells exercised end to end against fixtures.
- **Fixtures.** DRAS contributes `KATX_test.ar2v.gz` for Level II. **Neither
  repo contains a committed NIDS file**, so capturing a Level III fixture from
  the bucket is an explicit task in the implementation plan, not an assumption.
- **S3 discovery.** `moto[s3]` against both sources. The two key-naming schemes
  (chunk assembly versus flat date-prefix scan with the UTC day-boundary
  fallback) are where bugs will live.
- **Cache.** Byte-budget eviction with a mixed workload of small PNGs and
  multi-megabyte GeoJSON bodies; concurrent renders with no global lock.
- **Queue.** Admission under saturation returns `queue_full` with
  `Retry-After` rather than blocking; cache hits still serve while the queue is
  full; wait timeout fires at `RENDER_QUEUE_TIMEOUT`; concurrency never exceeds
  `RENDER_WORKERS`; with `READY_FAIL_ON_QUEUE_FULL` at its default `true`, the
  hysteresis does not flip status on a transient full queue shorter than
  `READY_QUEUE_SATURATED_SECONDS`, in either direction, and `false` never flips
  it at all while still reporting the check.
- **Archive.** One shared suite run against **both** stores, parameterized on
  the `ArchiveStore` fixture, so `LocalStore` and `S3Store` are held to
  identical semantics: disabled writes nothing; enabled writes the raw bytes at
  the §2.6 key; a second request for the same scan in a different format
  archives once (`skipped_exists`); two concurrent writers of the same key
  produce one object; an interrupted write leaves no object rather than a
  truncated one; a runtime failure is logged and counted but does not fail the
  render; startup aborts on an unwritable destination and on an unknown URI
  scheme; the sweeper deletes only past the retention window and never at `0`.
  `S3Store` runs against `moto[s3]`, plus one test that the conditional-write
  fallback engages when the backend rejects `IfNoneMatch`. A round-trip test
  asserts an archive written by one store is readable by the other — that is
  what keeps the key layout a single contract rather than two.
- **Probe starvation (§7.6).** The load-bearing test of this whole design:
  saturate the render pool *and* fill the queue, then assert `/health` and
  `/ready` both answer inside their probe timeouts. Plus a guard test that no
  decode or render path executes on the event loop — the failure that no probe
  tuning can survive.
- **Observability.** Every stdout line parses as JSON with no multi-line
  records, including on an exception path (traceback flattened) and for
  uvicorn's access log, Py-ART, and botocore; no span lines appear at
  `LOG_LEVEL=INFO` and `LOG_LEVEL=DEBUG` produces a span tree that
  reconstructs from stdout alone without botocore flooding it; sink 1 failures
  never surface to a caller — an unreachable collector with `ENABLE_OTEL=true`
  starts, serves, keeps `/ready` green, and increments
  `radar_otel_export_failures_total`; `ENABLE_OTEL=true` with no endpoint
  fails startup; the queue drops oldest rather than growing.
- **Health.** Each check's pass and fail path, `READY_REQUIRE_SOURCES` gating,
  network-check caching, and the bounded worst-case latency of `/ready`.
- **Go client.** `httptest`-driven: raw and base64 paths, every sentinel, retry
  behavior, `NearestSite`/`IsValidSite`.
- **Contract test.** One test asserting the `X-Radar-Metadata` shape, run in
  both the Python and Go suites, so service and client cannot drift.

TDD throughout, per `superpowers:test-driven-development`.

## 10. Migration

Removal from the parent repos is **last**. Both sidecars are load-bearing
today, and neither repo is touched until the new service is green and
published.

**`radar` is its own Service.** It is deployed as a standalone Deployment +
Service that both parents reach over the network by URL, not as a sidecar
container inside either parent's Pod. This is a change from DRAS's current
topology, where the renderer is a second container in the dras Pod, and it is
what makes the readiness behavior in §2.5 correct by default.

**Phase 1 — build `radar`.** Both sources, both renderers, full matrix, health
checks, Go client, CI green, image published to `ghcr.io/jacaudi/radar`.
Nothing in DRAS or Stormglass changes.

**Phase 1.5 — deploy `radar` standalone.** Its own Deployment, Service, and
probes (`/health` liveness, `/ready` readiness and startup), reachable at a
stable in-cluster URL before either parent is repointed at it.

If the raw archive (§2.6) is wanted, this is where it is wired, sized against
the 2–4 GB/day/site figure with `ARCHIVE_RETENTION_DAYS` chosen deliberately.
**`s3://` is the better choice for a multi-replica deployment**: every replica
writes to one bucket with no shared filesystem, the conditional `PutObject`
makes concurrent writers of the same scan safe, and retention becomes a bucket
lifecycle rule instead of a sweeper. A local `ARCHIVE_URI` needs either a
`ReadWriteMany` volume shared by every replica or an accepted partitioned
archive — neither of which is a problem at one replica.

**Phase 2 — cut DRAS over.**
- Replace `dras/internal/renderer` with `radarclient` behind DRAS's existing
  `image.Source` adapter; handle `vcp` becoming `*int`.
- **Remove the renderer container from the dras Pod.** `chart/values.yaml`'s
  single-pod two-container layout collapses back to one container; the
  renderer image, its resource block, its probes, and its shared volume all
  come out, replaced by a `RADAR_URL` pointing at the Phase 1.5 Service. This
  is the largest chart change in the migration, not an image bump.
- Verify against a live render before proceeding.

**Phase 3 — cut Stormglass over.**
- Replace `internal/radar/{proxy,sites,select}.go` with `radarclient`; keep
  `internal/httpserver/radar.go` and its Contract C status mapping.
- Update `deploy/docker-compose.yml`, `deploy/kubernetes/values.yaml`, and the
  Dockerfile `HEALTHCHECK` path.
- **Set `READY_FAIL_ON_QUEUE_FULL=false`** on any single-replica `radar`
  deployment, including the Compose stack — with no sibling replica to shed
  to, withdrawing the only endpoint turns a slowdown into an outage. §2.5.
- Verify the browser radar card against a live scan before proceeding.

**Phase 4 — delete.** Only once both parents are verified in place:
`dras/renderer/`, `stormglass/radar/`,
`stormglass/.github/workflows/ci-radar.yml`, and the superseded Go packages in
both repos.

## 11. Repository and CI

- New git repository, `jacaudi/radar`, default branch `main`.
- `github-actions-align` standard: lowercase `taskfile.yml` contract, local
  reusable workflows, release-please, one required status check named `ci`.
- Renovate configured from `jacaudi/renovate-config`.
- Python pinned to 3.12 and **not bumped without verifying cartopy wheels
  first** — Stormglass issue #186 documents the exact failure mode, and it
  builds green, so the verification is "boot the image and render", never "the
  build passed".
- The Dockerfile keeps DRAS's two-stage `uv sync` (dependency-only sync, then
  project sync) and its uid-agnostic cartopy cache layout with the in-build
  verification step under uid 65532.

## 12. Out of scope for v1

- Products beyond `base_reflectivity` (l2) and `N0B`/`N0Q` (l3).
- Animation, multi-sweep, or volume-wide products.
- Authenticated S3 access.
- Any tile server or basemap hosting.
- Sources other than NEXRAD.
- **Reading back from the archive.** v1 writes the archive (§2.6) but never
  serves from it. A future `source=archive` — rendering a historical scan that
  has aged out of NOAA's real-time buckets — is the obvious next step, and it
  is why the key layout is a contract owned by one module rather than a path
  format inlined at the write site. It arrives as a new file under `sources/`
  that reads through the existing `ArchiveStore`, so it works against a local
  directory or a bucket for free, with no change to `level2.py`, `level3.py`,
  or either store.
- Archive compression, deduplication, or upload to object storage.
