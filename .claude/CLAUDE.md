# radar

A unified NEXRAD rendering service. One HTTP endpoint serves the full
**source × format matrix**: Level II volume chunks and Level III NIDS products,
each renderable as a Cartopy PPI PNG or as GeoJSON reflectivity isobands. It
replaces two Python sidecars that grew independently in `jacaudi/dras`
(`renderer/`) and `jacaudi/stormglass` (`radar/`).

Source and format are **independent pluggable dimensions**, not two hardcoded
pairs. A new source or a new renderer is a new file plus wiring in
`sources/__init__.py` or `renderers/__init__.py` — never an edit to its
siblings.

## Layout

```
sites.json              163 NEXRAD sites. At the repo ROOT so a Go consumer can
                        go:embed it; force-included into the wheel by pyproject.
go.mod, sites.go        package radar: the //go:embed of sites.json, NearestSite,
                        IsValidSite. At the root because go:embed cannot reach ../.
radarclient/            package radarclient: the Go client both parents will import.
internal/httpretry/     the retry transport, ported from dras; per-status attempts.
.taskfiles/go.yml       the Go leg of the taskfile, included as `go:`.
service/src/radar_service/
  main.py               entry point, run(). Reads config, then uvicorn.
  config.py             every env var and its validation. Read this first.
  app.py                routes, query params, the error envelope.
  service.py            orchestration: discovery -> decode -> render.
  sources/              level2.py, level3.py — the source seam.
  renderers/            png.py, geojson.py — the format seam.
service/scripts/cartopy_cache.py   Natural Earth cache warmer, used by the Dockerfile.
tools/viewer/           The application smoke test: a Leaflet/OSM map plus a
                        Playwright driver that asserts pixels were painted.
Dockerfile              linux/amd64 only. See docs/running-the-container.md.
```

## Commands

```bash
task ci       # everything: py:lint, py:test, then go:ci — run before merging
task test     # py:test (uv run pytest -v) then go:test (go test -race)
task lint     # py:lint (ruff, mypy) then go:lint (bin/custom-gcl run)
task fmt      # py:fmt then go:fmt
task sync     # uv sync, then go mod download
task build    # docker build --platform linux/amd64 -t radar:dev .
task smoke    # the application smoke test — see Testing below
task viewer   # animated map of N consecutive scans, served locally
```

Python is pinned `>=3.12,<3.13`, deps are uv-managed, and `uv.lock` **is
committed** — it is the reproducible dependency set. Never invoke `python`,
`pip`, or `pipx` directly; `uv` and `uvx` only.

