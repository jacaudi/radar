# Running the radar container locally

Verified on 2026-09-20 against the live NOAA buckets, image `radar:dev` (1.28 GB).

## 0. Prerequisites

The image targets **linux/amd64**: `arm-pyart==2.2.5` ships a `manylinux_x86_64`
wheel and no `linux/aarch64` one, so an arm64 build falls back to compiling a
67 MB sdist. On Apple Silicon, run the containers under Rosetta rather than
QEMU:

```bash
colima start --vm-type vz --vz-rosetta --cpu 6 --memory 10 --disk 60
```

Memory matters: the service logs its own worst case at startup — 256 MB of
cache plus 250 MB per render worker, ~1.25 GB at the defaults. Size any
container limit above the number it prints.

No AWS credentials are needed. `level2.py` and `level3.py` both use
`signature_version=UNSIGNED` against the public NOAA buckets.

## 1. Build

```bash
docker build --platform linux/amd64 -t radar:dev .
```

Roughly 60 seconds cold. The build context is the **repo root**, not
`service/` — `service/pyproject.toml` force-includes `../sites.json` into the
wheel, so the site table has to be inside the context.

The build warms cartopy's Natural Earth cache and matplotlib's font list, then
re-reads the cartopy cache as two different uids. A cache that is present but
unreadable fails the build here instead of surfacing as a slow first render in
production.

## 2. Run

```bash
docker run -d --name radar-dev --platform linux/amd64 \
  -p 8080:8080 --stop-timeout 60 \
  -e READY_FAIL_ON_QUEUE_FULL=false `# single-replica: no sibling to shed to` \
  radar:dev
```

`--stop-timeout 60` is not decoration. There is no lifespan handler in M1, and
a full queue (12 admitted, 4 workers, 10–16 s each) needs ~48 s to drain —
against Docker's and Kubernetes' 30 s default, SIGKILL can still cut renders
short. The same applies to `terminationGracePeriodSeconds` when this goes to a
cluster.

## 3. Exercise it with curl

**Health** — touches no dependency, answers in milliseconds:

```bash
curl -s http://localhost:8080/health
# {"status":"ok","version":"development","uptime_seconds":3.583}
```

**A Level II PNG.** `-D -` prints the headers, and `X-Radar-Metadata` is the
most informative thing on the response — site, product, scan time, bbox, how
stale the data is, and whether the volume was complete:

```bash
curl -s --max-time 120 -D - -o katx.png \
  "http://localhost:8080/v1/scan/KATX?source=l2&format=png"
open katx.png
```

Expect a ~300 KB `image/png`, 1000×1238, and a header like:

```
content-type: image/png
x-radar-metadata: {"site":"ATX","icao":"KATX","source":"l2","product":"base_reflectivity",
  "format":"png","scan_time":"2026-09-20T23:05:22Z","elevation_deg":0.48,"vcp":35,
  "bbox":[-125.77,44.92,-120.31,51.75],"data_age_seconds":42.6,"complete":false,
  "service_version":"development"}
```

The requested `height` (default 1100) is the map's. Two strips are added under
it: the dBZ colour bar, 50 px, spanning the map frame, and the footer line,
88 px. Both are sized in inches for their text (0.50 in and 0.88 in), so they
scale with `RENDER_DPI` and not with the map. `RENDER_SHOW_COLORBAR=false` and
`RENDER_SHOW_FOOTER=false` each remove one. With the footer off, its line
moves to a 30 px (0.30 in) strip above the map, so the default image becomes
1000×1180.

The footer is one 12 pt line, and on a narrow image it drops fields rather
than run off the edges: first the service version, then the words "base
reflectivity", then the elevation, then the date. The site and the scan time
are printed at every width down to the 200 px minimum.

The image carries the scan time, never an age: it is cached, so an age drawn
into it would be frozen at render time. For how old the data is, read
`data_age_seconds` in the header, which is recomputed on every request.

**Timing:** a PNG took ~40 s here. The 10–16 s figure is native; the rest is
Rosetta translating x86 numpy and matplotlib. Hence `--max-time 120`.

**A Level III GeoJSON** — much cheaper, ~2.5 s:

```bash
curl -s --max-time 60 -D - -o katx.geojson \
  "http://localhost:8080/v1/scan/KATX?source=l3&format=geojson"
