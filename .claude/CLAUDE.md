# radar

A unified NEXRAD rendering service. One HTTP endpoint serves the full
**source × format matrix**: Level II volume chunks and Level III NIDS products,
each renderable as a PPI PNG or as GeoJSON reflectivity isobands. It replaces
two Python sidecars that grew independently in `jacaudi/dras` (`renderer/`) and
`jacaudi/stormglass` (`radar/`).

**The shipped artifact is the Go service** (`cmd/radar`, built by the
`Dockerfile`). It took over the `/v1/scan` contract from a Python service,
which was removed after v0.1.0; the tag `v0.1.0` keeps it. See
[Comments that cite Python](#comments-that-cite-python).

Source and format are **independent pluggable dimensions**, not two hardcoded
pairs. A new source or a new renderer is a new file plus wiring in
`cmd/radar/serve.go` (`build`) — never an edit to its siblings.

## Layout

```
go.mod                  the module root holds no Go package.
radarclient/            package radarclient: the Go client both parents import, and
                        the only public package. Re-exports NearestSite, IsValidSite,
                        NormalizeSite from internal/sites.
cmd/radar/              the one binary (cobra): serve (default), healthcheck, version,
                        plus the developer tools perf and frames.
  main.go               newRootCmd, exit codes (0 / 1 failure / 2 usage), signals.
  config.go             loadConfig: the environment lookup handed to internal/config.
  serve.go              build() wires every package; serve() runs both servers
                        and sequences shutdown.
  memlimit.go           GOMEMLIMIT from the cgroup (85% of memory.max).
  healthcheck.go        `radar healthcheck` — the image has no shell or curl.
  frames.go             `radar frames`: the viewer's frame set.
  perf*.go              `radar perf`: stage timings, cache turnover, benchstat compare.
internal/
  basemap/              embedded Natural Earth layers (data/, gen/), decoded once.
  cache/                byte- and entry-bounded LRU for rendered payloads.
  clutter/              the gate mask (invalid, dBZ floor, CC floor, despeckle).
  config/               env parsing and validation; every error names the variable.
  geo/                  geodesy, Lambert conformal conic, beam model.
  httpretry/            retry transport, per-status attempt budgets.
  metrics/              OpenTelemetry instruments, Prometheus text on the admin port.
  nexrad/archive2/      Level II decoder (stdlib only).
  nexrad/nids/          Level III products 153 (N0B) and 94 (N0Q) decoder, and
                        product 58 (NST, storm tracks) for the overlay.
  pipeline/             request → discover → cache → admit → download → decode →
                        mask → render. No HTTP, imports no renderer.
  prewarm/              the pre-render poller (PREWARM_TARGETS).
  probsevere/           the prob_severe overlay: NOAA/CIMSS ProbSevere from the
                        MRMS bucket (noaa-mrms-pds), decoder and fetch-once cache.
  queue/                semaphore admission for renders (queue_full, wait timeout).
  readiness/            the /ready monitor: checks run off the request path.
  render/               shared colour tables and range clip; png/ and geojson/ renderers.
  s3/                   anonymous stdlib S3 client for the NOAA buckets (NEXRAD and MRMS).
  scan/                 source-agnostic types and the closed set of error codes.
  sites/                the 163 NEXRAD sites: sites.json, embedded next to it;
                        Lookup, NearestSite, IsValidSite, NormalizeSite.
  server/               Huma v2 HTTP surface: /v1/scan/{site}, /health, /ready, /docs.
  source/level2/        Level II discovery, download, decode.
  source/level3/        Level III discovery, download, decode.
.taskfiles/go.yml       the Go leg of the taskfile, included as `go:`.
tools/viewer/           the application smoke test: a Leaflet/OSM map, its static
                        server (serve.mjs) and a Playwright driver that asserts
                        pixels were painted.
testdata/               shared fixtures (PROVENANCE.md), discovery listings,
                        Python reference outputs, perf baselines.
Dockerfile              multi-stage Go build → distroless static, nonroot.
docs/                   designs/ and the user guides.
```

### The seams

`internal/pipeline/interfaces.go` defines both:

- **Source seam** — `Fetcher` (`Latest`, `Download`, `Decode`), wrapped with its
  products and default product in `pipeline.Source`. `level2` and `level3` satisfy it.
- **Format seam** — `Renderer` (`Name`, `MediaType`, `AcceptsViewOptions`,
  `AcceptsMinDBZ`, `Render`). `png` and `geojson` satisfy it.

`cmd/radar/serve.go` `build()` is the only place they meet: it builds the
`map[string]pipeline.Source` and `map[string]pipeline.Renderer`, then
`pipeline.New(...)`. Adding a source or format is a new package plus an entry in
those maps.

- **Overlay seam** — `pipeline.Overlay` (`Match`, `Load`, in
  `internal/pipeline/overlay.go`), registered with
  `pipeline.WithOverlay(ov, names...)` in `build()`: the names are what
  `overlay=` may name, matched and loaded once per request however many are
  named. Each overlay owns one member of `scan.Overlays`, which the pipeline
  puts in `RenderOptions.Overlays` and each renderer draws.
  `level3.StormTracks` (`storm_tracks`, `storm_track_history`, issue #49) is
  the first, `probsevere.Overlay` (`prob_severe`, issue #50) the second; each
  is a new implementation, a new member, a draw file per renderer and one
  registration (docs/designs/2026-12-12-storm-track-overlay-design.md §6,
  docs/designs/2026-12-12-prob-severe-overlay-design.md §6). An overlay's
  query option (`track_limit`, `prob_min`) is checked in
  `pipeline.overlayRequest` and carried in `RenderOptions`.

## Commands

```bash
task ci            # everything: repo:ci, then go:ci — run before merging
task test          # go:test
task lint          # go:lint
task fmt           # go:fmt
task sync          # go:sync (go mod download)
task build         # container image for this machine's arch (runs `licenses` first)
task build:multiarch  # linux/amd64 + linux/arm64
task licenses      # regenerate .github/licenses/THIRD_PARTY_LICENSES for the binary's modules
task smoke         # application smoke test — see Testing below
task viewer        # animated map of N consecutive scans (FRAMES=20), served locally
task perf          # stage timings of the four source × format pairs (RUNS=10)
task perf:check    # Go benchmarks vs the committed baseline (testdata/perf/baseline-<arch>.txt)
task go:ci         # fmt:check, tidy:check, lint, vuln, test
task go:test       # CGO_ENABLED=1 go test -race -timeout 20m $GO_PKGS
task go:test-integration  # tests tagged `integration`; needs RADAR_BASE_URL, RADAR_SITE
task go:lint | go:fmt | go:fmt:check | go:tidy:check | go:vuln | go:sync
```

Overridable on the command line or environment: `CONTAINER_CLI` (default
`docker`), `BUILD_FLAGS`, `SMOKE_VIEWER` (default `true`), `PORT` (8080),
`VIEWER_PORT` (8931), `SITE` (KSGF), `SMOKE_L3_SITES` (ten sites across regions), `IMAGE` (`radar:dev`). Under podman:
`task smoke CONTAINER_CLI=podman BUILD_FLAGS="--format docker"` — podman drops
`HEALTHCHECK` from OCI-format images. `task build:multiarch` with podman builds
the manifest list `IMAGE`; with docker, pushing or loading a manifest list needs
a buildx builder (`BUILD_FLAGS="--push"`).

Go targets `go 1.26.10` (`go.mod`; the Dockerfile builder runs with
`GOTOOLCHAIN=local` and `CGO_ENABLED=0`, so it needs at least that patch).

**`GO_PKGS` is explicit** — `. ./radarclient/... ./internal/... ./cmd/...` in
`.taskfiles/go.yml`, never `./...`, because `task smoke` puts
`tools/viewer/node_modules/` inside the repository, where `./...` would walk it.
Every directory listed must exist: `go vet`/`go test` hard-fail on a missing one.

**Lint is stock `golangci-lint`** (v2.15.0, `.golangci.yml`). The go-tricorder
plugin and its `//nolint:tricorder` directives were removed until go-tricorder
reaches v1. **Never edit `.golangci.yml` to quiet a finding; fix the code.**

The service is configured only by environment variables (parsed in
`internal/config/config.go`): `PORT` 8080, `ADMIN_PORT` 9090, `LOG_LEVEL`,
`RENDER_WORKERS`, `RENDER_QUEUE_DEPTH`, `RENDER_QUEUE_TIMEOUT`, `CACHE_MAX_BYTES`,
`PREWARM_TARGETS`, `SHUTDOWN_DRAIN_SECONDS`, `SHUTDOWN_TIMEOUT_SECONDS`, and the
`RENDER_*` style knobs. Read `internal/config/config.go` for the full list and
defaults. `/metrics` is served on `ADMIN_PORT` (9090), not on the API port.

## Testing

Both layers are required. Neither substitutes for the other: the unit suite
never touches the network, and the smoke test is the only thing that proves the
packaged artifact works against real data.

### 1. Go suite — TDD, with the race detector

`task go:test` runs `CGO_ENABLED=1 go test -race -timeout 20m` over `GO_PKGS`
(the 10m default is too close for the three heavy packages on a slow CI
runner; `.taskfiles/go.yml` gives the measurements): 958 `Test`
functions, 1 example and 8 benchmarks (counted by `^func Test|Example|Benchmark`
in `*_test.go`). Write the failing test first.

- **Test-only speed-ups — the code under test is the same** (docs/testing.md):
  `internal/render/png` `smallOptions(tb)` renders at 400×440 (the default's
  aspect, 0.16 of the pixels; a render costs its area under -race), or at
  1000×1100 with `task test TEST_FULL_SIZE=true` / `task ci TEST_FULL_SIZE=true`
  (sets `RADAR_TEST_FULL_SIZE=1`, read only in `smallOptions`; plain `task
  test`, `task ci` and CI keep 400×440; only the image size switches, not the
  shared renders and decodes below);
  `internal/render/png` `sharedReport(tb, style, id, masked, opts)` draws
  one `renderReport` per style, scan, mask and options and shares it
  read-only, at the size `opts` gives (no overlays, no counter reads, never
  for `Render`'s encoded PNG); every png test but `TestSmallOptionsSwitch`
  (`t.Setenv`) calls `t.Parallel()`;
  `internal/render/geojson` `defaultRender(tb, id)` shares one default render
  per reference scan; `internal/nexrad/archive2` `decoded(tb, name)` shares
  one decode per fixture and `smallHostileArchive` is an 8-message hostile
  record for tests that set their own budgets. Use the small size or a shared
  value only where the assertion holds at any size and the test never writes
  to it. Anything sized in pixels keeps its real size: goldens, label layout
  and crowding, pixel positions, colour bar and footer, the track limit's
  map-area scaling. New size-independent render tests use `smallOptions(tb)` /
  `defaultRender`; a new test repeating another's PNG render uses
  `sharedReport`. `go test` runs with `-timeout 20m` (`.taskfiles/go.yml`):
  the three heavy -race packages share CI's 4 vCPUs at 382-573 s each and
  runner speed varies 1.5-1.9x, so the 10m default fails on slow runners.
- **Golden PNGs**: `internal/render/png/layers_test.go` `TestGolden` compares
  three renders (`katx`, `tlx-n0b`, `l2-storm`) against
  `internal/render/png/testdata/golden/*.png`. After an intended rendering
  change, regenerate with `RADAR_UPDATE_GOLDEN=1 go test ./internal/render/png/ -run TestGolden`
  and **look at the PNGs** before committing them.
- **Fuzz targets** (10, run as seed corpora by `go test`; fuzz with
  `go test -fuzz=FuzzName ./pkg`): `FuzzDecodeMetadata` (radarclient),
  `FuzzShpDbf` (basemap/gen), `FuzzLoadLayer` (basemap), `FuzzListXML` (s3),
  `FuzzParsers` (config), `FuzzDecode` + `FuzzParseMessages` (nexrad/archive2),
  `FuzzDecode` + `FuzzDecodeNST` (nexrad/nids), `FuzzDecodeProbSevere`
  (probsevere).
- `radarclient/vet_test.go` shells out to `go vet` against packages under
  `radarclient/testdata/` that must not compile.
- **Integration** (`//go:build integration`, `radarclient/client_integration_test.go`)
  skips without `RADAR_BASE_URL`/`RADAR_SITE`; `task go:test-integration` runs
  it with a 15m backstop timeout.
- `task perf:check` guards against >10% benchmark slowdown versus
  `testdata/perf/baseline-$(uname -m).txt`; no baseline for an arch means no check.

Merge gate: `task ci` clean — lint and tests, including `0 issues.` from
`golangci-lint`.

CI (`.github/workflows/ci.yaml`) runs on every push: `task ci`, then — on `main`
or a branch with an open PR — a multi-arch image to `ghcr.io/jacaudi/radar` and
`task smoke` against that image (viewer leg included). The one required status
check is `ci`. On `main`, release-please opens a release PR from Conventional
Commits (`.github/release-please-config.json`); merging it tags the release, and the
tagged image is rebuilt and smoke-tested. PR titles must be Conventional Commits. The release
workflows need the `APP_ID` / `APP_PRIVATE_KEY` repository secrets.

### 2. Application smoke test — `task smoke`

A green unit suite has never once proven a render works. Every rendering
defect this service has had — an inverted colour scale, a green band parked
below the clutter floor, 400 km of contours, radial wedges bridging data
holes — shipped with the whole suite green, and every one was obvious the
moment the output was drawn on a map.

Before calling packaging or any rendering change done:

```bash
task smoke
```

It builds the image (skipped when `IMAGE` is set in the environment, as in CI,
where the prebuilt GHCR image is tested as is), starts the container (API 8080 → `PORT`,
admin 9090, `--stop-timeout 60`), runs the checks, and tears everything down
even when one fails. `SMOKE_VIEWER=false` skips the viewer leg (no browser).
In run order:

`smoke:wire` (curl against the container):
1. `/health` returns `"status":"ok"`
2. `/ready` reports `ready` (polled up to 180 s)
3. `/ready` enumerates `smoke_render` and `smoke_decode_l2`
4. `:9090/metrics` exports `radar_dependency_up`
5. A real PNG comes back for `?source=l2&format=png` (left at `/tmp/smoke.png`)
6. `/v1/scan/ZZZ` returns the `unknown_site` error envelope
7. `?format=png&min_dbz=20` returns `unsupported`
8. `docker run -e PORT=notanumber` exits non-zero rather than starting

`smoke:client`: the Go client against the same container (`task go:test-integration`
with `RADAR_BASE_URL`/`RADAR_SITE` set inline).

`smoke:viewer` first picks its site: the first of `SITE` then `SMOKE_L3_SITES`
whose newest Level III frame has at least one feature. A 404 `no_recent_scan`
(empty feed) or a frame with no features (clear sky) moves on; any other answer
fails. One radar's feed can stop for days and one sky can be clear.
Then `radar frames --frames 1 --from http://localhost:PORT` for that site, and
`tools/viewer/smoke.mjs`: every frame loads with no page error, the first
frame's GeoJSON is a `FeatureCollection`, and **at least 500 pixels are
painted** onto the map (`MIN_PAINTED_PIXELS`). That last check is the reason
`tools/viewer` exists: everything before it passes on a response that is valid
and still renders blank.

**Then look at both pictures, after every smoke run:** `/tmp/smoke.png` (check 5
only proves it is a PNG) and `tools/viewer/viewer-smoke.png` (the GeoJSON on the
Leaflet map). Reading the pictures is what found every defect in that list; no
assertion replaces it.

For the animated view over several scans — where storm motion and edge
artifacts become visible — use `task viewer`. `tools/viewer/README.md` has the
detail.

## Constraints that bite

- **Fail fast on bad config.** `internal/config` validates at startup and every
  error names the variable. One rule for the empty string, everywhere (`guardBlank`):
  UNSET falls back to the default, SET-BUT-BLANK is an error — a rendered-but-empty
  Helm value must not start a degraded service. Never wrap the entrypoint to
  swallow or retry that exit.
- **`GOMEMLIMIT` comes from the cgroup.** `cmd/radar/memlimit.go` sets the Go
  memory limit to 85% of `/sys/fs/cgroup/memory.max` unless `GOMEMLIMIT` is set
  or memory.max is `max`/unreadable. Size the container limit above the
  "startup footprint" log line.
- **Renders are admitted, never unbounded.** `internal/queue` takes a capacity
  slot at once or fails `queue_full`, then waits up to `RENDER_QUEUE_TIMEOUT`
  for one of `RENDER_WORKERS` workers (default `max(1, min(4, CPUs))`; queue depth
  defaults to 2× workers). Do not render outside the queue.
- **Single-flight.** `internal/pipeline` coalesces concurrent discovery and
  concurrent misses for the same scan into one flight (`flight.go`, `singleflight`).
  Flights run under the service root context, not the request's.
- **Shutdown is ordered and bounded** (`serve` in `cmd/radar/serve.go`): mark
  not ready → sleep `SHUTDOWN_DRAIN_SECONDS` (5) → stop the pre-render poller →
  `Shutdown` both servers within `SHUTDOWN_TIMEOUT_SECONDS` (20) → cancel the
  root context. Keep the platform grace period above drain + timeout.
- **Two listeners.** API on `PORT` (8080), admin (`/metrics`) on `ADMIN_PORT`
  (9090). The image has no shell: the `HEALTHCHECK` runs `/radar healthcheck`.
- **`GO_PKGS` stays explicit** (see Commands); `./...` walks `node_modules`.
- **Stock `golangci-lint`** (go-tricorder is out until v1). Never edit
  `.golangci.yml` to quiet a finding.
- **A new basemap layer** is a change to `internal/basemap` (`go generate
  ./internal/basemap/`, pinned Natural Earth v5.1.2); the layers are embedded, so
  production never fetches shapefiles.
- **No Python in the build.** Nothing in `task ci`, `task smoke` or the image
  needs it. The one script left, `internal/nexrad/archive2/testdata/gen_hostile.py`,
  regenerates the committed hostile records (`hostile_record.bz2`, and
  `hostile_record_small.bz2` with `gen_hostile.py OUT 8`); run it with
  `uvx python`, never `python`, `pip` or `pipx` directly.

## Comments that cite Python

Many comments cite the Python service by module and line, e.g. `app.py:181-201`,
`level2.py:history` or `test_app.py::test_x`. They record where a behaviour
was ported from, and the behaviour is pinned by the Go test beside them. The
modules are in the `v0.1.0` tag, under `service/src/radar_service/` (tests
under `service/tests/`); the capture and reference scripts are under
`tools/reference/`. The `/v1/scan` wire contract, the metric names and the
config parsing rules stay as the Python service had them: changing one is a
contract change, not a cleanup.