Go targets `go 1.26.10` (huma v2.41.0's own go line; the Dockerfile builder runs with `GOTOOLCHAIN=local`, so it needs at least that patch). The Go package list is explicit — `GO_PKGS` in
`.taskfiles/go.yml`, never `./...`, because `task smoke` puts
`tools/viewer/node_modules/` inside the repository, where `./...` would walk
it. Lint runs through `bin/custom-gcl`: golangci-lint built with the
go-tricorder plugin by `task go:gcl:build`, from `.custom-gcl.yml`. The stock
`golangci-lint` cannot load `.golangci.yml`. Never edit either file to quiet a
finding; fix the code.

## Testing

Both layers are required. Neither substitutes for the other: the unit suite
never touches the network, and the smoke test is the only thing that proves the
packaged artifact works against real data.

### 1. Unit tests — TDD, and they must stay silent

`service/tests/`, 29 modules. Write the failing test first; S3 is faked with
`moto`. The suite's convention is **pristine output**: `task test` passes with
0 warnings, and four `filterwarnings` entries in `pyproject.toml` are scoped to
exact upstream messages so the next real warning still surfaces. Do not widen
them to a bare `ignore`, and do not add `filterwarnings = ["error"]` —
matplotlib and cartopy warn at import.

The Go suite is 61 tests run with `-race` by `task go:test`, plus a fuzz target
and an example. One of them, `radarclient/vet_test.go`, shells out to `go vet`
against packages under `radarclient/testdata/` that must not compile.

Merge gate: `task ci` clean: both languages' lint and tests, `mypy --strict`
and `0 issues.` from `bin/custom-gcl` included.

### 2. Application smoke test — `task smoke`

A green unit suite has never once proven a render works. Every rendering
defect this service has had — an inverted colour scale, a green band parked
below the clutter floor, 400 km of contours, radial wedges bridging data
holes — shipped with the whole suite green, and every one was obvious the
moment the output was drawn on a map.

So before calling packaging or any rendering change done:

```bash
task smoke
```

It builds the image, starts the container, runs eight wire-level checks,
drives the Go client against the same container, and then renders real output
onto a map, asserting on the pixels. It tears everything down even when a check
fails. Eleven checks, in run order, all of which must pass:

1. `/health` returns 200
2. **`/ready` reports `ready`** once the monitor has bootstrapped
3. **`/ready` enumerates every dependency by name**, including `smoke_render`
4. **`/metrics` exports the dependency gauges**
5. A **real PNG** comes back for `format=png`, left at `/tmp/smoke.png`
6. An **error path** returns the envelope with a code from the closed set
7. `?min_dbz=` is rejected on `format=png` rather than silently ignored
8. A **bad env value exits non-zero** rather than starting — Global Constraint
   9, and the one Blocking finding of the M1 whole-branch review
9. **The Go client reads the same container**: a PNG, a GeoJSON
   FeatureCollection, byte-identical data under base64, a real `400
   unsupported` decoded into `ErrUnsupported`, and the local site guard
10. The viewer loads every frame with no page error, and the first frame's
    GeoJSON is a FeatureCollection carrying features
11. **At least 500 pixels are painted onto the map**

Check 11 is the one that matters, and the reason `tools/viewer` exists: 1–10
all pass on a response that is valid and still renders blank. A valid PNG of
a blank map is still a broken render.

**Then look at both pictures, after every smoke run:** `/tmp/smoke.png` (the
PNG renderer's output; check 5 only proves it is a PNG) and
`tools/viewer/viewer-smoke.png` (the GeoJSON on the Leaflet map). Reading the
pictures is what found every defect in that list, and three more that sat in
every `/tmp/smoke.png` while all eleven checks passed; no assertion replaces
it.

For the animated view over several scans — which is how storm motion and
edge artifacts become visible — use `task viewer`. It reads consecutive
volumes through the public `Source.history()` API. `tools/viewer/README.md`
has the detail.

## Constraints that bite

- **Fail fast on bad config.** `Config.from_env()` runs before `uvicorn.run()`
  and raises naming the variable. One rule for the empty string, everywhere:
  UNSET falls back to the default, SET-BUT-BLANK is an error — a rendered-but-
  empty Helm value must not start a degraded service. Never wrap the entrypoint
  to swallow or retry that exit.
- **Single uvicorn worker, by design.** The cache and the render queue are
  in-process state; a second worker silently halves the cache and doubles
  render concurrency.
- **`MPLBACKEND` is set in `radar_service/__init__.py` and nowhere else.** It
  was removed from five modules during M1. Do not re-add it "to be safe" —
  including in the Dockerfile.
- **The bounded render worker pool is mandatory.** Without it, cartopy renders
  land in asyncio's default executor at `min(32, cpu+4)` threads holding decoded
  volumes: an OOM kill, not a slowdown.
- **cartopy's Natural Earth cache is warmed at build time.** Adding a layer to
  a renderer means adding it to `scripts/cartopy_cache.py` too, or first render
  in production fetches shapefiles over the network.
- **A PNG render takes 10–16s native, ~40s under Rosetta.** Any curl needs
  `--max-time 120`. There is no render coalescing: concurrent misses for the
  same scan each render it, so don't fire parallel requests at one site.
- **No graceful-shutdown handler.** A full queue needs ~48s to drain against a
  30s default grace period. Use `--stop-timeout 60` /
  `terminationGracePeriodSeconds: 60`.

## Not yet built

OTLP metric push and traces (§8.2 Sink 1, §8.3), and the archiving
subsystem (`ARCHIVE_URI`, and the `archive_dest` readiness check that appears
only when it is set). Also deliberately out of scope for this milestone:
`radar_render_queue_wait_seconds` (unimplementable without modifying
`RenderQueue`) and the design's under-load probe test (needs a load harness
this branch does not build).