jq '.type, (.features | length), .features[0].properties' katx.geojson
```

Expect a ~3 MB `application/geo+json` FeatureCollection, 7 isoband features,
each carrying `dbz_min` / `dbz_max` and simplestyle fill colors.

**Raising the floor per request.** `GEOJSON_MIN_DBZ` (default 20) sets the
deployment's capture floor; `?min_dbz=` overrides it for one request. It is
GeoJSON-only — the PNG's floor is a display cut, not a payload trade — and a
higher floor is the cheapest way to shrink a response:

```bash
curl -s "http://localhost:8080/v1/scan/KSGF?source=l3&format=geojson&min_dbz=35"
#  20 -> 6.1 MB      35 -> 0.2 MB      50 -> 0.04 MB

curl -s "http://localhost:8080/v1/scan/KSGF?format=png&min_dbz=20"
# {"error":"unsupported","detail":"['min_dbz'] is not supported for format 'png'"}
```

Accepted range is -32..95 dBZ, the same bounds `GEOJSON_MIN_DBZ` validates
against. Each floor is cached separately, so switching floors never serves
another caller's payload.

**Site identifiers** are interchangeable and case-insensitive — `ATX`, `KATX`
and `katx` all resolve to the same site.

**Error paths.** Every error body is `{"error": <code>, "detail": <text>}` with
a code from a closed set of six:

```bash
curl -s "http://localhost:8080/v1/scan/ZZZ"
# 400  {"error":"unknown_site","detail":"unknown radar site"}

curl -s "http://localhost:8080/v1/scan/KATX?format=jpeg"
# 400  {"error":"unsupported","detail":"format must be one of ['png', 'geojson']"}

