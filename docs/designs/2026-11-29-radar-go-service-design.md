# radar in Go — design

Date: 2026-11-29. Status: revision 4 — updated on 2026-11-30 to the code as built
(§16 lists every change and the ruling behind it). Revision 3: Design-gate pass 1 found 4 Blocking,
16 Significant and 22 Minor findings; pass 2 found 1 Blocking, 7 Significant
and 11 Minor. Every one is addressed below and listed in §14.

Supersedes the *implementation language* of
`docs/designs/2026-09-18-radar-service-design.md` (the "service design"). Its
wire contract (§3), error model (§6), readiness model (§7) and migration plan
(§10) stay in force except where this document changes them (§9).

## 1. Intent

Rewrite the Python radar service (`service/`) in Go, in this repository, so a
caller gets a radar image back faster.

**Why (owner, 2026-11-29):** faster render times, meaning the **caller's whole
wait** on a request that misses the cache, not only the drawing step.

Measured from the ODE pod (arm64) against live S3, KTLX, 2026-11-29, with a
script that no longer exists (§3 note); re-measured by `task perf:python`
before it is used as a baseline:

| Stage of a cache-miss PNG | Level II today | Level III today |
|---|---|---|
| Find the latest scan | 18–20 s (one LIST per slot 0–999) | 0.45 s |
| Download + decode | 0.3–0.7 s | 0.25 s |
| Render (warm process) | ~6 s | ~6 s |
| Render (cold process) | 27–34 s | 27 s |
| **Caller waits (warm)** | **~25 s** | **~7 s** |

Three changes attack that wait: a Go renderer (≈1.5 s for a full frame in
experiment 5), a new Level II search (≈1 s, §6.2), and pre-rendering the sites
callers watch (§6.9).

## 2. Goals, non-goals, anti-goals

**Goals**

1. Same wire contract v1 (service design §3) at `GET /v1/scan/{site}`, so
   `radarclient`, DRAS and Stormglass need no change. Two intended differences,
   both owner decisions: the OpenAPI spec is served (§9 #5) and the N0B→N0Q
   fallback is gone (§6.4).
2. **Never slower than Python, and never slower than itself** (owner,
   2026-11-29: "not a hard gate, but make sure we aren't going backwards").
   - *Gate, before cut-over* (method in §11 item 5): for L2 PNG, L3 PNG, L2
     GeoJSON and L3 GeoJSON, Go's time per stage (discovery, download, decode,
     render) and in total is not significantly slower than Python's
     (`benchstat`, p < 0.05, and more than 5% slower counts as slower).
   - *Gate, from then on:* committed Go benchmarks fail `task perf:check` on a
     statistically significant slowdown of more than 10% against the committed
     baseline of the same architecture.
   - *Reported, not enforced:* cache-miss targets on arm64 of **L2 PNG ≤ 3 s,
     L3 PNG ≤ 2.5 s, L3 GeoJSON ≤ 3 s** (Stormglass's path).
3. With pre-rendering on, a request for a watched target (site + source +
   format, default options) is served from cache (`< 50 ms` server time) while
   the target's published entry is fresh (§6.9). The image trails the newest
   chunk by at most the staleness bound (default 300 s; typically one poller
   cycle once the lowest sweep is full); the age is exported as a metric.
4. Decoded data identical to Py-ART 2.2.5 on the committed fixtures, except
   Level III ranges, which follow the ICD (§6.4, owner decision 10).
5. A pure-Go (`CGO_ENABLED=0`) multi-arch image (linux/amd64 and linux/arm64).
   The Python image is amd64-only because arm-pyart 2.2.5 ships no aarch64
   wheel; the cluster has arm64 workers.
6. Follow `~/.config/reference/go-standards.md`, enforced by `bin/custom-gcl`
   (go-tricorder), with the one recorded deviation in §9 (#4).

**Non-goals (v1)**

- OTLP metric push and traces (service design §8.2 Sink 1, §8.3); unbuilt in
  Python too.
- The raw archive (`ARCHIVE_URI`, service design §2.6); unbuilt in Python too.
- New products beyond `base_reflectivity` (l2) and `N0B`/`N0Q` (l3).
- Repointing DRAS or Stormglass (service design §10 Phases 2–4 proceed later,
  against the Go image).
- Fixing the Python service's two known bugs (pyplot thread race; pyproj 3.8.0
  basemap shift). Nothing calls it; it is deleted at the end (§11 item 7).
- Multiple replicas coordinating. One replica is the supported deployment, as
  for Python (single uvicorn worker). With several, each polls and caches on
  its own, and two replicas may serve different scans of one site for up to one
  poller cycle.

**Anti-goals** — the port fails even if it "works" when:

- A rendered image is placed differently from the data it draws (the pyproj
  3.8.0 failure mode: basemap 25 km off the radar).
- One request's cancellation, slowness or failure fails another request (no
  shared cancellation, §6.1).
- A blank env value starts a degraded service (Global Constraint 9).
- Pre-rendering starves on-demand requests, or serves a frozen scan without
  bound (§6.9).
- The Level II search returns anything but the newest volume without falling
  back (§6.2).

## 3. Evidence

All five go/no-go experiments are recorded in
`reports/Go libraries for radar migration.md`.

**Spike code:** `/mnt/scratch` was wiped when the pod restarted at 08:04 on
2026-11-29; the spike code was then rebuilt exactly by replaying the session's
recorded file writes from OpenCode's database, into
`research_notes/Go libraries for radar migration/spikes/` (untracked, home
volume). `spikes/rerun.sh` re-ran experiments 1, 2, 4 and 5 with identical
results, and `spikes/images/` holds the side-by-side frames. The spikes are
reference material for the builder, not code to copy: every piece is rewritten
under TDD, and every reference is regenerated (§11 items 2 and 5).

| # | Experiment | Result |
|---|---|---|
| 1 | Level II decode vs Py-ART | Bit-identical, 4,574,400 gates (KATX sweeps 0,1,6,7; `smoke_l2.bin`); `bwiggs/go-nexrad/archive2` decodes correctly but is unfit as a dependency (12 `logrus.Fatal/Panic`, 17 unchecked reads, go 1.12) |
| 2 | Level III decode vs Py-ART | Bit-identical, 1,324,800 gates; a 462-line stdlib decoder for product 153 |
| 3 | Isobands | Skipped by the owner: write our own; `skysparq/grid-to-isobands` (no licence) is a design study only, no code copied |
| 4 | Projection vs PROJ | LCC within 7×10⁻⁹ m on all 163 sites; full gate-placement chain within 0.112 m on 1.32 M vertices |
| 5 | Full frame vs Python PNG | Owner signed off; 17 layers, 0 overlapping labels, 1.5–1.6 s vs 6.1 s warm |

## 4. Approaches considered

| | A. Go port + new Level II search + pre-render (**chosen**) | B. Keep Python; fix the search; add pre-render | C. Go front end, Python render sidecar |
|---|---|---|---|
| L2 cache-miss wait | ~3 s | ~7 s (render stays ~6 s) | ~7 s |
| L3 cache-miss wait | ~2.5 s | ~7 s | ~7 s |
| arm64 image | yes | no | no (sidecar) |
| Cost | the largest: decoders, clutter filter, renderers, isobands, service layer | small | two runtimes, an internal RPC contract |
| Why not | — | misses the "faster render" goal | keeps every Python cost and adds a hop |

The owner chose A, with both trigger kinds (§6.9).

## 5. Architecture

