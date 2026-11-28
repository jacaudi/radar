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
| Size | 1,737 LOC src (14 files), 1,190 LOC test (11 modules) | 175 LOC src, 34 LOC test, 2 files |
| Packaging | uv + hatchling, `src/` layout, mypy strict, ruff | pinned `requirements.txt`, flat, untyped |
| Py-ART | 1.19.5 (`>=1.18,<2`) | 2.2.5 |
| Caching | in Python: LRU PNG cache + parallel metadata LRU, global render lock | none; lives in Go `radar.Proxy` (LRU 8, 5-min TTL, 64-MiB body cap) |
| Consumer | Go `internal/renderer`, implements `image.Source` | Go `internal/radar.Proxy` → browser/MapLibre |

### 1.2 Convergence and divergence

**Converged, independently invented twice:**

1. Same stack and pipeline shape — with one material exception. **The two run
   different *major* versions of Py-ART**: DRAS pins `arm-pyart>=1.18,<2` and
   resolves **1.19.5**; Stormglass pins **2.2.5**. Cartopy differs too (0.24.1
   vs 0.25.0). "Identical plumbing" is the right shape but the wrong word, and
   the version split is a real migration risk rather than a detail — see §11
   for the chosen target and §9 for what it costs.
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
4. **Where site knowledge lives, and how sites are named.** Stormglass has the
   WSR-88D coordinate table and nearest-site selection in Go
   (`internal/radar/sites.go`, `select.go`); DRAS derives geometry from the
   Level II file plus `station_views.py` presets. More consequentially, **the
   two sources are keyed on different site-code forms** — 4-char ICAO for
   Level II, 3-char for Level III — and the 3-char form is lossy. This reaches
   the wire contract; §2.3.1 resolves it.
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
        views.py    # named view presets (from dras_renderer/station_views.py)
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
    site: str             # 3-char code, e.g. "TLX"  — see §2.3.1
    icao: str             # 4-char code, e.g. "KATX" — see §2.3.1
    source: str           # "l2" | "l3"
    product: str          # source-specific product name; see §2.3.3 for the l3 fallback
    scan_time: datetime   # tz-aware UTC
    elevation_deg: float
    vcp: int              # always present on both paths — see §2.3.2
    field_name: str       # the Radar field the renderers read
    complete: bool        # l2: whole volume present; l3: always True — see §2.6
    uploaded_at: datetime # S3 LastModified, for data_age_seconds
```

Both sources resolve to a single sweep before handing over. `level3` products
are already single-sweep. `level2`'s selection rule is stated exactly in
§2.3.4, because "the lowest elevation sweep" is ambiguous on a real volume.

### 2.3 Consequences of the full matrix

#### 2.3.1 Site codes: the two sources are keyed differently

This is the one piece of divergence §1.2's analysis missed, and it reaches the
wire contract.

- **Level II is keyed on the 4-char ICAO.** `dras/renderer/.../s3.py:113`
  lists `f"{station_id}/{vol_num}/"`, and `dras/chart/values.yaml:26` says
  `stationIds: "KATX,KRAX"`. The decoded volume reports
  `metadata['instrument_name'] == 'KATX'`.
- **Level III is keyed on the 3-char code.** `stormglass/radar/app.py:61`
  builds `f"{site}_{product}_{day:%Y_%m_%d}"`, and
  `deploy/kubernetes/values.yaml:46` sets `RADAR_SITE: ATX`.

**The 3-char form is lossy and the mapping is not derivable.**
`stormglass/internal/radar/sites.go` stores "the ICAO identifier with the
leading character dropped", which is correct only for the 1-character `K`
prefix. Thirteen sites have 2-character prefixes — `ABC ACG AEC AHG AIH AKC
APD` (`PA…`), `HKI HKM HMO HWA` (`PH…`), `GUA` (`PGUA`), `JUA` (`TJUA`) — so
no `K`-prepending rule works.

**Therefore `sites.json` carries both forms explicitly:**

```json
{"code": "ATX", "icao": "KATX", "lat": 48.194611, "lon": -122.49569}
{"code": "JUA", "icao": "TJUA", "lat": 18.115667, "lon": -66.078167}
```

**And `{site}` on the wire accepts either form, case-insensitively, and
normalizes.** Validation resolves the input against both columns; each source
then builds its key from the form it needs — `icao` for `l2`, `code` for `l3`.
Both parents keep their existing configuration unchanged: DRAS keeps passing
`KATX`, Stormglass keeps passing `ATX`. `X-Radar-Metadata` reports both fields
so a caller never has to do this mapping itself.

An input matching neither column is `400 unknown_site`, which is also the SSRF
allowlist guard (§2.7).

#### 2.3.2 `vcp` is present on both paths

Level III exposes VCP in the Product Description Block —
`pyart/io/nexrad_level3.py:733` (`("vcp", INT2)`), surfaced as
`NEXRADLevel3File.prod_descr["vcp"]`. Measured on
`stormglass/radar/tests/fixtures/TLX_N0B.nids`: `vcp = 35`, identical to the
KATX Level II fixture's `metadata['vcp_pattern']`.

`read_nexrad_level3` does not copy it into `radar.metadata`, but the l3 source
**already opens `NEXRADLevel3File` directly** to parse the site code from the
AWIPS ID (`stormglass/radar/decode.py:_read_site_code`), so `vcp` is one
attribute access away on an object already in hand.

`vcp` is therefore a non-null `int` in the metadata envelope, and **DRAS's Go
client needs no type change** — it keeps reading a plain `int`.

#### 2.3.3 `product` is source-specific vocabulary, not a shared enum

`l2` accepts `base_reflectivity` (default); `l3` accepts `N0B` (default) and
`N0Q`. Each source validates its own catalog. Forcing one shared name across
two genuinely different product catalogs would be a fake abstraction.

**The l3 N0B→N0Q fallback reports what it actually served.** When `product=N0B`
yields `no_recent_scan` and the source falls back to N0Q, the *served* product
is `N0Q`, and that is what appears in all three places — consistently, because
they are the same value:

- `X-Radar-Metadata.product` → `"N0Q"` (a caller must never be told it got N0B
  data when it did not)
- the §2.4 cache key → `N0Q`
- the §2.6 archive key → `N0Q`

A `requested_product` field carries the original `N0B` so the fallback is
visible rather than silent. This matches today's observable behavior:
`proxy.go:Get` recurses with `"N0Q"`, so the sidecar already returns
`metadata.product == "N0Q"`.

#### 2.3.4 Level II sweep selection, stated exactly

"The lowest elevation sweep" is ambiguous on a real volume, and two reasonable
implementers would pick differently. Measured on the KATX fixture (VCP 35):

```
sweep 0  el=0.48  reflectivity=220,484  velocity=0        ← surveillance cut
sweep 1  el=0.48  reflectivity=192,812  velocity=145,436  ← Doppler cut
sweep 6  el=0.48  reflectivity=223,476  velocity=0        ← SAILS/MRLE repeat, ~4 min later
sweep 7  el=0.48  reflectivity=196,163  velocity=150,921
```

Four candidates at the same elevation, and sweep 6 is materially fresher than
sweep 0 — roughly five minutes apart within one volume.

**Two different times, on two different types, deliberately.** `ScanRef`
carries the **volume start** (`Py-ART's time units base`), which is the
volume's identity: it is what the cache key folds in and what §2.6's archive
key is built from, and it is constant across the volume. `DecodedScan`
carries the **selected sweep's own time** (units base plus
`time['data'][0]`), which is what `scan_time` and `data_age_seconds` report
to a caller. Reporting the volume start for a sweep taken five minutes later
would misstate freshness by that much and would nullify the reason for
picking the last surveillance cut in the first place.