curl -s "http://localhost:8080/v1/scan/KATX?format=geojson&width=1000"
# 400  {"error":"unsupported","detail":"['width'] are not supported for format 'geojson'"}
```

A 404 from an unknown *route* (`/v1/nope`) is a transport status from the
router, not a service error; read the envelope's `error` field, which is always
one of the six.

**Don't fire parallel curls at one site.** There is no render coalescing in M1
— concurrent misses for the same scan each render it independently.

## 4. Confirm it fails fast on bad config

Twelve-factor: a misconfigured service must not start. `Config.from_env()` runs
before `uvicorn.run()`, and nothing wraps the entrypoint to retry or swallow
the exit.

```bash
docker run --rm --platform linux/amd64 -e PORT=notanumber radar:dev; echo "exit=$?"
# ValueError: PORT must be an integer, got 'notanumber'
# exit=1
```

The same holds for a value that is set but blank — the shape a rendered-but-
empty Helm value takes:

```bash
docker run --rm --platform linux/amd64 -e CACHE_MAX_BYTES= radar:dev; echo "exit=$?"
# ValueError: CACHE_MAX_BYTES is set but empty; unset it to use the default
# exit=1
```

## 5. Seeing it on a map

`task viewer` renders consecutive scans onto an OpenStreetMap basemap with
range rings and a frame scrubber — the fastest way to tell whether output is
actually right, as opposed to merely valid:

```bash
task viewer            # 20 scans, animated
task viewer FRAMES=6   # lighter page
```

`task smoke` runs the same viewer headlessly as this project's application
smoke test and asserts that pixels were painted. See `tools/viewer/README.md`.

## 6. Exported metric names

Names below are taken from real `/metrics` output rather than from the
design, because the exporter mangles names (`_resolve_metric_name` → prefix +
`sanitize_full_name`, `map_unit()`, `_populate_counter_family` appending
`_total`), so every `radar_*` name in the design is intent, not contract.

Every series also carries `otel_scope_name="radar"`, `otel_scope_schema_url=""`
and `otel_scope_version=""`, and the exposition opens with a `target_info`
series whose `service_instance_id` is random per process. Both are
`PrometheusMetricReader` defaults (`scope_info_enabled=True`,
`disable_target_info=False`) and both will appear in your dashboards.

| Exported name | Type | Labels beyond `otel_scope_*` |
|---|---|---|
| `target_info` | gauge | `service_instance_id`, `service_name`, `service_version`, `telemetry_sdk_*` |
| `radar_requests_total` | counter | `source`, `format`, `outcome` |
| `radar_render_duration_seconds_bucket` / `_count` / `_sum` | histogram | `source`, `format`, `le` |
| `radar_dependency_up` | gauge | `name`, `kind` |
| `radar_dependency_check_duration_seconds` | gauge | `name` |
| `radar_dependency_last_success_timestamp_seconds` | gauge | `name` |
| `radar_render_queue_depth` | gauge | — |
| `radar_render_queue_capacity` | gauge | — |
| `radar_render_workers_busy` | gauge | — |

**A family appears only once something has recorded on it.** The exporter
emits no series for a synchronous instrument with no observations, so a
process that has served no scan exposes neither `radar_requests_total` nor
`radar_render_duration_seconds`. The `radar_dependency_*` and
`radar_render_*` gauges are observable — they are read at scrape time — so
they appear as soon as the readiness monitor is running. An otherwise idle
service therefore exposes the gauges and `target_info` alone, and that is
healthy, not broken.

`radar_dependency_last_success_timestamp_seconds` only covers latched checks:
`render_queue` and `bootstrap` are never written to the retained map, so it
carries fewer series than `radar_dependency_up`.

`radar_render_duration_seconds` measures **the whole request**, not just the
render: it is recorded around `service.serve()`, so a cache hit lands in the
0.5s bucket beside a 14s cold render. Expect a bimodal distribution and do not
read p99 as render cost.

Both request metrics have edges worth knowing. `radar_render_duration_seconds`
is recorded only on the **success** path, so `queue_full`, `decode_failed` and
`internal` responses contribute nothing to it. And `radar_requests_total` is
incremented inside the handler, after argument validation: a rejected `source`,
`format` or `encoding`, and FastAPI's own 422 responses, never reach it. An
error ratio computed from `radar_requests_total` alone therefore undercounts.

`radar_dependency_up{kind="startup",name="bootstrap"}` exists only while the
monitor is bootstrapping and disappears once every check has latched.
Prometheus marks a vanished series stale on the first scrape that omits it,
so it will not linger — but an alert matching every series would still fire
on it during each restart. Exclude it **by name**, not by kind:

```promql
radar_dependency_up{name!="bootstrap"} == 0
```

Filtering on `kind!="startup"` would also exclude `smoke_render` and
`smoke_decode_l2`, which are
the check most worth alerting on — it is the one that catches an image that
builds, starts green, and fails at first render.

## 7. Probes: `/health`, `/ready`, and `/metrics`

`/health` is **liveness**: it touches no dependency, performs no I/O, and
answers in milliseconds. The image's `HEALTHCHECK` uses it.

`/ready` is **readiness**: `200` when every required check passes, `503`
otherwise, with a body naming each dependency and why it failed.

**Both decode paths are covered, by two checks rather than one.**
`smoke_render` decodes a Level III fixture and renders it in both formats,
exercising cartopy, matplotlib and the PNG writer. `smoke_decode_l2` decodes
a 403 KiB two-chunk Level II fixture, because Level III goes through a
different reader — so `pyart.io.read_nexrad_archive`, the Message-31 parser,
the per-chunk bz2 decompression, sweep selection and VCP extraction run
nowhere else at startup. It decodes only: the render path is already
covered, and a Level II render would add 10–16s natively, ~40s under
emulation, to every boot.

Neither check exercises pyart's compiled `nexrad_interpolate` extension.
`import pyart` dlopens it, so `pyart_import` covers its loading, but
`_fast_interpolate_scan_*` is only called for a volume whose scans have
mixed gate spacing, which this fixture does not have. Covering the call
would need a mixed-spacing fixture, and pyart warns when it interpolates.

`smoke_decode_l2` is `required` only when `READY_REQUIRE_SOURCES` includes
`l2`, the same rule the `s3_l2` bucket check follows: a Level III-only
deployment is not held out of rotation by a Level II path it never uses.

```bash
curl -s http://localhost:8080/ready | jq '.status, (.checks[] | {name, status, detail})'
```

**Do not wire a container healthcheck or a restart policy to `/ready`.** It
reports `not_ready` on sustained queue saturation by design — that is load
shedding, so a Kubernetes readiness probe withdraws the replica and siblings
absorb the traffic. A restart policy would instead kill a merely-busy
container, destroying every in-flight render and making the next pod's
overload worse.

Py-ART and cartopy imports plus the startup smoke render take tens of
seconds, so deployments need a **startup probe** on `/ready` with a generous
failure threshold. The other two are specified rather than left to kubelet
defaults, which would silently break the designed 15-second hysteresis — at
`periodSeconds: 10, failureThreshold: 3` withdrawal lags to ~45 s and
restoration to ~25 s:

```yaml
startupProbe:
  httpGet: { path: /ready, port: 8080 }
  periodSeconds: 5
  failureThreshold: 30          # ~2.5 min for imports + smoke render
