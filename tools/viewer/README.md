# tools/viewer — the application smoke test

A Leaflet + OpenStreetMap page that draws the service's GeoJSON output, plus a
Playwright driver that renders it headlessly and asserts on the result.

It exists because the unit suite cannot see a broken render. Every rendering
defect found in this service so far — an inverted colour scale, a green band
parked below the clutter floor, 400 km of contours, radial wedges bridging
data holes — shipped with 254 to 279 green tests. Each one was obvious the
moment the output was drawn on a map.

## Run it

```bash
task smoke                 # build, run the container, check the wire, then the map
task viewer                # 20 consecutive scans, animated, served locally
task viewer FRAMES=6       # fewer frames, smaller page
```

`task smoke` tears the container and the local web server down even when a
check fails.

## What it asserts

Wire level, straight from the container (`smoke:wire`):

1. `/health` returns `{"status":"ok"}`
2. `/ready` reports `"ready"` once the monitor has bootstrapped
3. `/ready` enumerates its dependencies, including `smoke_render` and `smoke_decode_l2`
4. `/metrics` on the admin port (9090) exports the dependency gauges
5. `GET /v1/scan/{site}?format=png` returns bytes `file` recognises as a PNG
6. An unknown site returns the `unknown_site` envelope
7. `?min_dbz=` on `format=png` is rejected rather than ignored
8. A bad env value makes the container **exit non-zero** instead of starting

Map level (`smoke:viewer`, `smoke.mjs`):

9. The page loads every frame in the manifest without a page error, and the
   first frame's GeoJSON is a `FeatureCollection` carrying at least one feature
10. **At least 500 pixels were actually painted** onto Leaflet's overlay canvas

Check 10 is the one that earns this tool's existence. Checks 1–9 pass happily
on a response that is valid and still renders to a blank map. The overlay
canvas holds only the radar polygons — basemap tiles live in a different pane
— so a non-transparent pixel there came from the data.

The run writes `viewer-smoke.png`. Look at it when something surprises you;
that habit is what found every defect listed above.

## Where the frames come from

`go run ./cmd/radar frames` (the taskfile runs it) writes `frames/*.geojson` plus a `frames/frames.json` manifest,
from one of two places:

| Mode | Command | Used by |
|---|---|---|
| Over HTTP | `radar frames --frames 1 --from http://localhost:8080` | `task smoke` |
| In-process | `radar frames --frames 20` | `task viewer` |

`--require sweep|volume` (in-process only) drops any scan that is not a full
image, so no frame is a pie slice; `task viewer` passes `--require sweep`.
It cannot be combined with `--from`, and any other value is a usage error.

The HTTP mode is deliberate for smoke testing: it exercises the real route,
media type and metadata header, so a broken wire contract fails here.

In-process mode exists because the v1 API serves the **freshest scan only**,
and an animation needs several consecutive ones. It reads them through the
Level II history API (`internal/source/level2`) — never a private listing
helper — so refactoring discovery cannot silently break this tool.

## Layout

```
index.html   Leaflet + OSM, range rings at 50/100/150/200 km and the
             RANGE_LIMIT_KM clip, dBZ legend, play/pause and a frame scrubber.
             Canvas renderer: 20 full-resolution frames is ~6M vertices, which
             the default SVG renderer cannot hold.
serve.mjs    Static server for this directory on 127.0.0.1 (`node serve.mjs [port]`,
             default 8931). Standard library only; refuses paths outside it.
smoke.mjs    Playwright driver and assertions.
```

`frames/`, `node_modules/` and `*.png` are generated and gitignored.