**The rule:** among sweeps whose `fixed_angle` is within 0.15° of
`min(fixed_angle)`, keep those that are **surveillance cuts** — a zero valid
count in the `velocity` field — and take the **last** of those. Last, because
freshest. The tolerance is required because the elevation is **0.48°, not
0.50°**. If no sweep qualifies, fall back to the last lowest-tilt sweep with
any reflectivity.

**A reflectivity valid-count condition does not work, and an earlier draft of
this section claimed it did.** Measured on the fixture, all four lowest-tilt
sweeps carry reflectivity — 220,484 / 192,812 / 223,476 / 196,163 gates — so
that condition excludes nothing and the rule lands on sweep **7**, a Doppler
cut whose reflectivity is range-folded, rather than sweep **6**, the fresh
surveillance cut. The velocity valid-count is what actually separates them:
the surveillance cuts (0 and 6) have none, the Doppler cuts (1 and 7) have
145,436 and 150,921. The table above always contained the numbers that
disprove the old rule.

**Correct an inherited bug while doing this.** `dras/renderer/.../decode.py:38`
and `render.py:295` both assert *"Py-ART sorts sweeps by ascending elevation,
so index 0 is the lowest tilt."* The measured `fixed_angle` array is
`[0.48 0.48 0.88 0.88 1.32 1.32 0.48 0.48 1.80 …]` — **VCP order, not sorted**.
It happens to start low, so DRAS gets away with it. Do not carry the assumption
forward.

#### 2.3.5 Payload sizes, measured

The earlier concern that L2→GeoJSON would be the dense, risky cell was wrong,
and it is worth recording why so it does not get re-raised.