livenessProbe:
  httpGet: { path: /health, port: 8080 }
  periodSeconds: 10
  timeoutSeconds: 5
  failureThreshold: 6           # ~1 min before a restart means something
readinessProbe:
  httpGet: { path: /ready, port: 8080 }
  periodSeconds: 5
  failureThreshold: 2
  successThreshold: 1
```

**The startup probe is a deliberate tradeoff, and it can bite.** `s3_l2` and
`s3_l3` are required by default, so a bucket that is unreachable at rollout —
DNS not yet resolving, a NetworkPolicy gap, a regional blip — exhausts
`failureThreshold` and the container is **restarted**, not merely held out of
the Service. That is the loud signal you want for a genuinely broken image,
and the wrong one for a transient network fault. Liveness is on `/health`, so
the startup probe gates nothing else; its only behaviour is that kill. If your
environment makes boot-time S3 flakiness likely, either narrow
`READY_REQUIRE_SOURCES`, raise `failureThreshold`, or move the startup probe
to `/health` and let the readiness probe alone withdraw the endpoint.

### Readiness configuration

| Variable | Default | Meaning |
|---|---|---|
| `READY_REQUIRE_SOURCES` | `l2,l3` | Which source checks gate readiness. DRAS uses only Level II and Stormglass only Level III, so a Level III outage should not withdraw a DRAS-only deployment. A non-required check still runs and is still reported. |
| `READY_CACHE_SECONDS` | `30` | Refresher interval for network checks. A result older than 3× this is reported `stale` and counts as failing. |
| `READY_FAIL_ON_QUEUE_FULL` | `true` | Whether sustained saturation flips readiness. |
| `READY_QUEUE_SATURATED_SECONDS` | `15` | Hysteresis window, in **both** directions. |

**On the `render_queue` denominator.** The check's detail reads
`"<depth>/<capacity> queued"`, and `capacity` is `RENDER_WORKERS +
RENDER_QUEUE_DEPTH` — total admitted work in flight, not the queue depth
alone. At the defaults that is `12`, not `8`. `radar_render_queue_capacity`
carries the same number, so an alert written against `RENDER_QUEUE_DEPTH`
would be wrong by the worker count.

**Single-replica deployments must set `READY_FAIL_ON_QUEUE_FULL=false`.**
There is no sibling to shed to, so withdrawing the only endpoint turns a
slowdown into a hard outage. Raise the replica count and the default becomes
correct again.

`/metrics` serves Prometheus text exposition and requires nothing external.

```bash
curl -s http://localhost:8080/metrics | head -40
```

## 8. Tear down

```bash
docker rm -f radar-dev
```
