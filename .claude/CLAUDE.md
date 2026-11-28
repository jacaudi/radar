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
service/src/radar_service/
  main.py               entry point, run(). Reads config, then uvicorn.
  config.py             every env var and its validation. Read this first.
  app.py                routes, query params, the error envelope.
  service.py            orchestration: discovery -> decode -> render.
  sources/              level2.py, level3.py — the source seam.
  renderers/            png.py, geojson.py — the format seam.
service/scripts/cartopy_cache.py   Natural Earth cache warmer, used by the Dockerfile.
Dockerfile              linux/amd64 only. See docs/running-the-container.md.
```

## Commands

```bash
task test     # uv run pytest -v
task lint     # ruff check, ruff format --check, mypy src
task fmt      # ruff format, ruff check --fix
task sync     # uv sync
```

Python is pinned `>=3.12,<3.13`, deps are uv-managed, and `uv.lock` **is
committed** — it is the reproducible dependency set. Never invoke `python`,
`pip`, or `pipx` directly; `uv` and `uvx` only.

## Testing

Both layers are required. Neither substitutes for the other: the unit suite
never touches the network, and the smoke test is the only thing that proves the
packaged artifact works against real data.

### 1. Unit tests — TDD, and they must stay silent

`service/tests/`, 18 modules. Write the failing test first; S3 is faked with
`moto`. The suite's convention is **pristine output**: `task test` passes with
0 warnings, and four `filterwarnings` entries in `pyproject.toml` are scoped to
exact upstream messages so the next real warning still surfaces. Do not widen
them to a bare `ignore`, and do not add `filterwarnings = ["error"]` —
matplotlib and cartopy warn at import.

Merge gate: `task test` and `task lint` both clean, `mypy --strict` included.

### 2. Application smoke test — against the running container

A green unit suite has never once proven a render works. Before calling
packaging or a rendering change done, build the image and exercise it for real:

```bash
docker build --platform linux/amd64 -t radar:dev .
docker run -d --name radar-dev --platform linux/amd64 -p 8080:8080 \
  --stop-timeout 60 radar:dev
```

Then confirm all five, with actual output, not "looks right":

1. `GET /health` returns 200.
2. A **real PNG** comes back — check `file` reports the dimensions, and *look at
   the image*; a valid PNG of a blank map is still a broken render.
3. A **real GeoJSON** comes back — a FeatureCollection with isoband features
   carrying `dbz_min`/`dbz_max`.
4. One **error path** returns the envelope: `{"error": <code>, "detail": <text>}`
   with a code from the closed set of six.
5. A **bad env value exits non-zero** rather than starting:
   `docker run --rm -e PORT=notanumber radar:dev; echo $?` → 1.

`docs/running-the-container.md` has the copy-pasteable commands and the expected
output for each. Criterion 5 is not optional ceremony — a service that started
green on bad config and then failed every request was the one Blocking finding
of the M1 whole-branch review.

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

`/ready` and `/metrics` are M2. M1 shipped exactly two routes: `GET /v1/scan/{site}`
and `GET /health`. A healthcheck written against `/ready` will 404.