| | finite gates | GeoJSON bytes | contour |
|---|---|---|---|
| TLX N0B (today's production path) | 330,814 | **11.92 MB** | 2.6 s |
| KATX L2 sweep 0 | 220,484 | **4.01 MB** | 1.1 s |

**N0B is not a decimated product.** It is product code 153, "Super Resolution
Base Reflectivity Data Array" — the 0.5° super-res reflectivity cut at 0.25 km
gate spacing, derived from the same Level II sweep. The two geometries match
to within 0.5% (720×1840 vs 720×1832), so L2→GeoJSON's worst case *equals*
the L3→GeoJSON worst case already running in production: the 19,471,933-byte
storm scan from Stormglass issue #185.

Consequently `GEOJSON_DECIMATE` **defaults to 1 (no decimation)**. Decimating
L2 but not L3 would make the new cell lower-fidelity than the existing one for
no reason. The knob remains for operators who want smaller payloads; when set
it applies a 2-D stride (`[::n, ::n]`, cutting points by n²), and §5 says so.

`GEOJSON_DBZ_LEVELS` defaults to `5:80:5`, which is `range(5, 80, 5)` —
**`stop` is exclusive**, so the top band is 75 dBZ, matching
`stormglass/radar/decode.py:_DBZ_LEVELS` exactly.

The real exposure is not the stride; it is the cache byte budget holding
several 12–20 MB bodies at once. That is handled in §2.4.

#### 2.3.6 PNG render options: six on the wire, the rest as config

`width`, `height`, `range_km`, `center_lat`, `center_lon`, and `view` with
`format=geojson` return `400 unsupported`. Silent ignoring hides caller bugs.

Those six are also the *complete* set of per-request PNG options. DRAS's
`RenderOptions` carries roughly 25 fields — `clutter_min_dbz`,
`despeckle_size`, `cities_max_scalerank`, `show_roads`, `show_peaks`,
`show_colorbar`, and so on. **The other ~19 become startup configuration, not
query parameters**: they are deployment-wide styling choices, and putting them
on the wire would make the cache key (§2.4) combinatorial for no benefit. They
keep their current DRAS defaults, read from env with a `RENDER_` prefix, and
are listed in the deployment docs rather than §5 — which is where the
`view` preset mechanism also lives, in `renderers/views.py`, ported from
`station_views.py` unchanged.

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

**Scan discovery precedes the cache lookup, and is itself cached.** Because
scan identity is part of the key, `source.latest()` must run before
`cache.get()` — DRAS does exactly this today (`service.py` calls
`_s3.latest_volume()` first). The consequence is that *every* request costs an
S3 `list_objects_v2`, including cache hits, and for Level II DRAS's `s3.py`
fans out one LIST per volume slot. DRAS mitigates this with its own `TTLCache`
over discovery; that carries over as `DISCOVERY_TTL_SECONDS` (default 30),
and §10 Phase 3 records the latency regression this creates for Stormglass,
which today absorbs repeat browser hits entirely in Go with zero network.

**Two bounds, not one: a per-payload cap and a total budget.**

`MAX_PAYLOAD_BYTES` (default 64 MiB) rejects an oversized payload outright
with `500 internal`, and never caches it. This is reinstated deliberately:
Stormglass's `proxy.go:26-33` arrived at 64 MiB empirically for issue #185 —
*"a hard bound: a body over it is rejected explicitly, never truncated and
handed to the JSON decoder"* — with two regression tests. Dropping Stormglass's
Go-side cache must not drop this with it.

`CACHE_MAX_BYTES` (default **256 MiB**) is the eviction budget, with
`CACHE_MAX_ENTRIES` (256) as a secondary cap. It is *not* derived from
Stormglass's 8 × 64 MiB: that was a never-reached ceiling on a rejection cap,
and real bodies measured 10.7–19.5 MB, so Stormglass's effective cache was
~120 MB. Converting a theoretical ceiling into a default heap budget the
service will actually fill — on top of `RENDER_WORKERS` threads each holding a
decoded volume — is how §2.5's OOM concern comes true.

**The container memory limit is part of this design, not an afterthought.**
The deployment ships `requests.memory: 1Gi`, `limits.memory: 2Gi`, sized as
256 MiB cache + 4 render workers × ~250 MB peak + interpreter and basemap
overhead. Changing `CACHE_MAX_BYTES` or `RENDER_WORKERS` without changing the
limit is a configuration error, and §5 says so.

**The global render lock is replaced, not removed.** DRAS serializes every
render behind one `threading.Lock` solely because `cachetools` is not
thread-safe. With four combinations that lock becomes the bottleneck. The cache
instead owns a small lock around its own reads and writes, and renders run
concurrently — but *bounded*, per §2.5. The lock is incidental backpressure
today (concurrency of exactly one); deleting it without a replacement would
leave renders to asyncio's default executor at `min(32, cpu_count + 4)`
threads, which for cartopy renders holding decoded volumes is an OOM kill
rather than a slowdown.

Consequently Stormglass's Go-side LRU and TTL are removed — but **not its body
cap**, which moves to `MAX_PAYLOAD_BYTES` above. The N0B→N0Q fallback moves
into `level3.py`; it is a Level III product-selection rule, not a client
concern, and §2.3.3 fixes what it reports.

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
2. **Queue is full** → `503 queue_full` **immediately**, without waiting. A
   full queue is a present fact, not something to wait on.
3. **Queue has a free slot** → the request is admitted and waits up to
   `RENDER_QUEUE_TIMEOUT` (default 10s) **for a worker**; past that it is
   `503 queue_full` too.

   These are two distinct conditions and an implementation must not collapse
   them into one timed wait on admission: doing so holds every rejected caller
   for the full timeout before answering, which is the hot-potato behavior
   this section exists to prevent and which invalidates §4's retry arithmetic.
   Both paths carry `Retry-After: 2`.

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

**The continuity condition is evaluated from timestamps, not from samples.**
The queue maintains monotonic `saturated_since` / `unsaturated_since` marks,
updated on every enqueue and dequeue, and the `/ready` handler compares them
against `now` at request time. This matters: §7.2's background refresher runs
every 30 s by default, and **a 30-second sampler cannot observe a 15-second
continuity window** — the flip would lag up to 45 s, and an episode that
satisfied the condition but ended between samples would never be seen at all.
Reading two in-process timestamps costs nothing and does no I/O, so §7.2
explicitly carves `kind: live` out of its no-inline-evaluation rule.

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

**Under fleet-wide saturation the `503 queue_full` guarantee degrades to
connection-refused, and that is accepted.** Replicas sit behind one Service and
share a workload, so heavy load saturates them together. Every replica then
withdraws, the Service drops to zero endpoints, and callers get a connection
error rather than the actionable `503` + `Retry-After` this section otherwise
promises. Kubernetes cannot express "never withdraw the last N endpoints", and
the alternatives — time-boxing the withdrawal, or a minimum-endpoint floor —
add machinery that weakens the shedding signal for a case that resolves itself
as soon as one replica drains. The Go client's retry transport treats a
connection error as retryable, so callers still back off; they just lose the
`Retry-After` hint. Operators who cannot accept that set
`READY_FAIL_ON_QUEUE_FULL=false` and take pure `503` shedding instead.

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
| Atomic write | temp file in the same dir, `fsync`, then `os.link` | a single `PutObject` is already atomic; payloads are ~8–20 MB, far under the 5 GB single-part limit, so no multipart |
| Idempotence | `os.link(tmp, final)` — atomic create-if-absent on POSIX; `FileExistsError` *is* `skipped_exists` | `PutObject` with `IfNoneMatch: "*"`; a `412 PreconditionFailed` *is* `skipped_exists` |
| Startup probe | `mkdir -p`, then write and delete a probe file | write a probe object **twice**, then delete — see below |
| Sweeper | walk date directories, unlink, prune empty dirs | `list_objects_v2` by prefix, `delete_objects` in batches |

`LocalStore` uses `os.link`, not `os.path.exists` followed by a write. The
latter is check-then-act: two replicas sharing the `ReadWriteMany` volume §10
Phase 1.5 contemplates would both observe absent and both write, making
guarantee #2 hold only by luck. `os.link` fails with `FileExistsError` when the
target exists, atomically, which is the same semantics `S3Store` claims.

**The S3 conditional-write capability is *detected*, not inferred from an
error.** The original design assumed a backend that does not support
`IfNoneMatch: "*"` would reject it. MinIO does not: per minio/minio#20346
(closed, "working as intended"), it honors `If-None-Match` only with an exact
ETag and **silently ignores the `"*"` wildcard**, so the write succeeds and
overwrites. There is no error to catch, the fallback would never fire, and
guarantee #2 would be quietly false — on a backend the Compose stack already
runs (`minio/minio:RELEASE.2024-10-13T13-34-11Z`).

So `verify_writable()` writes the probe object twice. If the second write
succeeds, the backend does not honor the wildcard; the store logs a single
`WARNING` naming the backend, records `conditional_writes: false` in the
`archive_dest` readiness detail, and runs `HeadObject` + `PutObject` for the
process lifetime, accepting last-writer-wins.

**Last-writer-wins is benign here, but only because of the completeness rule
below.** Two replicas archiving the same scan write byte-identical payloads
once partial volumes are excluded, so the race has no observable effect. Were
partial volumes archivable, it would be a correctness bug.

Conditional writes also require SigV4 — `UNSIGNED` cannot be used for the
archive, which is consistent with the credential split above. And AWS documents
`409 Conflict` for a conditional write racing a delete, which is reachable here
because the sweeper deletes while replicas write; it is mapped alongside 412 as
a retryable no-op rather than falling through to the generic error path.

#### Credentials are separate from the read path

The **read** path is deliberately anonymous (`UNSIGNED`) against NOAA's public
buckets. The **archive** destination is a private bucket that needs real
credentials, so `S3Store` builds its own boto3 client from the standard AWS
credential chain — environment, instance role, or web identity — never from
anything in code or in the image. `ARCHIVE_S3_ENDPOINT_URL` and
`ARCHIVE_S3_REGION` cover MinIO, R2, and other S3-compatible targets.

#### Write semantics (both backends)

1. **Only complete volumes are archived.** This is the rule that makes the
   feature work at all, and it is not obvious.

   A Level II `scan_time` is the **volume start time**, constant for the whole
   4–6 minute volume (`dras/renderer/.../s3.py:45`), and DRAS deliberately
   serves in-progress volumes: *"In-progress volumes are returned as-is — the
   renderer will operate on whatever chunks are present"* (`s3.py:9-10`).

   With first-writer-wins keying, that is a silent data-corruption path. A
   request 60 seconds into a volume fetches 4 of 60 chunks and archives them
   under `…_20260918T143000Z.ar2v`. Five minutes later the complete volume
   computes the **same key**, gets `412`, and is discarded. The archive
   permanently holds the truncated version, and the metric says
   `skipped_exists` — which reads as correct idempotence.

   So `ScanRef` carries `complete`, and **only complete scans are archived**.
   Level III objects are always complete. The accepted cost: a volume nobody
   requests after it closes is never archived. That is the right trade for a
   best-effort personal archive, where a missing volume is recoverable and a
   silently truncated one is not.

   The same key-identity issue already makes DRAS's render *cache* serve a
   partial-volume render for the remainder of the volume. Harmless in a cache,
   which expires; unrecoverable in an archive, which does not.
2. **Only on a real fetch.** A cache hit never re-downloads, so it never
   re-archives. One copy per distinct scan falls out of this naturally.
3. **Idempotent.** The same scan requested in two different formats archives
   once, and two replicas racing on the same scan produce one object — subject
   to the MinIO caveat above, which rule 1 renders benign.
4. **Atomic.** An interrupted write leaves no object rather than a truncated
   one a later reader would trust.
5. **Off the request path, with a bounded amount of it.** Archiving runs after
   the response bytes are produced and never blocks or fails a render. A
   runtime failure — disk full, expired credentials, bucket policy change,
   network partition — is logged at `ERROR`, counted, and otherwise ignored.

   Background work is explicitly bounded, because each pending task holds a
   10–20 MB payload alive: at most `ARCHIVE_MAX_INFLIGHT` (default 4)
   outstanding writes, each with `ARCHIVE_TIMEOUT` (default 30 s) and at most
   2 attempts. Past the in-flight limit the archive write is **dropped**, not
   queued, and counted as `outcome="dropped"`. A slow bucket must not become a
   memory leak in a service whose §2.4 budget is already accounted for.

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

A Level II volume runs roughly 8–20 MB (the KATX fixture decompresses to
8,486,850 bytes; 20 MB is the storm-scan end) and a site produces one every
4–6 minutes. One continuously-polled site is therefore **2.4–7.2 GB/day** —
the arithmetic, not the understated "2–4 GB/day" this section previously
carried. §10 Phase 1.5 sizes storage against the corrected range.

`ARCHIVE_RETENTION_DAYS` (default `0`, keep everything) enables an hourly
sweeper that deletes scans older than the window. The default keeps everything
because silently deleting a personal archive is worse than filling storage the
operator deliberately pointed at it — but the number is in §5 and in the
deployment docs so the choice is made with eyes open.

**What happens when storage fills**, since `0` is the default and the
`archive_dest` check is `required: false`: writes fail, each is logged at
`ERROR` and counted as `outcome="error"`, and the service keeps serving. That
is silent data loss for exactly the data the feature exists to preserve, so it
does not stay silent — `archive_dest` reports free space, the readiness body
carries it, and the deployment docs specify an alert on
`radar_archive_writes_total{outcome="error"}` rising. At 2.4–7.2 GB/day/site a
100 GB volume fills in 2–6 weeks, which is soon enough to matter.

**Retention is dated from `scan_time`, which needs one guard.** The l3 source
falls back to yesterday's UTC prefix across the day boundary
(`stormglass/radar/app.py:61-66`), so a scan fetched at 00:05Z can carry a
23:58Z `scan_time` and land in yesterday's directory. At
`ARCHIVE_RETENTION_DAYS=1` the sweeper running that same hour would delete it
minutes after it was written. The sweeper therefore skips any object whose
*write* time is within one retention period of now, regardless of its key date.

**On S3, prefer a bucket lifecycle rule to the sweeper.** It is server-side,
costs no `LIST`/`DELETE` requests, keeps working when the service is down, and
avoids the `409 Conflict` race with concurrent writers entirely. The sweeper
exists so both backends behave identically, not because it is the best tool on
S3; the deployment docs say so.

#### Metrics

```
radar_archive_writes_total{backend="s3",source="l2",outcome="written|skipped_exists|skipped_incomplete|dropped|error"} 412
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
sites currently listed in `stormglass/internal/radar/sites.go`, each carrying
**both** code forms plus coordinates (§2.3.1). Go embeds it with `go:embed`;
Python loads it at import. One file, three consumers (service validation, Go
`NearestSite`, Go `IsValidSite`), no hand-synced copies.

Populating the `icao` column is a real task, not a transformation: 150 sites
take a `K` prefix and 13 do not, so the plan builds the column from an
authoritative NWS station list and asserts all 163 resolve.

The service validates `{site}` against both columns before any S3 call. This is
the SSRF allowlist guard Stormglass's `handleRadar` relies on today — and it is
**new protection for the Level II path**. DRAS has no allowlist: its
`station_unknown` code appears only in `app.py`'s status map and is never
raised anywhere in the codebase, so today any string reaches the S3 prefix
builder.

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

`{site}` accepts either the 3-char code or the 4-char ICAO, case-insensitively,
and normalizes internally (§2.3.1). `TLX`, `tlx`, and `KTLX` are the same site;
`JUA` and `TJUA` are the same site. Each source then builds its own key from
the form it needs, so DRAS keeps sending `KATX` and Stormglass keeps sending
`ATX` with no change on either side.

### 3.1 Success responses

**`encoding=raw` (default)** — native media type, metadata in a header:

- `format=png` → `200 image/png`, raw PNG bytes
- `format=geojson` → `200 application/geo+json`, the FeatureCollection, which
  retains its own `metadata` member for browser consumers

Both carry `X-Radar-Metadata`, a compact single-line JSON object:

```json
{"site":"TLX","icao":"KTLX","source":"l2","product":"base_reflectivity",
 "requested_product":"base_reflectivity","format":"png",
 "scan_time":"2026-09-18T14:32:07Z","elevation_deg":0.48,"vcp":35,
 "bbox":[-99.1,34.3,-96.2,36.5],"data_age_seconds":74.2,"complete":true,
 "service_version":"1.4.0"}
```

A few hundred bytes, comfortably inside every relevant header limit.

Three field notes, each of which was ambiguous and is now not:

- **`bbox` is present on both formats.** On the GeoJSON path it is the contour
  step's byproduct, as today. On the PNG path — where DRAS emits no bbox — it
  is computed from the same finite-gate lon/lat extent, so the field means the
  same thing regardless of format. It describes the *data*, not the rendered
  view; a `center_lat`/`center_lon`/`range_km` override changes the PNG's
  framing and does not change `bbox`.
- **`version` is the field name everywhere.** `/health` and `/ready` use
  `version`; this envelope uses `service_version` only because it is namespaced
  alongside radar data. DRAS's `renderer_version` is retired. One name per
  surface, stated so nobody has to guess.
- **The embedded GeoJSON `metadata` member is a documented subset** of the
  header envelope: `site`, `icao`, `source`, `product`, `scan_time`, `bbox`.
  An earlier draft called for emitting the full envelope in both places to
  avoid a second contract. That is structurally awkward — the renderer does
  not know `data_age_seconds`, so the service would have to re-serialize a
  multi-megabyte FeatureCollection just to add seven fields — and it buys
  little, since Go ignores unknown fields either way. The subset stays, and a
  contract test asserts it is a **strict subset** of `X-Radar-Metadata` with
  identical values, which is what actually prevents drift. It is a superset of
  the four fields Stormglass's `proxy.go` decodes today, so it is
  backward-compatible.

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

- **Carries DRAS's retry transport, with an explicit and narrowed policy.**
  Per-attempt timeouts with exponential backoff, honoring `Retry-After`
  (integer seconds; `httpretry/transport.go:247-260` does not parse HTTP-date).
  Stormglass has no retry today, so this is an upgrade for it — but DRAS's
  stock policy is wrong for two of this service's codes and must not be
  inherited unchanged:

  | Code | Status | Attempts | Why |
  |---|---|---|---|
  | `decode_failed` | 502 | **1, no retry** | Deterministic. DRAS's `shouldRetry` retries 502, so today an undecodable scan costs 4 attempts × (S3 LIST + a 10–20 MB `GetObject` + a decode guaranteed to fail) with jitter up to 30 s between — ~2 minutes and 4× the egress to learn nothing. |
  | `queue_full` | 503 | **2 max** | `RENDER_QUEUE_TIMEOUT=10` means 4 attempts becomes 4×(10 s + reject) + backoff ≈ 46 s, which directly defeats §2.5's "fail fast rather than hold the caller". Two attempts caps it near 22 s. |
  | `no_recent_scan` | 404 | 1 | Not in the retryable set — one of the reasons §6 moves it off 503. |
  | `unknown_site`, `unsupported` | 400 | 1 | Deterministic. |
  | `internal`, network errors, 408/429 | — | 4 | Genuinely transient; stock policy. |

  Without this table, the retry transport and the queue work against each
  other while the design claims they are complementary.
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
| `AWS_REGION` | `us-east-1` | NOAA read-path bucket region |
| `DISCOVERY_TTL_SECONDS` | `30` | TTL on `source.latest()` results; every request needs one (§2.4) |
| `MAX_PAYLOAD_BYTES` | `67108864` | reject a rendered payload above this; never cached (§2.4) |
| `CACHE_MAX_BYTES` | `268435456` | byte budget for the payload cache; **paired with the container memory limit** (§2.4) |
| `CACHE_MAX_ENTRIES` | `256` | secondary entry cap |
| `GEOJSON_DECIMATE` | `1` | 2-D gate stride (`[::n, ::n]`, cuts points by n²); `1` = no decimation (§2.3.5) |
| `GEOJSON_DBZ_LEVELS` | `5:80:5` | `start:stop:step` in dBZ; **`stop` exclusive**, so the top band is 75 |
| `RENDER_WORKERS` | `min(4, cpu_quota)` | bounded render executor size (§2.5); see the cgroup note below |
| `RENDER_QUEUE_DEPTH` | `2 × RENDER_WORKERS` | queue slots in front of the executor |
| `RENDER_QUEUE_TIMEOUT` | `10` | seconds a request waits for a worker before `queue_full` |
| `ARCHIVE_URI` | _(unset)_ | archive destination (§2.6): a local path, `file://`, or `s3://bucket/prefix`. Startup fails if unwritable or the scheme is unknown |
| `ARCHIVE_RETENTION_DAYS` | `0` | `0` keeps everything; above 0, an hourly sweeper deletes older scans. On S3, prefer a lifecycle rule |
| `ARCHIVE_MAX_INFLIGHT` | `4` | outstanding background archive writes; past this they are dropped, not queued (§2.6) |
| `ARCHIVE_TIMEOUT` | `30` | seconds per archive write, max 2 attempts |
| `ARCHIVE_S3_ENDPOINT_URL` | _(unset)_ | S3-compatible endpoint for the archive only (MinIO, R2); never affects the anonymous read path |
| `ARCHIVE_S3_REGION` | _(unset; required for `s3://`)_ | region for the archive bucket |
| `READY_REQUIRE_SOURCES` | `l2,l3` | which source checks gate `/ready` (§7.3) |
| `READY_CACHE_SECONDS` | `30` | TTL on network readiness checks |
| `READY_FAIL_ON_QUEUE_FULL` | `true` | sustained queue saturation flips `/ready`; set `false` for single-replica deploys (§2.5) |
| `READY_QUEUE_SATURATED_SECONDS` | `15` | hysteresis window in both directions for the above |

Read-path S3 access is anonymous (`UNSIGNED`) against public buckets; no
credentials are read or required. The archive path is separate and signed
(§2.6), and conditional writes require SigV4, so `UNSIGNED` is not an option
there.

Three notes the implementation must not guess at:

- **`RENDER_WORKERS` must read the cgroup quota, not the host CPU count.**
  `os.cpu_count()` reports the *node's* cores and ignores the CFS quota, so on
  a 64-core node with `limits.cpu: 2` it would start 4 render threads against
  2 cores of quota — CPU throttling, which is exactly the mechanism that adds
  event-loop jitter and trips the liveness probe §7.6 exists to protect. Use
  `len(os.sched_getaffinity(0))` and read `/sys/fs/cgroup/cpu.max`, taking the
  lower. (`os.process_cpu_count()` would be ideal but is 3.13+, and §11 pins
  3.12.)
- **`ARCHIVE_S3_REGION` has no default.** It deliberately does not inherit
  `AWS_REGION`, which is the *public NOAA read bucket's* region and is also a
  standard boto3 variable steering the read path. Coupling a private archive's
  region to the public read region is a footgun; `s3://` requires it
  explicitly.
- **`CACHE_MAX_BYTES` and `RENDER_WORKERS` are paired with the container
  memory limit** (`requests: 1Gi` / `limits: 2Gi`, §2.4). Raising either
  without raising the limit is a configuration error, and startup logs the
  computed worst-case footprint at `INFO` so the pairing is visible.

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

**Two deliberate behavior changes.**

**`no_recent_scan` moves from 503 to 404**, and the reason is stronger than
tidiness: `httpretry.shouldRetry` retries 503, and §4 mandates that transport.
As a 503, a permanently-absent object would burn four attempts plus full-jitter
backoff. 404 is not in the retryable set. Stormglass's own HTTP layer is
unaffected — `proxy.go:220` switches on the `error` **string** and
`httpserver/radar.go:99` on the `errors.Is` sentinel, so the browser still sees
503; only the sidecar-facing status changes. Any Stormglass test asserting on
the sidecar's status rather than the sentinel needs updating, and
`proxy.go:106`'s doc comment is status-flavored and should be reworded.

**`unknown_site` is 400 where DRAS's unused `station_unknown` was 404.** This
is a new code path, not a re-status: as §2.7 notes, DRAS never raises
`station_unknown`, so the allowlist itself is new on the Level II path. 400 is
right — a site outside the allowlist is a malformed request, not a missing
resource.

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
- `live` — **evaluated inline, at request time**, from in-process state. Only
  `render_queue` is of this kind; it is `required: true` unless
  `READY_FAIL_ON_QUEUE_FULL=false`, per §2.5.

**No check performs I/O on a probe request.** `static`, `startup`, and
`network` results are read from the background refresher's latest snapshot; see
§7.6. If a `network` result is older than 3 × `READY_CACHE_SECONDS` it is
reported with `"stale": true` and treated as failing — a refresher that has
stopped is itself a problem — but the probe still answers immediately rather
than blocking to find out.

**`live` is the deliberate exception, and it has to be.** §2.5's hysteresis is
a 15-second continuity condition, and the refresher samples every 30 s; a
30-second sampler cannot observe a 15-second window without aliasing it away.
So `render_queue` is computed in the handler by comparing two monotonic
timestamps the queue maintains on enqueue and dequeue. That is a pair of
integer comparisons — no I/O, no lock held by a render, no executor — so it
honors the rule's intent while satisfying §2.5's timing. Stated explicitly
because the blanket phrasing would otherwise lead an implementer straight to
the 30-second snapshot.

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
4. **Connection headroom — sized against keep-alive pools, not against the
   render queue.** `--limit-concurrency` is set to a large absolute number
   (512), well above any plausible sum of client keep-alive pools.

   It is worth being precise about what this does *not* do, because the
   obvious reasoning is inverted. `--limit-concurrency` is a **single global
   counter with no reservation**: once the limit is hit, uvicorn 503s
   *everything*, `/health` and `/ready` included, and it rejects as soon as
   request headers are received — before ASGI dispatch — so mechanisms 3 and 5
   never get a chance to run. It also **counts idle keep-alive connections**,
   so sizing it near `RENDER_QUEUE_DEPTH + RENDER_WORKERS` (12 at the defaults)
   would let two Go clients' idle pools alone exhaust it and 503 every probe
   without a single render in flight. And uvicorn's 503 never reaches FastAPI,
   so it carries no `Retry-After` and no `{"error":"queue_full"}` body, which
   §4's sentinel mapping depends on.

   So this mechanism is a last-ditch overload valve, not the probe guarantee.
   The probe guarantee comes from 1, 2, and 3. Sizing it high keeps the valve
   from firing in normal operation, which is the whole job.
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
(not recoverable, and it destroys in-flight renders). **Specify it**, though,
or kubelet defaults silently break §2.5's symmetry: at `periodSeconds: 10,
failureThreshold: 3` the designed 15 s window becomes ~45 s to withdraw and
~25 s to restore. The deployment docs specify `readinessProbe:
periodSeconds: 5, failureThreshold: 2, successThreshold: 1`, which keeps
observed behavior close to the designed 15 s in both directions.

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

**Migration reality, stated plainly:** DRAS's exported metric names are
`renderer_requests_total`, `renderer_render_duration_seconds`, and
`renderer_s3_errors_total` (the `REQUESTS_TOTAL`-style spellings are Python
identifiers, not metric names). Every name in this document is `radar_*`, so
**the rename is total regardless of what the exporter does** — it is not an
"exporter mangling" caveat. Any existing dashboard or alert breaks. Small and
contained, since Stormglass's sidecar has no metrics at all today, but real.

The exporter *does* additionally mangle (`_resolve_metric_name` → prefix +
`sanitize_full_name`, `map_unit()`, `_populate_counter_family` appending
`_total`), which means an instrument named `..._duration_seconds` with unit
`"s"` risks emitting `..._duration_seconds_seconds`. **Treat every `radar_*`
name in this document as intent, not contract.** The implementation plan
generates the authoritative name table from real `/metrics` output and puts it
in the deployment docs.

Three conditions on adopting the OTel reader, each of which bites silently:

1. **Pass `registry=CollectorRegistry()` explicitly.** `PrometheusMetricReader`
   defaults to `prometheus_client`'s *global* `REGISTRY`, which would
   reintroduce the `python_gc_objects_collected_total` / `python_info`
   collectors DRAS deliberately excludes with a custom registry
   (`metrics.py:6`).
2. **Pin `opentelemetry-exporter-prometheus` and accept its status.** It is
   `0.65b0`, Beta. §8's claim that `/metrics` "cannot fail" is true of the
   *network* — it is not true of the dependency, and §11 records this as an
   accepted risk alongside the cartopy pin.
3. **Single uvicorn worker, permanently.** The exporter has no multiprocessing
   support (open upstream issue #3747). The Dockerfile hard-codes one worker
   and says why. This is compatible with §2.5's in-process queue and cache,
   which assume one process anyway — but it is now a constraint, not an
   incidental choice.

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
├─ source.latest                         ← S3 discovery; MUST precede the cache
│  └─ S3.ListObjectsV2                   ← botocore instrumentation, free
├─ cache.lookup                          ← hit/miss as an attribute
│                                          (hit ⇒ the spans below are absent)
├─ queue.wait                            ← time waiting for a worker (§2.5)
├─ source.download
│  └─ S3.GetObject
├─ source.decode                         ← Py-ART
├─ render                                ← cartopy or contour
└─ archive.put                           ← local write or S3 PutObject
```

The ordering is not cosmetic. `source.latest` **must** come first because scan
identity is part of the cache key (§2.4), so the lookup is impossible before
discovery — DRAS does it in this order today. And `queue.wait` comes *after*
`cache.lookup` because §2.5 rule 1 has cache hits bypass the queue entirely; a
trace showing a hit that waited on the queue would be describing a different
service than the one §2.5 specifies.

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
5. **Bounded memory — for traces and logs.** The SDK batch processors use
   `collections.deque([], max_queue_size)` with `appendleft`, so the oldest
   record is evicted and a dead collector sheds instead of growing the heap.
   **Metrics are different and the spec must not pretend otherwise:**
   `PeriodicExportingMetricReader` holds no record queue — it snapshots
   instruments at each interval — so there is nothing to bound and nothing to
   drop. `radar_otel_dropped_records_total{signal="metrics"}` is therefore
   always zero by construction, and §9's drop test carves metrics out.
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
| `OTEL_EXPORTER_OTLP_TIMEOUT` | `30000` | per-export timeout, ms (standard name and default) |
| `OTEL_BSP_MAX_QUEUE_SIZE` | `2048` | bounded span queue; drop-oldest past this |
| `OTEL_BLRP_MAX_QUEUE_SIZE` | `2048` | bounded log-record queue; drop-oldest past this |
| `OTEL_TRACES_SAMPLER` | `parentbased_always_on` | standard OTel sampler selection |

Trace sink 0 has no variable of its own: span lines are `DEBUG` records on the
`radar.trace` logger, so `LOG_LEVEL=DEBUG` turns them on (§8.3). It is
independent of `ENABLE_OTEL` — sink 0 works with no collector configured,
which is the point of it.

`ENABLE_OTEL=true` with no `OTEL_EXPORTER_OTLP_ENDPOINT` **is** a startup
failure — it is a contradictory configuration, not a remote outage, and §8.4's
tolerance is for the latter.

## 9. Testing

- **Port both existing suites — across a Py-ART major version.** DRAS's 11 test
  modules (`test_service`, `test_render`, `test_render_route`, `test_s3`,
  `test_cache`, `test_basemap`, `test_furniture`, `test_metrics`,
  `test_decode`, `test_app_health`, `test_station_views`) cover most of the
  core; Stormglass's `test_decode.py` covers the contour path. But DRAS's
  render path currently runs **Py-ART 1.19.5** and §11 targets **2.2.5**, so
  this is a port, not a lift-and-shift. `read_nexrad_archive`,
  `extract_sweeps`, `gate_longitude`, `RadarMapDisplay`, and
  `pyart.correct.despeckle_field` are each an explicit verification step.
- **Matrix tests.** All four cells exercised end to end against fixtures. The
  two new cells have specific residual risks worth naming. **L3→PNG** was
  expected to be at risk from `instrument_parameters=None` and an all-zeros
  `time['data']`; measurement disproved both — `plot_ppi_map(embellish=False)`
  handles them, and L3→PNG renders. The real Py-ART 2.x break is elsewhere:
  the colormap is registered as `NWSRef`, **not** `pyart_NWSRef`, so every
  ported `cmap=` string must be renamed or every PNG render raises
  `ValueError`. **L2→GeoJSON** should be measured once on a storm scan,
  since the committed KATX fixture is a quiet scan (220k finite gates) and the
  §2.3.5 worst-case argument rests on gate geometry rather than that byte
  figure.
- **Fixtures — both already exist.** `dras/renderer/tests/fixtures/
  KATX_test.ar2v.gz` for Level II and `stormglass/radar/tests/fixtures/
  TLX_N0B.nids` (226.9 KB, with `PROVENANCE.md`) for Level III. No capture task
  is needed.
- **Site codes.** Both forms resolve to the same site; case-insensitive; all
  163 entries have a populated `icao`; the 14 non-`K` prefixes
  (`PA*`, `PH*`, `PGUA`, `TJUA`) round-trip; an unknown string is
  `400 unknown_site` before any S3 call is made.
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
  scheme; the sweeper deletes only past the retention window, never at `0`, and
  never an object written within one retention period regardless of its key
  date. A round-trip test asserts an archive written by one store is readable
  by the other — that is what keeps the key layout a single contract rather
  than two.

  Three tests that exist because the obvious version would prove nothing:
  **(a)** an **incomplete** Level II scan is never archived
  (`skipped_incomplete`), and the complete volume with the same `scan_time`
  archives normally afterwards; **(b)** capability *detection* is tested by a
  double-write probe, not by a mocked rejection — the original "fallback fires
  when the backend rejects `IfNoneMatch`" test would pass against a mock while
  MinIO silently overwrites (§2.6); **(c)** before the suite leans on
  `moto[s3]` for any of this, confirm moto actually implements
  `If-None-Match: "*"` with a 412. If it does not, the S3 conditional path is
  untested and needs a real MinIO container in CI instead.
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
  fails startup; the span and log queues drop oldest rather than growing —
  **with metrics carved out**, since `PeriodicExportingMetricReader` has no
  record queue to drop from (§8.4).
- **Go client retry policy (§4).** Each code gets its documented attempt count:
  `decode_failed` is attempted once, `queue_full` at most twice, `no_recent_scan`
  once, `internal` four times. This is a regression test against inheriting
  DRAS's stock `shouldRetry`, which retries 502 and 503.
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
the 2.4–7.2 GB/day/site figure (§2.6) with `ARCHIVE_RETENTION_DAYS` chosen
deliberately.
**`s3://` is the better choice for a multi-replica deployment**: every replica
writes to one bucket with no shared filesystem, the conditional `PutObject`
makes concurrent writers of the same scan safe, and retention becomes a bucket
lifecycle rule instead of a sweeper. A local `ARCHIVE_URI` needs either a
`ReadWriteMany` volume shared by every replica or an accepted partitioned
archive — neither of which is a problem at one replica.

**Phase 2 — cut DRAS over.**
- Replace `dras/internal/renderer` with `radarclient` behind DRAS's existing
  `image.Source` adapter. No metadata type change is needed — `vcp` stays a
  plain `int` (§2.3.2) — and DRAS keeps passing 4-char ICAO station IDs
  unchanged (§2.3.1).
- **Remove the renderer container from the dras Pod.** `chart/values.yaml`'s
  single-pod two-container layout collapses back to one container; the
  renderer image, its resource block, its probes, and its shared volume all
  come out, replaced by a `RADAR_URL` pointing at the Phase 1.5 Service. This
  is the largest chart change in the migration, not an image bump.
- Verify against a live render before proceeding.

**Phase 3 — cut Stormglass over.**
- Replace `internal/radar/{proxy,sites,select}.go` with `radarclient`.
  `internal/httpserver/radar.go` **keeps its Contract C status mapping but
  cannot be left untouched** — it references the deleted package at four
  points: `radar.IsValidSite` (`:56`), `radar.Metadata` in the `RadarProxy`
  interface (`:26`), and `radar.ErrNoRecentScan` / `radar.ErrDecodeFailed`
  (`:99`, `:101`). Each moves to its `radarclient` equivalent.
- **Write the `RadarProxy` adapter.** `radarclient`'s shape
  (`GeoJSON(ctx, site, opts) → scan.Data/.Metadata`) does not satisfy the
  existing `Get(ctx, site, product) (json.RawMessage, radar.Metadata, error)`
  interface. A thin adapter at the consumer site keeps `handleRadar` and its
  tests unchanged.
- **Change the port.** The sidecar is `:8081` (`radar/Dockerfile` `EXPOSE`,
  its `HEALTHCHECK`, and `RADAR_SIDECAR_URL: http://localhost:8081`); the
  unified service defaults to `:8080` (§5).
- **Remove Stormglass's own pod sidecar.** `deploy/kubernetes/values.yaml:83-87`
  runs a `radar` container inside the stormglass pod — the same topology
  change Phase 2 makes for DRAS, and it was previously described as DRAS-only.
- Update any test asserting on the sidecar's HTTP status rather than on an
  error sentinel; `no_recent_scan` moves 503→404 (§6), and `proxy.go:106`'s
  doc comment describes the fallback in terms of 503.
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
- **Py-ART pinned to 2.2.5**, Stormglass's version. DRAS's Level II render path
  runs 1.19.5 today, so porting it is a plan task with explicit verification
  steps (§9), not a dependency bump.
- **cartopy 0.24.1 and matplotlib 3.11.1**, a combination neither parent runs
  today (DRAS: cartopy 0.24.1 + matplotlib 3.10.9; Stormglass: matplotlib
  3.11.1 + cartopy unpinned). It is recorded here as a decision rather than an
  accident, and it is verified: the full pin set resolves and both L2→PNG and
  L3→PNG render on Python 3.12.
- **Python pinned to 3.12 — conservatively, not because wheels are absent.**
  Cartopy 0.26.0 publishes manylinux wheels for cp311/cp312/cp313, so the
  evidence supports `≤3.13`; 3.12 is the version both parents run today and
  changing two things at once is not worth it. What must not be bumped
  casually is the *ceiling*: Stormglass issue #186 documents cartopy building
  from source on 3.14 and producing an extension that imports fine at build
  time and fails at first render. **The image builds green in that state**, so
  the verification is always "boot the image and render", never "the build
  passed".
- **Accepted dependency risks**, recorded here so they are decisions rather
  than surprises: `opentelemetry-exporter-prometheus` is Beta (`0.65b0`) and
  has no multiprocessing support, which pins the service to a single uvicorn
  worker (§8.2).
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