One Go service binary, `cmd/radar`, and two tools, `cmd/radar-frames` and
`cmd/radar-perf` (the cut-over gate's measurement driver, §11 item 5; D25), in
the existing module `github.com/jacaudi/radar`. The root `go.mod` is shared with
`radarclient`: huma v2.41.0 declares `go 1.26.10`, so the whole module needs
Go ≥ 1.26.10 and `radarclient` consumers inherit that floor. Splitting the
service into its own module is the later option if that floor matters (ledger
Task 26 ruling).

```
     on-demand trigger (HTTP, internal/server)   pre-render trigger (internal/prewarm)
                     \                                 /
                      v                               v
        ┌──────────────── pipeline.Serve(ctx, ScanRequest, mode) ────────────────┐
        │ validate → resolve site → discover (§6.2; TTL, single-flight;          │
        │ published entry for watched targets, §6.9) → cache → render            │
        │ single-flight → queue admission → download → decode → range clip →     │
        │ clutter mask → render → size check → cache.Set                         │
        └──────────────────────────────────────────────────────────────────────────┘
```

**Packages**

| Package | Job |
|---|---|
| `cmd/radar` | `main`: viper config, wiring, the API server, the admin server (`/metrics`), signals, the `healthcheck` and `version` subcommands |
| `cmd/radar-frames` | Cobra CLI for `task viewer` and the smoke viewer leg (§11 item 4) |
| `cmd/radar-perf` | the cut-over perf gate: `measure`, `fetch`, `turnover`, `compare`, `pinned` behind `task perf`, `task perf:check` (§11 item 5) |
| `internal/config` | the typed `Config`, the blank guard, Python-identical parsers (§10) |
| `internal/server` | Huma API: routes, query validation, error envelope, encodings |
| `internal/pipeline` | `Serve`; declares what it consumes: the `Renderer` interface, the `Fetcher` interface (find, download, decode) and the `Source` struct that pairs a `Fetcher` with its products and default product (D6) |
| `internal/prewarm` | the pre-render trigger (§6.9) |
| `internal/scan` | shared data types and contract names only: `Site`, `Ref` (was `ScanRef`), `DecodedScan`, `RenderOptions`, `Metadata`, the six error codes (`ErrorCodes()`), and the source, format and fallback-reason names declared once |
| `internal/s3` | the minimal anonymous S3 client (§6.12) |
| `internal/source/level2` | discovery (§6.2), `History`, download, sweep selection |
| `internal/source/level3` | discovery, `History`, download |
| `internal/nexrad/archive2` | Level II decoder (§6.3) |
| `internal/nexrad/nids` | Level III decoder (§6.4) |
| `internal/geo` | WGS84 geodesic, ellipsoidal LCC, Py-ART beam model and gate edges (§6.5) |
| `internal/clutter` | the clutter mask (§6.6) |
| `internal/render` | the NWSRef colour table; range clip |
| `internal/render/png` | the PNG renderer (§6.7) |
| `internal/render/geojson` | the GeoJSON renderer and isobands (§6.8) |
| `internal/basemap` | embedded Natural Earth layers (§6.7.2) |
| `internal/basemap/gen` | `go generate` tool that builds the embedded data |
| `internal/cache` | byte-bounded LRU (§6.10) |
| `internal/queue` | render admission (§6.11) |
| `internal/readiness` | readiness monitor (§7) |
| `internal/metrics` | OTel meter provider + Prometheus exporter (§8) |
| `internal/httpretry` | existing; also wraps the S3 client (§6.12) |
| root package `radar` | existing, plus **two additive public names**: `Lookup(code string) (Site, bool)` and the type it returns, `Site` (code, ICAO, lat, lon; the formerly private `site`, exported because `Lookup`'s signature needs it; D7). Today it otherwise exports only `NormalizeSite`, `NearestSite`, `IsValidSite`. A public-API addition: non-breaking, but permanent |
| `radarclient/` | behaviour unchanged. Its tests read the fixtures at their new path (§11 item 1), and the lint pass touched `client.go` (`errors.AsType`, `new(*json.UnmarshalTypeError)`), `options.go` (`//nolint:tricorder` with a reason) and seven test files (D8; plan Task 1 step 4) |

**Seams (Patchbay).** A new **source** implements `pipeline.Fetcher`, is wrapped in a
`pipeline.Source` and is registered in `cmd/radar`; a new **renderer** implements `pipeline.Renderer`
and is registered there; a new **trigger** calls `pipeline.Serve` and is
started there. Each interface is declared by its consumer (go-standards §12)
and has two implementations today. `History(n)` is not on `pipeline.Source`:
`cmd/radar-frames` declares its own one-method interface.

## 6. Components

### 6.1 Request handling, cache key and single-flight

`pipeline.Serve` keeps the Python service's order and rules, which are the
spec (`app.py:202-235`, `service.py:115-178`):

1. `encoding`, `source` and `format` are checked before the site (as
   `app.py:202-211`); then the site (3-char or ICAO, case-insensitive, via
   `radar.Lookup`) → `unknown_site`; then the product is validated against the
   source **before** anything is keyed on it (`service.py:231-240`).
2. PNG-only parameters on GeoJSON and `min_dbz` on PNG → `unsupported`, judged
   on which query keys were present, not their values.
3. A `view` preset resolves to center and range (`renderers/views.py`; one
   entry today, `ATX`/`metro`); an unknown view falls back to radar-centred.
4. Discover (§6.2, §6.9) → `no_recent_scan` when none. A "no scan" result is
   cached for `DISCOVERY_TTL_SECONDS` like any other (as Python does).
5. Cache key: the fields of `_cache_key` (`service.py:301-345`), including
   `requested_product`, the locator length `n<k>`, resolved center/range/size,
   and `min_dbz` (GeoJSON only).
6. Hit → return, `data_age_seconds` recomputed. Miss → render single-flight
   (below) → queue (§6.11) → download → decode → range clip (`RANGE_LIMIT_KM`)
   → clutter mask → render → payloads over `MAX_PAYLOAD_BYTES` are rejected
   (`internal`, never cached) → cache → return.

**Single-flight without shared cancellation** (gate B2). Discovery is
single-flighted per (source, site, product), renders per cache key, with
`golang.org/x/sync/singleflight`:

- the shared work runs under a context derived from the **service root
  context** (cancelled at shutdown, §7; go-standards §13), not from any
  request, plus its own deadline (discovery: 30 s; render:
  `RENDER_QUEUE_TIMEOUT` + 60 s), so no caller's disconnect cancels it;
- every caller uses `DoChan` and selects on its own `ctx.Done()`, so each
  caller can leave alone;
- **waiter protocol** (gate pass 2 S1): one mutex guards a map from flight key
  to {waiter count, cancel func}. A joiner, under the lock, increments the
  count and calls `DoChan`. A leaver, under the lock, decrements it; at zero it
  calls `cancel()`, `group.Forget(key)` and deletes the entry, all before
  unlocking, so no new caller can join a cancelled flight. A `-race` test has
  the last waiter leave while a new one arrives;
- **cancel only before a worker is held** (gate pass 2 S2): when the last
  waiter leaves while the flight waits for admission or a worker, it is
  cancelled. Once it holds a worker, the render finishes under its own deadline
  and fills the cache, so a client retry after a short per-attempt timeout
  (`radarclient.Config.Timeout`) hits, as it does in Python;
- queue admission happens **inside** the flight, always in the on-demand mode
  (§6.11); after admission the flight checks the cache again before rendering,
  so a render that finished meanwhile (for example a pre-render of the same
  key) is not repeated. The poller never starts or joins a flight (§6.9).

**Request deadline** (gate pass 2 S6): each API handler's context gets a
deadline of `WriteTimeout − 5 s` (50 s, §7). The value is derived in one
place: `cmd/radar` defines `apiWriteTimeout` and passes
`server.WithHandlerDeadline(apiWriteTimeout − 5 s)` to the server, so the two
cannot drift (D5; the server's own 50 s default exists only for a bare
`server.New`; `TestBuildRoutes` pins that `cmd/radar`'s value leaves the write
timeout five seconds, and `internal/server`'s `TestDeadlineReturnsEnvelope`
pins that the option takes effect). On expiry the caller gets the
envelope: `queue_full` if it was still waiting for admission or a worker,
otherwise `internal` ("request deadline exceeded", during discovery as well as
during a render); the flight carries on (rule above) and fills the cache. The
poller's own discovery is bounded by the same 30 s discovery timeout. A client
that hangs up is counted as an `internal` outcome but not reported to the
error hook, so a disconnect is not a WARN.

`data_age_seconds` uses the wall clock; TTLs use the monotonic clock.

**Cancellation inside work.** CPU-bound stages check `ctx.Err()` between
stages and once per ray (Level III decode, clutter, isobands), once per
message (radial) in the Level II record parse loop (D17, fixed to match this
sentence), or per pixel row (PNG radar layer); after a worker is held, only shutdown and the flight's own
deadline cancel that context.

### 6.2 Level II discovery (new search)

Replaces the 1,000-LIST fan-out. Facts (live, 2026-11-29, gate pass 1):

- slots are **1–999**; slot 0 exists at none of the 163 sites; the ring wraps
  999 → 1;
- along the ring, in write order, each slot's newest stamp increases from the
  oldest volume to the newest, then drops to the oldest again: a rotated sorted
  sequence. Slots not yet overwritten keep older volumes, and a slot being
  overwritten can hold two volumes (`level2.py:124-131`);
- rings can be nearly full: PAIH had 777 of 999 slots populated, with
  4.3–4.4-minute volumes. So a gap after the newest volume is not guaranteed.

**Algorithm (newest volume):**

1. `ListObjectsV2(prefix="{ICAO}/", delimiter="/")`, following continuation
   tokens. The common prefixes come back in lexical order (`KTLX/1/`,
   `KTLX/10/`, `KTLX/100/`, …) and may include the query prefix itself: parse
   each slot number, discard anything non-numeric, and sort numerically → the
   populated slots `P` in ring order. Intervals of `P` are circular (an
   interval may wrap from 999 to 1).
2. If the current interval has ≤ 32 slots: LIST every slot in it and go to
   step 5.
3. Sample the slots at index `⌊k·|I|/32⌋`, k = 0…31, of the current interval
   `I` (so the interval's first slot is always sampled; a counter reset that
   restarts at slot 1 is then seen in round 1), and LIST them concurrently
   (`errgroup`, at most 32 in flight). Each slot's key is its winning stamp
   (the largest `YYYYMMDD-HHMMSS` prefix among its keys, as `level2.py` does).
   A sampled slot whose LIST comes back empty (it expired after step 1) is
   dropped from the round, not ranked. Let `s_i` be the sample with the
   largest key (on a tie, the last tied sample in ring order) and `s_{i+1}` the
   next sample in ring order. The newest volume lies in `[s_i, s_{i+1})`.
   Recurse on that interval (step 2). Two rounds cover 999 slots.
4. **Rotation check** (round 1 only, over the whole ring): walking the samples
   circularly, there must be **exactly one descent**, and it must be `s_i →
   s_{i+1}`. Any other descent means the ring holds more than one run (for
   example an RDA volume-counter reset): discovery falls back to the full
   fan-out (one LIST per slot of `P`, at most 32 in flight), logs it, and
   increments `radar_discovery_fallback_total{source="l2",reason="rotation"}`.
5. Among the LISTed slots, apply `level2.py:history`'s rules unchanged: the
   winning stamp per slot, drop header-only (`-S`) sets unless nothing else
   exists, rank by stamp. **If the newest is header-only**, walk back through
   `P` from it in ring order, LISTing slots in concurrent batches of 32, until
   a usable volume is found or `P` is exhausted (gate pass 2 S5: an aborted,
   header-only predecessor must not push the answer ~31 slots back).
6. **Freshness guard** (gate pass 2 B1): a newer run shorter than the sample
   spacing (about 31 slots, ~2.5 h) that sits wholly between two samples is
   invisible to steps 3–4. So if the chosen volume's newest chunk
   `LastModified` is older than `DISCOVERY_STALE_MINUTES` (constant, 20), run
   the full fan-out (`reason="stale"`) and take its answer. That result is
   cached for 10 minutes rather than `DISCOVERY_TTL_SECONDS`, so a radar that is
   down for maintenance costs one fan-out per 10 minutes, not one per 30 s.

Cost: 1 + about 64 LISTs over two concurrent rounds (≈ 0.33 + 2 × 0.3 s on the
pod), fewer for sparse rings. Discovery is TTL-cached
(`DISCOVERY_TTL_SECONDS`) and single-flighted (§6.1).

**`History(n)`** (owner: keep `task viewer`'s animation): find the newest as
above, then walk back through `P` in ring order, LISTing slots in concurrent
batches of 32, until `n` usable volumes are found or the ring is exhausted;
return them oldest first, the contract of `level2.py:history`. When the search
took the fallback, `History(n)` instead ranks the full listing by stamp, as
Python does (a ring-order walk after a counter reset would step into the
previous lap). Level III `History(n)` ports `level3.py:history`.

**Acceptance:** (a) a recorded listing of **all 163 sites** (delimiter LIST
plus, per slot, the key suffixes and `LastModified`, stored compactly and
gzipped under `testdata/discovery/`; the capture script records its size),
captured once by a script kept in the repo; for each site, the new search and
`History(5)` equal the old full fan-out's result over the same listing;
(b) synthetic fixtures: a full ring (999 slots); the head in the middle of a
run; the head at slot 999 with the next at 1; a slot mid-overwrite; a
header-only newest; a header-only newest whose predecessor is also header-only;
two runs, both sampled (must return the newest, by search or fallback); a
newer run shorter than the sample spacing between two samples (the freshness
guard must fire and return it); an empty sampled slot (no fallback); (c) live:
median discovery on the pod is recorded by `task perf` (pass 2 measured 0.97 s
for KTLX and 1.02 s for PAIH with this algorithm's LIST pattern).

### 6.3 Level II decoder (`internal/nexrad/archive2`)

Our own code, stdlib only, with `bwiggs/go-nexrad/archive2` (MIT) as the
reference; keep its notice in any file that copies code. NOAA ICD 2620002 is the
authority.

- Input: the concatenated chunk bytes the source downloads (gzip archive or
  real-time chunk sets). Every read error is returned, never panics; fuzzed.
- **Memory budgets** (D28; plan Task 8, "a memory budget"): one decode may
  inflate at most 256 MiB and decode at most 128 Mi gates (`errInflatedBudget`,
  `errGateBudget`), charged as reads happen, so a hostile bzip2 stream cannot
  exhaust the pod. `internal/nexrad/archive2/testdata/gen_hostile.py` builds the
  hostile fixture the budget tests use.
- Volume header, LDM records (bzip2), Messages 5 (VCP; fixed angles = code ×
  360/65536) and 31 (radials; REF, VEL, RHO moments).
- **Decode only what is drawn, in parallel.** stdlib `compress/bzip2` takes
  1.83 s single-threaded on arm64 for the whole KATX volume (builder check,
  measured). Each LDM record is an independent bzip2 stream, so records are
  decompressed concurrently (`errgroup`, at most `runtime.GOMAXPROCS(0)` in
  flight), consumed in record order, and decoding stops once the last sweep
  whose fixed angle is within the selection tolerance (from Message 5's cut
  list) has ended, or at the end of the data for an in-progress volume.
  Acceptance: the selected sweep is identical with and without early stop; the
  decode benchmark is recorded (§11 item 5).
- Dates: days since 1970-01-01 with day 1 = 1970-01-01 (bwiggs'
  `Message31Header.Date()` omits the −1 and is a day late; do not copy it).
- **Sweep selection** = `select_sweep` (`level2.py:238-283`): candidates are
  sweeps whose fixed angle is within 0.15° of the lowest fixed angle; prefer the
  *last* candidate carrying REF and no VEL data (a surveillance cut); else the
  last with REF; else the last candidate. Fixed angles, not measured radial
  elevations.
- Output (`scan.DecodedScan`): per-radial azimuth and measured elevation, gate
  ranges, REF in dBZ (NaN for codes 0 and 1), RHO when present, the selected
  sweep's time (first radial), fixed elevation, VCP (missing → `decode_failed`),
  radar lat/lon, `complete`.
- **Partial sweeps** are normal: an in-progress volume's selected sweep may
  cover only part of the circle (`smoke_l2.bin`: 120 of 720 radials). They are
  decoded as they are; §6.7 and §6.8 handle the gap.
- Acceptance: bit-identical to Py-ART 2.2.5 for REF, RHO, azimuths, ranges,
  selected sweep, time and VCP on `KATX_test.ar2v.gz`, `smoke_l2.bin` and the
  stormy and in-progress volumes captured in §11 item 2.

### 6.4 Level III decoder (`internal/nexrad/nids`)

Our own code, stdlib only, ICD 2620001 as the authority: WMO/AWIPS header,
message header, product description block, bzip2 symbology block, packet 16
(digital radial data array). Scale from the product description block. Errors
returned, fuzzed.

- **Products and bin spacing** (ICD 2620001Y Table III): **153 (N0B): 250 m**,
  the nominal super-resolution gate (the table lists 0.13 nmi × 0.5°; owner
  decision 10). **94 (N0Q): 1 km** (0.54 nmi × 1°). Py-ART's 249.75 m for 153
  (range-scale factor 999 × 0.25) is not copied: the ICD defines that factor as
  cos(elevation), scaled by 0.001 (p. 121), a horizontal-projection hint, and
  our beam model already projects.
- **No N0B→N0Q fallback** (owner, 2026-11-29). NOAA stopped publishing N0Q
  around September 2022 (no `TLX_N0Q_*` keys after 2022-09; none in 2026 at ATX,
  LOT, FWS or AMX). `product=N0B` with no N0B → `no_recent_scan`;
  `product=N0Q` is still accepted and decoded. `requested_product` stays in the
  metadata and equals `product`.
- Acceptance: values, masks, azimuths, time and elevation bit-identical to
  Py-ART on `smoke_l3.nids`; ranges at 250 m. N0Q: one 2022 archive file from
  the bucket, captured as a fixture, golden values from Py-ART, ranges at 1 km.

### 6.5 Geometry (`internal/geo`)

Py-ART's gate-edge interpolation and 4/3-earth beam model (Doviak and Zrnić),
the WGS84 geodesic direct and inverse (Vincenty, iterated to convergence), and
the ellipsoidal two-standard-parallel Lambert Conformal Conic (Snyder, USGS PP
1395), standard parallels 33° and 45° (cartopy's default, `crs.py:1715`),
centred on the view centre. Rewritten from the formulas; experiment 4 shows it
works.

**One Earth model, WGS84, for both formats** (owner decision 9). Python's
GeoJSON used Py-ART's spherical Earth (R = 6,370,997 m) and its PNG used WGS84;
the same gate differed by up to 687 m at 230 km. Gate lon/lat for GeoJSON and
gate pixels for PNG both come from the WGS84 azimuthal-equidistant inverse
(geodesic direct from the radar).

Acceptance: LCC within 1 m of PROJ on all 163 sites on a ±300 km grid; gate
placement within 1 m of Py-ART + cartopy (computed with pyproj 3.7.1) on KATX.

### 6.6 Clutter mask (`internal/clutter`)

Port `renderers/clutter.py` exactly, as a boolean "excluded" mask over
(rays × gates):

1. invalid (NaN) gates;
2. below `min_dbz` (`RENDER_CLUTTER_MIN_DBZ` for PNG; the GeoJSON data floor
   `GEOJSON_MIN_DBZ` or the request's `min_dbz` for GeoJSON);
3. RHO below `RENDER_CLUTTER_MIN_RHOHV`, only when the scan carries RHO;
4. despeckle, as Py-ART 2.2.5 `correct/despeckle.py`: label the non-excluded
   gates with **8-connectivity** (a 3×3 structuring element) over (rays ×
   gates); join the first and last rays (the azimuth seam) **only when the
   sweep spans 360°** (Py-ART's `_check_for_360`, delta 5°); exclude every
   feature smaller than `RENDER_DESPECKLE_SIZE` gates.

`RENDER_CLUTTER_FILTER=false` disables 2–4 (1 always applies).

Acceptance: the mask equals Py-ART's `GateFilter.gate_excluded` on every L2 and
L3 fixture, including the stormy, in-progress and partial ones, at both the PNG
and the GeoJSON floor (golden files, §11).

### 6.7 PNG renderer (`internal/render/png`)

Experiment 5's design, signed off by the owner, rewritten, with two owner
changes.

- `github.com/fogleman/gg` v1.3.0 (MIT) for vector layers and text;
  `CGO_ENABLED=0`. gg imports `github.com/golang/freetype` (FreeType Licence or
  GPLv2; we take the FreeType Licence): its attribution goes in `NOTICE`.
  Fonts: DejaVu Sans and Sans Bold, embedded, with the Bitstream Vera licence
  in `NOTICE`.
- **Fonts and concurrency** (gate S10): the parsed `*truetype.Font` values are
  shared process-wide (parsed once at startup; gg's `LoadFontFace` re-parses on
  every call). A `font.Face` is not safe for concurrent use
  (`x/image/font/font.go:29`), so each render creates its own faces, cached per
  size inside that render only. A concurrent-render test runs under `-race`.
- Layout identical to `png.py` + `furniture.py`: figure `width ×
  (height + strips)` at `RENDER_DPI` (default 100) for point→pixel, a
  `border_px` inset, a 0.50 in colour-bar strip, a 0.88 in footer strip, or a
  0.30 in title strip when the footer is off. The projected view is ±`range_km`
  E–W and ±`range_km × aspect` N–S around the view centre.
- **Radar layer by inverse projection per pixel**: pixel → LCC inverse →
  geodesic inverse from the radar → slant range (beam model) → ray via a 0.01°
  azimuth table built from gate edges → gate via range edges. No antialiasing.
  **Gates at true size** (owner decision 3). The azimuth table marks every
  bin no ray covers as **no data**; it never snaps to the nearest ray, so a
  partial sweep leaves the rest of the circle empty. Colour from the 256-entry
  NWSRef table, index `int((v − vmin)/(vmax − vmin) × 256)` clamped to
  [0, 255], as matplotlib does. `RENDER_CMAP` accepts only `NWSRef`.
- **Draw order** (owner decision 8): water background → land fill → lake fills
  (`lakes` 10m, `lakes_north_america` 10m) → **radar** → counties → states →
  coastline → borders → lake outlines → roads → city dots → peak markers →
  radar marker → scale bar → north arrow → labels → frame → colour bar → footer.
- Text is drawn after the map clip is released: gg composites the whole canvas
  through a clip mask on every `DrawString` (`context.go:739-749`). Labels stay
  inside the map by construction.
- **Label placement**: greedy, 8 candidate positions around each point
  (default up-right first for peaks and cities; the radar marker's label
  defaults to the **right**, as Python's `furniture.py:177-186` places it
  with `ha="left"`, `va="center"`; D15); obstacles are all markers, the north arrow and
  placed labels; a label that fits nowhere is dropped and counted
  (`radar_labels_dropped_total`). Order: radar marker label, scale bar label,
  peaks, then cities in Natural Earth record order. Replaces adjustText.
  `RENDER_DECONFLICT_LABELS=false` places every label at its default position
  with no avoidance (Python's halo-only fallback), so overlaps are possible.
- Scale bar: 20 km of true distance at the bottom right (Python approximated it
  with 111 km per degree; not copied).
- City selection (`scalerank ≤ RENDER_CITIES_MAX_SCALERANK`, inside the lon/lat
  extent) and the curated peaks (`basemap.py`'s `_PEAKS_BY_STATION`, KATX only)
  as in Python. Footer: `scan_lines`' fallbacks (`furniture.py:273-290`), chosen
  by measured width. Every `RENDER_SHOW_*` toggle keeps its meaning.
- `bbox` in the metadata keeps Python's per-format meaning: for PNG, the extent
  of finite gates **before** the clutter mask (`png.py:299-320`). Both
  renderers compute it from each ray's first and last finite gate plus every
  32nd gate between (`bboxStride`), which is accurate to about a metre; exact
  equality with Python is impossible under decision 9 (WGS84 against Py-ART's
  sphere) (D16; ledger Task 19 ruling).
- Output: PNG bytes exactly `width` wide, deterministic for a given input and
  service version (no clock in the image; tests pin the version string shown
  in the footer).

Acceptance: renders the KATX and TLX fixtures at the default size in ≤ 2 s on
the pod; every toggle exercised; zero overlapping labels with deconfliction on;
a **registration test** asserting that the radar site marker and the radar
data's centre land on the same pixel; a partial-sweep test (`smoke_l2.bin`)
asserting no pixel outside the swept sector is painted; golden-image tests
with a per-pixel tolerance the builder picks and records.

**Golden images are Go's own output** (designer's call). Python's PNG cannot be
the reference: draw order, gate size, labels and the scale bar change on
purpose, and the locked pyproj 3.8.0 shifts its basemap 25 km. The goldens are
generated by the Go renderer and committed only after the registration test
passes. The owner signs them off at the final review, side by side with
Python reference PNGs regenerated then with pyproj 3.7.1 (§11 item 2); the
handoff lists both sets of paths.

#### 6.7.1 Colour table

The 256 RGBA entries of Py-ART's `NWSRef` colormap as sampled by matplotlib,
committed as a Go table (Py-ART is BSD-3; notice in `NOTICE`). The GeoJSON
renderer uses the same table. The table is generated in Go (`go generate` in
`internal/render/gen`) from `testdata/reference/nwsref_hex.json`, matplotlib's
`to_hex` of each entry, with channels rounded as Agg rounds them: Python's PNG
goes through `pcolormesh` float face colours and Agg rounds, which the
reference PNGs confirm (408,965 pixels differ only under rounding against 622
under truncation on `l2-storm`). The byte-sampled `nwsref.json`
(`cmap(i, bytes=True)`) differs on 186 of the 256 entries and is not used
(D26; ledger Task 15 ruling).

#### 6.7.2 Basemap data (`internal/basemap`)

Natural Earth (public domain) layers the PNG uses: land 10m, lakes 10m,
lakes_north_america 10m, admin_2_counties_lakes 10m, states 50m, coastline
50m, borders 50m, roads 10m (types Major Highway, Secondary Highway, Beltway,
Bypass; interstate = Major Highway + Beltway), populated_places 10m (name,
lon/lat, scalerank).

- **Source, pinned:** the versioned Natural Earth tag v5.1.2 of `nvkelso/
  natural-earth-vector`, fetched as individual `.shp` and `.dbf` files from
  `raw.githubusercontent.com` (18 files), one URL and **sha256 per file**
  recorded in the generator, not per release zip; a mismatch fails generation
  (D13; plan Task 18). (cartopy's URLs are
  unversioned, `shapereader.py:323`.)
- **Coverage, fixed** (gate S6): every geometry is clipped to two boxes: lon
  −180…−50, lat 5…75 (CONUS, Alaska, Hawaii, Puerto Rico, Canada's south,
  Mexico's north) and lon 135…155, lat 5…25 (Guam). `center_lat`/`center_lon`
  accept anywhere on Earth (`app.py:192-193`); a view outside the boxes renders
  with no basemap layers (water background, radar, furniture), which is
  documented in the OpenAPI description. A tall view can reach far beyond the
  boxes (the N–S extent is `range_km × height/width`, `png.py:137-162`: a
  200×4000 view at 460 km spans ±9,200 km), so the renderer draws the
  background for any pixel outside the boxes, and for any pixel whose LCC
  inverse is undefined or falls beyond ±90° latitude.
- **Reader:** `internal/basemap/gen` reads SHP/DBF with a pure-Go reader (the
  builder picks a maintained, permissively licensed one or writes the ~150-line
  reader; recorded) and writes compact files under `internal/basemap/data/`,
  **committed** and embedded with `//go:embed`. The generator is not run in CI
  or the image build; data changes are reviewed diffs.
- Lines are densified at render time (0.05° steps) so long lon/lat segments
  curve correctly.
- Startup decodes the embedded data once; the readiness `basemap_data` check
  reports it. The committed size is **3,802,820 bytes** across the 10 `.rbml` layer
  files, recorded here and in `internal/basemap/data/README` (D14; Task 18
  report), far under the 50 MB line above which the builder would simplify
  (Douglas-Peucker at ≤ 1 output pixel at the smallest `range_km`, 50 km).

### 6.8 GeoJSON renderer (`internal/render/geojson`)

The output contract of `renderers/geojson.py`: a FeatureCollection, one feature
per band, levels from `GEOJSON_DBZ_LEVELS` (default `20:80:5`, parsed as
`config.py:204-221` does, stop exclusive, so the top band is 70–75),
MultiPolygon geometry with holes, the same feature properties Python emits
(geojsoncontour 0.5.1's set plus `dbz_min`/`dbz_max`; the golden GeoJSON from
§11 is the reference for names and value formats), `fill` from the NWSRef
table at the **band midpoint** (as matplotlib colours a filled band),
coordinates to 5 decimal places, RFC 7946 winding (exterior counter-clockwise,
holes clockwise), the embedded `metadata` member (a strict subset of the header,
service design §3.1), the empty-collection contract when nothing passes the
floor, `GEOJSON_DECIMATE`, and `bbox` as Python computes it for GeoJSON: the
extent of finite gates **after** the clutter mask (`geojson.py:55-67`).

**Isobands: our own marching squares** (owner: experiment 3 skipped;
`skysparq/grid-to-isobands` is a design study only, read for approach, no code
copied). Contour in polar index space (rays × gates), then map vertices to
lon/lat through §6.5.

- **Band membership** follows matplotlib's `contourf`: `lower < v ≤ upper`,
  with the lowest band closed at both ends (`lower ≤ v ≤ upper`)
  (`contour.py`, v3.9.2: "z1 < Z <= z2 except for the lowest interval").
  Values at or above the top level fall in no band (`extend="neither"`).
- **Azimuth seam:** the first and last rays are joined only when the sweep spans
  360° (the same `_check_for_360` rule as §6.6). A partial sweep's sector edges
  are open.
- **Invalid gates and the floor-kept rule** (owner ruling 2026-11-30,
  "option 2"; D1). Isobands mask NaN and excluded gates the way contourpy does
  with `corner_mask=True`: a cell with exactly one invalid corner still gives the
  triangle of its other three corners, with no Delaunay bridging across holes.
  Every finite value takes part, including values below the first level. A gate
  excluded **only** by the dBZ floor (finite REF below the floor, not excluded
  by RHO or despeckle) is put back with its real REF, so a band's 20 dBZ edge is
  interpolated rather than cut at the gate. The pipeline passes the floors the
  mask was built with to the renderer as `RenderOptions.Floors` (`scan.MaskFloors`,
  set inside `renderWork`, never client-settable; nil turns the rule off). The
  rule is also off when the GeoJSON floor in effect is above the first band
  level (for example `min_dbz=25` with levels from 20), so sub-floor gates cannot
  revive a dropped band (ledger Task 22 rulings). The oracle is contourpy
  `contourf(corner_mask=True)` (`tools/reference/contourpy_bands.py`,
  `testdata/reference/*/contourpy_bands*.json`).
- Rings are assembled into polygons; holes go to the smallest containing shell;
  islands inside holes become their own polygons.

Acceptance (experiment 3's condition, as ruled; D2): on the fixtures the
contourpy oracle covers (`l2-storm`, `l2-progress` and `tlx-n0b`), Go matches
it per band in index space within 0.1%; against Python's band areas (golden areas, §11,
regenerated with orientation-correct holes) each band of at least 25 dBZ and at
least 100 km² is held to a tolerance table at the measured gap plus 0.5
percentage points, citing the owner's option-2 ruling. The largest gap is
−5.82% (`l2-progress`, 40 dBZ band; the table's largest tolerance is 6.4 points, a ceiling of measured gap plus
0.5 points, not a measured gap),
above the original 1% criterion, accepted because the owner chose non-bridging
semantics. The 20–25 band and smaller bands are exempt and their areas are
logged. Every ring is closed, valid, without self-intersection, with RFC 7946
winding; output size reported.

**How area is measured** (gate pass 2 S7): the Earth-model change (decision 9)
alone moves gates up to ~0.3% in radius, ~0.6% in area. So each side's band
polygons are projected into a **radar-centred azimuthal-equidistant plane
using that side's own Earth model** (Python: Py-ART's sphere, R = 6,370,997 m;
Go: WGS84), which recovers ground range like for like, and areas are compared
there in km². The reference script computes Python's areas this way; a Go test
computes Go's.

### 6.9 Triggers (owner: both, as a seam)

- **On-demand** (`internal/server`): the HTTP route calls `pipeline.Serve` in
  on-demand mode.
- **Pre-render** (`internal/prewarm`): runs when `PREWARM_TARGETS` is
  non-empty, as a goroutine with a context-driven shutdown path.

**Targets** (gate S12). `PREWARM_TARGETS` is a comma-separated list of
`SITE:source:format`, e.g. `KATX:l2:png,TLX:l3:geojson` (DRAS: L2 PNG;
Stormglass: L3 GeoJSON, service design §1.1). Each target uses the source's
default product and default options. Sites are normalised (`ATX` and `KATX` are
one site) and duplicates removed; an unknown site, source or format is a
startup error. Default: empty (no poller).

**The cycle.** Every `PREWARM_INTERVAL_SECONDS` (default 30), the poller walks
its targets **one at a time**. For each target:

1. discover privately (not through the shared discovery cache; a stale
   fallback is remembered privately for 10 minutes, so a radar down for
   maintenance does not repeat the ~1,000-LIST search every cycle). An empty
   discovery (`no_scan`) confirms nothing, and nothing happens this cycle
   (D20; plan Task 27: `Record` only for a non-nil scan). A target is
   **confirmed** (its confirmation time set to now) only when its scan is
   **unchanged** (step 2 says skip) or the new scan has just been **published**
   (step 5). A changed scan that is not rendered this cycle (`skipped_busy`,
   `in_flight`, a render error) does **not** confirm, so the old published entry
   lapses after the staleness bound and on-demand discovers the new scan
   normally. Confirming right after discovery would freeze the old published
   scan for as long as the pre-render kept losing (anti-goal 2; fixed in the
   Phase 4 wave);
2. decide whether to render: yes if the scan identity changed; yes if
   `complete` flipped to true; yes if the locator grew **and the last rendered
   selected sweep covered less than 360°** (the `_check_for_360` rule of
   §6.6), so a partial first sweep is refreshed every cycle while it fills
   (gate pass 2 S4); yes if the locator grew and at least
   `PREWARM_MIN_RERENDER_SECONDS` (default 120) have passed since this target's
   last render **start**. Otherwise skip (`outcome="unchanged"`). When step 3
   finds the key already cached the poller starts no render, so that target's
   last render start is **kept**, not reset to now (D21);
3. if the key is already cached, go to step 5; if an on-demand render for it is
   in flight, do nothing this cycle (`outcome="in_flight"`; the poller never
   joins a flight) — next cycle finds it cached and publishes;
4. render through the pipeline's render path in **pre-render mode** (§6.11):
   it starts only when the queue is completely idle; otherwise
   `outcome="skipped_busy"` and the target is retried next cycle;
5. on success (the key is in the cache), **publish**: replace the target's
   published `Ref` and confirm the target (`outcome="published"`, D18).

Once admitted, a pre-render runs under the service root context with the same
deadline as an on-demand flight (`RENDER_QUEUE_TIMEOUT` + 60 s), not under the
poller's context: stopping the poller at shutdown (§7) therefore lets an
admitted pre-render keep running like an on-demand flight, and only admission
is bounded by the poller (D22). It finishes and caches only if it completes
before the servers' `Shutdown` returns; the root context is cancelled then,
which ends it (§7).

If a cycle takes longer than the interval, the next cycle starts when it ends
(no overlap, no catch-up burst).

**Publish semantics** (owner decision 11, made safe by gate B4):

- Published entries are keyed per target (site, source, product, format). An
  on-demand request whose **resolved options equal the defaults** (the same
  values the cache key uses, not which query keys were present) uses the
  published `ScanRef` instead of discovering, and so keys to a rendered scan:
  a cache hit.
- **Staleness bound:** a published entry whose target was last **confirmed**
  (step 1) more than `PREWARM_MIN_RERENDER_SECONDS + 2 × PREWARM_INTERVAL_SECONDS`
  plus `PREWARM_INTERVAL_SECONDS` per additional target ago (default, one
  target: 180 s; the default bound quoted in goal 3, 300 s, covers five
  targets) is ignored, and on-demand discovers normally through the shared TTL
  cache. A stalled or starved poller can therefore delay a watched site by at
  most that bound, never freeze it; a healthy poller confirms every cycle, so
  the entry does not lapse routinely.
- Requests with non-default options, and requests for targets with no
  published entry yet, use the shared TTL discovery cache as usual; the poller
  never writes that cache, and on-demand never writes published entries.
- Empty discovery (no scan), an error, a declined or failed render of a
  changed scan: nothing is published and the target is not confirmed; the
  previous entry stays only until the staleness bound;
  `radar_prewarm_total{outcome="no_scan"|"skipped_busy"|"in_flight"|"error"}`.
- Each target publishes on its own, so a GeoJSON failure (for example a payload
  over `MAX_PAYLOAD_BYTES`) never blocks the PNG target.
- `radar_prewarm_published_age_seconds{site,source,format}` exports the age.

**No starvation** (gate B3): pre-render renders one item at a time, and only
when no on-demand render is admitted, so it holds at most one worker. An
on-demand request arriving during a pre-render has `RENDER_WORKERS − 1` free
workers; with `RENDER_WORKERS=1` it waits at most one render (~2–3 s), well
inside `RENDER_QUEUE_TIMEOUT`.

**Cache churn:** a GeoJSON payload can be 4–12 MB (fixtures README). With the
re-render rule above, a watched GeoJSON target replaces its entry at most once
per new volume plus once per `PREWARM_MIN_RERENDER_SECONDS`; the builder records
the measured cache turnover with two targets in the perf report.

### 6.10 Payload cache (`internal/cache`)

Port `cache.py`: stdlib (`container/list` + map + mutex), bounded by total bytes
(`CACHE_MAX_BYTES`) and entries (`CACHE_MAX_ENTRIES`); an entry larger than the
byte budget is not cached and does not disturb an existing entry under the same
key.

### 6.11 Render queue (`internal/queue`) (owner decision 7)

`golang.org/x/sync/semaphore`:

- **On-demand mode:** an `admitted` counter capped at `RENDER_WORKERS +
  RENDER_QUEUE_DEPTH`, checked and incremented under the queue's mutex; at the
  cap → `queue_full` with `Retry-After: 2`, immediately. Then a worker semaphore
  of `RENDER_WORKERS`, acquired with a context bounded by
  `RENDER_QUEUE_TIMEOUT` → `queue_full` on timeout.
- **Pre-render mode** (`AdmitIdle`): under the same mutex, it is refused when
  `admitted != 0` (`skipped_busy`); otherwise it increments `admitted` and
  `TryAcquire(1)`s the worker semaphore (undoing the count if that fails). Both
  modes decide on the one counter, so an on-demand `Admit` is never rejected
  merely because an idle admission is being decided; an earlier design that took
  the whole capacity semaphore for the test could reject an on-demand request
  as `queue_full` while the queue was idle (ledger Task 17 PRIORITY). A release
  frees the worker before it decrements `admitted`, so a zero count implies free
  workers. The pre-render's admission counts toward readiness saturation like
  any other. With `RENDER_WORKERS=1` and `RENDER_QUEUE_TIMEOUT` < 5 s, startup
  logs a warning: an on-demand request may then time out behind one pre-render.
- `saturated_since` / `unsaturated_since` monotonic marks are maintained on
  admit and release, for readiness (as `renderqueue.py`).
- Requests are independent; `errgroup` is used only for fan-out inside one
  piece of work (slot LISTs, chunk downloads, LDM record decompression).
- A render's context is the flight's shared context (§6.1): when every waiter
  has gone, it is cancelled and the worker is freed at the next `ctx.Err()`
  check (Python could not stop an abandoned render).

### 6.12 S3 client (`internal/s3`) (gate S8)

Anonymous `GET` only, two operations: `ListObjectsV2` (XML; `prefix`,
`delimiter`, `continuation-token`) and `GetObject`.

- Endpoint: `https://{bucket}.s3.{AWS_REGION}.amazonaws.com`, with an
  injectable base URL (tests use `httptest`; Python used moto).
- Transport: TLS 1.3 minimum (both buckets negotiate it), go-standards §15.1
  timeouts, but `MaxConnsPerHost` and `MaxIdleConnsPerHost` of 64 (gate pass 2
  M3: 32 LISTs per round plus chunk downloads; §15.1's 25/10 would queue them
  and redo TLS handshakes; Python used 64, `level2.py:58-73`), HTTP/1.1 only.
  Chunk downloads run at most 32 at a time (constant). Wrapped in
  `internal/httpretry` with an S3 attempt table: retry
  500, 502, 503 (including `SlowDown`), 504 and connection errors, up to 3
  attempts with backoff; never retry 4xx.
- Errors: the S3 XML error body is parsed for its code and logged; callers see
  only `internal` with "object listing failed" / "object download failed", never
  the bucket, key or region (as `level2.py:176-183`).

## 7. Health, readiness and lifecycle

- `GET /health` and `GET /ready` on the main port, **paths unchanged** (owner
  decision 4; a recorded deviation from go-standards §14.2).
- `/ready` keeps the service design §7.2 document shape and the `READY_*`
  semantics. Checks: `sites_table` (static), `basemap_data` (static), `s3_l2` /
  `s3_l3` (network, required per `READY_REQUIRE_SOURCES`), `smoke_decode_l2` and
  `smoke_render` (startup, using the embedded smoke fixtures), `render_queue`
  (saturation, per `READY_FAIL_ON_QUEUE_FULL` and
  `READY_QUEUE_SATURATED_SECONDS`), `bootstrap`. Python-only checks
  (`pyart_import`, `mpl_configdir`, `cartopy_cache`) are dropped. The poller's
  state does not affect readiness (the staleness bound handles it).
- **HTTP server timeouts** (gate S9; `srvtimeout` requires all four): API server
  `ReadHeaderTimeout` 5 s, `ReadTimeout` 10 s, `WriteTimeout` 55 s (covers up
  to 10 s queue wait, discovery and render, and a 12 MB body, and stays under
  `radarclient`'s 60 s per-attempt default, `client.go:34`), `IdleTimeout`
  120 s. Admin server: 5 s / 10 s / 10 s / 120 s. Handlers answer by
  `WriteTimeout − 5 s` (§6.1), so a slow request gets the envelope, not a reset.
  Startup refuses `RENDER_QUEUE_TIMEOUT` above 40 s (gate pass 2 S6), so queue
  wait always fits inside the handler deadline.
- **Shutdown** per go-standards §13.1 (Python had none): on SIGTERM, mark not
  ready; wait `SHUTDOWN_DRAIN_SECONDS` (default 5) so endpoints are withdrawn;
  stop the poller; stop accepting; let in-flight renders finish until
  `SHUTDOWN_TIMEOUT_SECONDS` (default 20); once both servers' `Shutdown`
  returns, cancel the service root context, which ends any flight or
  pre-render still running; exit. 5 + 20 stays under the default 30 s grace
  period.
- **Deployment requirement (security audit, 2026-11-30):** the API is
  unauthenticated and its render capacity is shared, so the ingress or gateway
  in front of `/v1/scan` must enforce per-client request-rate and
  concurrent-connection limits; the service itself has no client identity to
  limit on (owner-facing ruling in the ledger).
- **Memory:** `GOMEMLIMIT` is set from the container limit (go-standards §9.3).
  The process reads its own cgroup limit (`memory.max`) at startup and calls
  `debug.SetMemoryLimit` at **85%** of it unless `GOMEMLIMIT` is already set, so
  the environment still overrides; the Dockerfile cannot know the limit (D4;
  ledger ruling). The startup log keeps `main.py`'s
  footprint arithmetic with a Go per-render figure the builder measures
  (§11 item 5) and records.
- **Container healthcheck:** distroless has no shell or curl, so the image's
  `HEALTHCHECK` runs `radar healthcheck` (a subcommand that GETs `/health` on
  `PORT` and exits 0 or 1). `radar version` and the version injected at build
  time follow go-standards §9.2.

## 8. Observability

- `log/slog` JSON to stdout, `LOG_LEVEL`.
- One access line per `/v1/scan` request at `INFO` (`WARN` on a service
  failure or 5xx), probes at `DEBUG`: added after the port, which had dropped
  uvicorn's access log (#32; `2026-12-03-scan-access-log-design.md`).
- OpenTelemetry metrics with the Prometheus exporter (pinned; pre-1.0), served
  at `/metrics` on the **admin port** `ADMIN_PORT` (default 9090), per
  go-standards §14.2 (owner decision 4).
- **Names:** Python's instruments (`metrics.py`) keep their names and labels
  (`radar_requests_total{source,format,outcome}`, the render duration
  histogram, `radar_dependency_up` and the other dependency and queue gauges).
  Python treats the exported names as intent, not contract, because the
  exporter rewrites them (`metrics.py:97-98`). So a test compares the Go
  exposition's metric names (with `_total` and unit suffixes, `otel_scope_*`
  and `target_info`) against an exposition captured from the Python service by
  the §11 item 2 script, and lists every difference as an intended addition or
  a failure.
- **New** (not in Python): `radar_cache_bytes`, `radar_cache_entries`,
  `radar_prewarm_total{site,source,format,outcome}`,
  `radar_prewarm_published_age_seconds{site,source,format}`,
  `radar_discovery_duration_seconds{source}`,
  `radar_discovery_fallback_total{source,reason}` (`reason` is `rotation` or
  `stale`, as §6.2 step 4 shows; D18, ledger Task 23 ruling),
  `radar_labels_dropped_total`. `radar_prewarm_total`'s `outcome` is one of
  `published`, `unchanged`, `in_flight`, `skipped_busy`, `no_scan`, `error` (§6.9).

## 9. Decisions and the standards

| # | Decision (owner, 2026-11-29) | Standard | Note |
|---|---|---|---|
| 1 | Target the caller's whole wait | — | §1 |
| 2 | On-demand and pre-render triggers over one pipeline | Patchbay | §6.9 |
| 3 | Gates at true size | — | §6.7 |
| 4 | Keep `/health`, `/ready`; `/metrics` on an admin port | §14.2 says `/healthz`, `/readyz` | **The one recorded deviation.** Upstream Kubernetes deprecated `/healthz` for its API server in v1.16 in favour of `/livez`/`/readyz`; the owner kept the design's names |
| 5 | Huma v2 + `humago`, OpenAPI 3.1 spec **served** | §10 | `/openapi.json` and Huma's docs page (Scalar, §10) become public, which service design §3 and `app.py:57-67` excluded. Overrides keep the error contract: no `$schema` field in error bodies; validation failures → 400 `unsupported` (not 422); router 404/405 → the envelope with `unsupported`. Each override has a test. The Huma probe in the research report was a spike; these behaviours are re-verified by the tests |
| 6 | Viper (§10 pattern) + a set-but-blank guard | §10 | Parsing parity with Python, §10 |
| 7 | Semaphore admission; `errgroup` for in-request fan-out | §13 | §6.11 |
| 8 | Radar above lake fills, lines on top | — | §6.7 |
| 9 | WGS84 for both formats | — | §6.5 |
| 10 | Level III 153 bins 250 m per ICD | — | §6.4 (94 is 1 km per the same table) |
| 11 | Pre-render publishes discovery for watched targets; render single-flight | — | §6.1, §6.9, with the staleness bound |
| 12 | Keep the viewer: HTTP-only smoke leg; `History(n)` + `cmd/radar-frames` for animation | — | §6.2, §11 |
| 13 | Latency: no-regression gates; the 3 s / 2.5 s / 3 s targets are reported only | — | §2, §11 |
| 14 | Drop the N0B→N0Q fallback; keep explicit N0Q | — | §6.4 |
| — | Golden PNGs are Go's own output, signed off by the owner at the final review | — | designer's call, §6.7 |

Also: S3 through stdlib `net/http` (§6.12), no AWS SDK; projection in pure Go,
no cgo or PROJ; Cobra for `cmd/radar-frames` (§10 CLI); version injection per
§9.2.

## 10. Configuration

Every env var of `config.py` and `style.py` keeps its name, default and
**exact** validation: the Python files are the spec.

**Loading** (as built; D3): `cmd/radar` reads the known keys with `os.LookupEnv`
and merges them into viper
(`viper.NewWithOptions(viper.ExperimentalBindStruct())`, go-standards §10),
which unmarshals every variable into an all-`string` struct, so viper never
sees a number or a boolean and mapstructure's weak typing never applies (gate
S7: it would accept `015`, `0x10`, `t` and `f` and reject `yes`/`no`). The raw
strings go to `internal/config.FromValues`, which runs (1) the blank guard (a
value that is empty **after trimming whitespace**, as `raw.strip()`, is a
startup error naming the variable) and (2) the Python-identical typed parsers
below, then the validation pass. There are no decode hooks: viper and `reflect`
live only under `cmd/` (depguard), and the parsers are plain functions that a
table test exercises directly (plan-gate pass 2 B1 disposition; plan Task 5).
`radar healthcheck` reads `PORT` through the same loader (a value the service
accepted, such as `" 8080"`, is one the probe accepts):

| Python | Go parser |
|---|---|
| `int_env` | trim; base-10 only (`015` → 15, `0x10` → error, as Python `int()` rejects it; `+5` and `_` follow Python `int()`'s rules); minimum checked |
| `float_env` | trim; reject `nan`, `inf`, `-inf` in any case (`config.py:172-175`); minimum checked |
| `bool_env` | trim, case-insensitive: true for `1 true yes on`, false for `0 false no off`, anything else an error (`config.py:185-201`) |
| `_levels_env` | `start:stop:step` (`config.py:204-221`) |
| `_sources_env` | as `config.py:224-240` |

A table test covers every edge case listed, against the Python behaviour.
Gate pass 2 M5 adds: `float_env` also rejects hex floats (`0x1p4`: Go
`ParseFloat` accepts it, Python `float()` raises); `int_env` accepts non-ASCII
decimal digits as Python `int()` does (`"١٥"` → 15), implemented by mapping
Unicode decimal digits (`unicode.IsDigit`) before `strconv.ParseInt(…, 10)`.
A **validation pass after parsing** checks
every minimum and range (including `PORT ≤ 65535` and the `RANGE_LIMIT_KM` /
`GEOJSON_MIN_DBZ` bounds) and names the env var in every error. The computed
defaults stay computed, after decoding: `RENDER_WORKERS = min(4, CPU quota)`,
`RENDER_QUEUE_DEPTH = 2 × workers` (`config.py:314-315`). `LOG_LEVEL` maps
`DEBUG/INFO/WARNING/ERROR/CRITICAL` to slog `Debug/Info/Warn/Error` and
`CRITICAL` to `slog.LevelError + 4`.

**New variables:** `PORT` (8080, unchanged), `ADMIN_PORT` (9090),
`PREWARM_TARGETS` (empty), `PREWARM_INTERVAL_SECONDS` (30),
`PREWARM_MIN_RERENDER_SECONDS` (120), `SHUTDOWN_DRAIN_SECONDS` (5),
`SHUTDOWN_TIMEOUT_SECONDS` (20). Constants, not settings: discovery LIST and
chunk-download concurrency (32), decode concurrency (`GOMAXPROCS`), the
freshness guard (20 min) and its cache time (10 min).

## 11. Testing and the cut-over

1. **Fixtures are copied first, moved at cut-over** (gate S4; D9). The first
   task **copies** `service/tests/fixtures/KATX_test.ar2v.gz` and
   `metadata_envelope.json` to `testdata/`, and `smoke_l2.bin` and
   `smoke_l3.nids` under the Go package that embeds them (`//go:embed` cannot
   reach `../`; the smoke files therefore exist twice, in `testdata/fixtures/`
   and `internal/readiness/smokedata/`), with `PROVENANCE.md`. No task edits
   `service/`, so the Python tests keep their paths and stay green;
   `TestFixtureCopiesMatchPython` asserts the copies match byte for byte, and
   the originals go with `service/` at cut-over (ledger: "no task edits
   `service/`" ruling; Task 8 fixture-copy ruling).
2. **References from Python, generated once, committed** before `service/` is
   removed, by `tools/reference/` scripts kept for provenance, run with
   `uv run --frozen --with pyproj==3.7.1` from `service/` (the locked
   environment plus a pyproj override; every geometric script asserts
   `pyproj.__version__ == "3.7.1"` and exits otherwise). The rehydrated spikes
   (§3) show working versions of several of these:
   - **new fixtures** (gate S5): one stormy, complete L2 volume and one
     in-progress L2 volume captured from the live bucket (any site with
     widespread echoes that day), and one 2022 N0Q file; provenance recorded;
   - golden decoded fields (§6.3, §6.4), clutter masks (§6.6), GeoJSON band
     areas and one golden GeoJSON per fixture (§6.8), the NWSRef table
     (§6.7.1), the gate-placement reference (§6.5), the Python `/metrics`
     exposition (§8), and Python reference PNGs for the owner's sign-off (§6.7);
   - the all-sites Level II listing for §6.2 acceptance.
3. **TDD** per go-standards; `task ci` green on every task (`bin/custom-gcl`,
   race tests, govulncheck, tidy). `GO_PKGS` in `.taskfiles/go.yml` gains
   `./cmd/...`.
4. **Contract and smoke tests.** `radarclient`'s tests and the metadata
   envelope contract run against the Go server (in-process `httptest`).
   `task smoke` builds the Go image for the host architecture (the
   `--platform linux/amd64` flag goes away), runs eight wire-level checks
   (paths unchanged; `/metrics` probed on the admin port; D24, plan Task 30), the
   Go client leg and the viewer leg, then the owner's routine: look at `/tmp/smoke.png` and the viewer
   screenshot. The viewer leg runs `cmd/radar-frames --from <base-url>` to fetch
   frames over HTTP (no Python); `task viewer` runs `cmd/radar-frames` with
   `History(n)` against live S3. Both write the frame files
   `tools/viewer/index.html` reads today.
5. **Performance** (§2 goal 2; gate S14):
   - `task perf` measures cache-miss time per stage (discovery live; download,
     decode and render on the recorded objects below) and prints it with the
     architecture against the reported targets, for all four
     source × format pairs.
   - **Cut-over gate:** `tools/reference/perf_python.py` and `task perf` measure
     the **same pinned scans** (one L2 and one L3 `ScanRef`, objects downloaded
     once into `testdata/perf/`) so both sides decode and render identical
     bytes; discovery is measured live, the two implementations interleaved,
     in 5 rounds of 5 runs per side (25 runs each, D23; plan Task 31), same pod,
     same hour. Python runs from its locked environment
     via `uv` (on arm64, `uv sync` builds arm-pyart from the sdist; the cached
     wheel is reused). Compared with `benchstat`; the rule in §2 goal 2.
   - **Go benchmarks** (`testing.B`) for L2 decode, L3 decode, clutter mask, PNG
     render, GeoJSON render and discovery (on recorded listings), with a
     committed baseline per architecture (`testdata/perf/baseline-<arch>.txt`,
     `-count=10`). `task perf:check` reruns them and fails on a significant
     slowdown above 10% against the baseline of the same architecture, and says
     so when none exists. Not part of `task ci` (timing on shared runners is
     noise); run before every merge that touches those packages. The Go
     per-render memory figure (§7) is measured here.
   - **Result of the cut-over gate (Task 31, ledger ruling, 2026-11-30): it
     FAILS on Level II download only.** Go is +37.2% (`l2-png`) and +55.8%
     (`l2-geojson`) slower than Python on the download stage (p=0.000, n=25);
     the other 14 stage rows are significantly faster in Go (−23% to −96%,
     geomean −72%), and a Level II PNG cache miss goes from about 17.6 s to about
     1.8 s. The root cause is burst-start packet loss (retransmission stalls on
     the slowest GET), not the client; a 64-way download (Python's
     `list_workers=64`) is a candidate fix, adopted only if measured. The gate is
     recorded, not tuned: **cut-over needs a fix or an owner waiver**
     (`task-31-report.md`, "Fix round 2").
6. **Image:** multi-stage, `golang` builder (`FROM --platform=$BUILDPLATFORM`,
   cross-compiling with `GOOS=$TARGETOS GOARCH=$TARGETARCH`, so a two-platform
   build never emulates the toolchain) → `gcr.io/distroless/static-debian13:nonroot`
   (uid 65532), linux/amd64 and linux/arm64, `CGO_ENABLED=0`, `NOTICE` and
   `THIRD_PARTY_LICENSES` copied in (the latter is `task licenses`: every linked
   module's licence files, sorted with `LC_ALL=C`, plus Go's own `LICENSE`; D27).
   `task build` builds the host architecture and `task build:multiarch` both
   (docker: a buildx builder; podman: `--manifest`); both pass
   `COMMIT` and `DATE` (`git rev-parse HEAD` and a UTC
   timestamp) as build args, which set `main.commit` and `main.date` next to
   `main.version` (D11, D12). The Dockerfile is **Go-only on this branch**: `main`
   still builds the Python image until cut-over (D10; ledger: "Dockerfile
   replaced wholesale in Task 30"). The multi-arch build is not run in the
   build pod; `golang:1.26`'s `GOTOOLCHAIN=local` needs a builder at or above
   go.mod's 1.26.10 line.
7. **Cut-over:** the last task deletes `service/`, the Python legs of the
   taskfile, `uv.lock`, the Python Dockerfile stages, and `tools/viewer/frames.py`,
   and updates `.claude/CLAUDE.md` and `docs/running-the-container.md`. It runs
   only after the §2 cut-over gate passed and the owner signed off on the golden
   images (§6.7). `tools/reference/` stays, documented as needing the Python
   service at the commit before deletion.

## 12. Risks and open questions

- **Despeckle parity**: the rules are now read from Py-ART's source (§6.6); the
  golden masks on the stormy fixture decide.
- **Isoband area parity at 1%**: it missed, by up to −5.8% on `l2-progress`; the
  owner ruled option 2 (§6.8, D1, D2).
- **Level II download speed**: the cut-over perf gate fails there (§11 item 5);
  the owner decides between a fix and a waiver.
- **Shared module**: `radarclient` consumers need Go ≥ 1.26.10 because the
  service shares the root `go.mod` (§5); a separate service module is the later
  option.
- **Level II search assumptions**: the rotated-sequence model rests on one
  day's listings. The rotation check (§6.2 step 4) catches a second run that a
  sample lands in; the freshness guard (step 6) catches a newer run hidden
  between samples once its newest chunk is 20 minutes old. **Remaining blind
  spot:** for up to 20 minutes after an RDA counter reset that restarts
  mid-ring away from slot 1, discovery can return the volume from before the
  reset. Whether the counter resets in place at all is unverified.
- **Level II budget for the reported 3 s target**: 1.83 s of bzip2 alone before
  parallel and early-stop decoding (§6.3). Only the no-regression gates are
  enforced.
- **Basemap size**: 3,802,820 bytes as generated (§6.7.2); no longer a risk.
- **Huma overrides**: three behaviours must stay overridden across Huma
  upgrades; tests pin them.
- **Consumer options**: whether DRAS sends `view=metro` or a non-default size
  is unverified; a target's default options miss such requests (they still
  render on demand).
- **Experiment evidence**: the spike artefacts are lost (§3); the claims rest on
  the report's text until the rewritten tests reproduce them.

## 13. Left to the builder

Internal type names; file splits inside packages; the per-pixel golden-image
tolerance (recorded); the shapefile reader (recorded); the Douglas-Peucker
tolerance if needed (recorded); Huma operation IDs and spec descriptions; which
day and site supply the stormy fixture (recorded in provenance).

## 14. Design-gate pass 1: disposition

| Finding | Where addressed |
|---|---|
| B1 search can return an old volume | §6.2 rewritten: 1–999 ring, k-ary search, rotation check with a live fallback, all-163-site and synthetic fixtures |
| B2 single-flight shares cancellation | §6.1: `WithoutCancel` + own deadline, `DoChan`, waiter count, admission inside the flight; poller never joins |
| B3 pre-render starvation | §6.9, §6.11: one at a time, only when the queue is idle; re-render rule; overrun rule; goal 3 restated |
| B4 publish without staleness bound | §6.9: staleness bound, per-target publish, writer rules, empty/error rules, age metric |
| S1 N0Q | §6.4: 1 km bins; fallback dropped (owner) |
| S2 band rule reversed | §6.8 |
| S3 root package lookup | §5: `radar.Lookup` added, flagged as a public-API addition |
| S4 fixtures deleted with `service/` | §11 item 1 |
| S5 fixtures lack echoes | §11 item 2 |
| S6 basemap clip narrower than the contract | §6.7.2: fixed coverage boxes, documented behaviour outside |
| S7 viper parsing differs | §10: blank = whitespace-only; Python-identical parsers as decode hooks; table test |
| S8 S3 retries and errors | §6.12 |
| S9 server timeouts | §7 |
| S10 font face race | §6.7 |
| S11 partial sweeps | §6.3, §6.6, §6.7, §6.8 |
| S12 prewarm targets cannot express consumers; churn | §6.9: `PREWARM_TARGETS`; re-render rule; churn measured |
| S13 lost evidence | §3, §6.5, §6.7, §11 item 2 |
| S14 perf gate not reproducible | §11 item 5: pinned scans, interleaved, `benchstat` |
| S15 no L3 GeoJSON target | §2 goal 2 |
| S16 metric names | §8: new metrics declared; exposition comparison test |
| M1 levels syntax | §6.8 |
| M2 250 m wording | §6.4 |
| M3 range-scale factor | §6.4 (confirmed, cited) |
| M4 goal 4 vs decision 10 | §2 goal 4 |
| M5 bbox per format | §6.7, §6.8 |
| M6 band fill colour | §6.8 |
| M7 version in footer | §6.7 |
| M8 `RENDER_DECONFLICT_LABELS` | §6.7 |
| M9 healthcheck, version, Cobra | §7, §9 |
| M10 `GO_PKGS` | §11 item 3 |
| M11 drain delay, GOMEMLIMIT | §7 |
| M12 Natural Earth pinning | §6.7.2 |
| M13 freetype licence | §6.7 |
| M14 validation order | §6.1 |
| M15 product validation, no-scan caching | §6.1 |
| M16 site dedup | §6.9 |
| M17 replicas | §2 non-goals |
| M18 constants, admin package | §5, §10 |
| M19 consumer-side interfaces | §5 |
| M20 cancellation wording, `ctx.Err()` checks | §6.1, §6.11 |
| M21 viewer replacement | §11 item 4 |
| M22 smoke architecture | §11 item 4 |

## 15. Design-gate pass 2: disposition

| Finding | Where addressed |
|---|---|
| B1 rotation check inverted and blind | §6.2 steps 3–4 (exactly one descent, at `s_i → s_{i+1}`; first slot always sampled; empty slots dropped; last tie wins), step 6 (freshness guard with a 10-minute cache), acceptance (b) rewritten, §12 remaining blind spot |
| S1 join after cancel | §6.1 waiter protocol under one mutex, with `Forget`; `-race` test |
| S2 abandoned renders break retries | §6.1: cancel only before a worker is held |
| S3 published entry lapses routinely | §6.9: confirmation time refreshes every cycle; bound `MIN_RERENDER + 2 × INTERVAL` + per-target allowance; "last render" = render start; goal 3 restated |
| S4 partial first sweep held 2 minutes | §6.9 step 2: no throttle while the last rendered sweep was under 360° |
| S5 header-only predecessor | §6.2 step 5 walks back until usable; fixture added |
| S6 deadlines not derived | §6.1 handler deadline `WriteTimeout − 5 s` with envelope; §7 refuses `RENDER_QUEUE_TIMEOUT` > 40 s |
| S7 area check confounded | §6.8 "How area is measured" |
| M1 lexical prefixes | §6.2 step 1 |
| M2 semaphore has no in-use count | §6.11 pre-render mode mechanics, readiness, warning |
| M3 S3 pool size | §6.12 |
| M4 `History` after fallback | §6.2 |
| M5 parser parity gaps | §10 |
| M6 in-flight vs publish | §6.9 step 3 |
| M7 "default options"; cache re-check | §6.9 publish semantics; §6.1 |
| M8 flights not cancellable at shutdown | §6.1 service root context |
| M9 listing size and format | §6.2 acceptance (a) |
| M10 coverage sentence | §6.7.2 |
| M11 pyproj pin mechanism | §11 item 2 |

## 16. As built: changes since revision 3 (2026-11-30)

The Phase 4 drift check compared this document with the branch. Each item below
is a place where the design now says what the code does; the reason is the
ledger ruling (`.superpowers/sdd/2026-11-29-radar-go-service-implementation/progress.md`)
or the plan task cited. Items the code was changed to match (D5, D11, D12, D15
left as built, D17, D19, D21, D22) are listed with the section that already
described the intended behaviour.

| Drift | Section | What changed, and why |
|---|---|---|
| D1 | §6.8 | corner-mask, every-finite-value and floor-kept rules; owner ruling 2026-11-30, option 2 |
| D2 | §6.8 | acceptance is oracle parity plus a measured-gap tolerance table, not 1%; owner option 2 |
| D3 | §10 | viper unmarshals strings, `FromValues` holds guard and parsers, no decode hooks; plan-gate pass 2 B1, plan Task 5 |
| D4 | §7 | `GOMEMLIMIT` set in code at 85% of the cgroup limit; ledger ruling |
| D5 | §6.1 | handler deadline derived in `cmd/radar` from the write timeout (code fixed) |
| D6 | §5 | `pipeline.Source` is a struct over the `Fetcher` interface; plan Task 24 |
| D7 | §5 | `radar.Site` is exported alongside `Lookup`; plan Task 4 |
| D8 | §5 | `radarclient` lint edits; plan Task 1 step 4 |
| D9 | §11 item 1 | fixtures copied, moved at cut-over; ledger rulings |
| D10 | §11 item 6 | the Dockerfile is Go-only on the branch; ledger ruling |
| D11 | §11 item 6 | `FROM --platform=$BUILDPLATFORM`, `build:multiarch` (code fixed; not run in the pod) |
| D12 | §11 item 6 | commit and date injected (code fixed) |
| D13 | §6.7.2 | sha256 per raw file, not per release zip; plan Task 18 |
| D14 | §6.7.2 | committed size 3,802,820 bytes; Task 18 report |
| D15 | §6.7 | the radar marker's label sits right, as in Python (`furniture.py:177-186`); code left as built |
| D16 | §6.7 | bbox is sampled every 32nd gate; ledger Task 19 ruling |
| D17 | §6.1 | Level II decode checks the context per message (code fixed) |
| D18 | §8, §6.9 | `{source,reason}` fallback label; prewarm outcome `published`; ledger Task 23 ruling, plan Task 27 |
| D19 | §9 | Huma's docs page is Scalar (code fixed) |
| D20 | §6.9 | an empty discovery confirms nothing; a target is confirmed only when unchanged or published |
| D21 | §6.9 | a cached publish keeps the previous render start (code fixed) |
| D22 | §6.9, §7 | an admitted pre-render runs under the root context and may finish during shutdown; the root context is cancelled once the servers' `Shutdown` returns (code fixed) |
| D23 | §11 item 5 | the perf comparison is 5 rounds of 5 runs per side; plan Task 31 |
| D24 | §11 item 4 | the smoke has eight wire checks; plan Task 30 |
| D25 | §5 | `cmd/radar-perf` is the third binary |
| D26 | §6.7.1 | the colour table is generated in Go from `nwsref_hex.json`; ledger Task 15 ruling |
| D27 | §11 item 6 | `THIRD_PARTY_LICENSES` from `task licenses`; plan Task 30 |
| D28 | §6.3 | Level II decode memory budgets and the hostile fixture; plan Task 8 |
| (review) | §6.9, §6.11 | the frozen published scan, the stale-fallback fan-out and the idle-admission rewrite (§6.9 steps 1 and 5, §6.11) came from the final integration review and are fixed in code |
| (review) | §5, §12 | shared root `go.mod` recorded |
| (review) | §11 item 5, §12 | perf gate result recorded |
