# radar

A NEXRAD weather-radar rendering service. One HTTP endpoint,
`GET /v1/scan/{site}`, returns the newest scan for a US radar site as a PNG
map or as GeoJSON isobands, from either Level II or Level III data:
reflectivity, velocity, correlation coefficient or differential reflectivity.

It replaces two Python sidecars that grew independently, in `jacaudi/dras` and
`jacaudi/stormglass`. It is a renderer, not a data archive: results live only
in a bounded in-memory cache.

> [!WARNING]
> **Agentically generated.** This codebase was produced through agentic,
> spec-driven development: each feature began as a written design and
> implementation spec, then a coding agent executed the plan under human
> review. Tests, code review, and CI gates apply as they would for any
> project, but the authorship pattern is not a single human contributor —
> keep that in mind when evaluating fit for your environment.

## What It Does

You ask for a site by its three-letter code or ICAO identifier (`ATX`,
`KATX`, any case) and get the latest scan, drawn for you. The service finds the
newest data in the public NOAA buckets, decodes it, renders it, and caches the
result. The scan's metadata comes back in an `X-Radar-Metadata` header, and
every error uses one JSON envelope.

## Features

- **Sources and formats** — Level II (`l2`) or Level III (`l3`) data as `png`
  or `geojson`, chosen per request.
- **Products** — base reflectivity, velocity, correlation coefficient and
  differential reflectivity, each with its own colour scale
  ([details](docs/schema/products.md)).
- **Every WSR-88D site** — all 163, by three-letter code or ICAO identifier.
- **Holds up under load** — a bounded queue turns overload into `queue_full`,
  a bounded cache serves repeats, and concurrent misses share one render.
- **Operations-ready** — `/health`, a per-check `/ready` and Prometheus
  `/metrics` on a separate admin port; one stable JSON error envelope of six
  codes; environment-only configuration, checked at startup.
- **Prewarm** *(optional)* — pre-renders chosen sites when new scans appear.
- **Go client** — the `radarclient` package, with typed options and error
  values.
- **Small image** — a static binary on distroless, for `linux/amd64` and
  `linux/arm64`.

## Quick Start

### Run the Service

**Prerequisites:** Docker or podman, and outbound HTTPS to the public NOAA S3
buckets. No AWS credentials are needed.

```bash
git clone https://github.com/jacaudi/radar.git && cd radar
docker build -t radar:dev .
docker run -d --name radar-dev -p 8080:8080 -p 9090:9090 \
  --stop-timeout 60 -e READY_FAIL_ON_QUEUE_FULL=false radar:dev
```

`READY_FAIL_ON_QUEUE_FULL=false` is for a single replica, which has no
sibling to shed load to. Publish port 9090 (`/metrics`) only to your scraper.
`podman` needs `--format docker` on `build`, or the image loses its
`HEALTHCHECK`.

Check that it works:

```bash
curl -s http://localhost:8080/health
# {"status":"ok","version":"development","uptime_seconds":3.583}
curl -s --max-time 120 -o katx.png \
  "http://localhost:8080/v1/scan/KATX?source=l2&format=png"
```

Open `katx.png`: it is a radar map of the Seattle area. The interactive API
docs are at <http://localhost:8080/docs>. Add `at=2026-11-30T16:20:00Z` for the
scan at a past time: the newest volume that started at or before it, within 20
minutes ([details](docs/running-the-container.md#4-exercise-it-with-curl)). Add
`tilt=2` for the next elevation angle up; `tilt=1`, the lowest, is the default.
Add `overlay=storm_tracks` to draw the radar's storm-cell forecast tracks over
the scan, and `storm_track_history` for their past tracks. Add
`overlay=prob_severe` to outline the NOAA/CIMSS ProbSevere storm objects,
coloured and labelled by their probability of severe weather in the next hour
([details](docs/running-the-container.md#4-exercise-it-with-curl)).

### Call It from Go

Fetch the client with `go get github.com/jacaudi/radar/radarclient`. It is the
module's only public package.

```go
c, err := radarclient.New(radarclient.Config{BaseURL: "http://localhost:8080"})
if err != nil {
	return err
}
scan, err := c.PNG(ctx, "KATX", radarclient.WithWidth(1200))
if errors.Is(err, radarclient.ErrQueueFull) {
	// the service is saturated: try again later
}
// scan.Data is the PNG, scan.Metadata the parsed X-Radar-Metadata.
```

`radarclient.WithTilt(2)` asks for the next elevation angle up; the served
tilt and angle come back as `Metadata.Tilt` and `Metadata.ElevationDeg`
([client guide](docs/radarclient.md)).

## How It Works

![HTTP clients call the HTTP server, which serves readiness and metrics. The pipeline uses the discovery cache, payload cache and render queue, finds scans through the Level II and Level III sources that read the public NOAA buckets, and draws them with the PNG and GeoJSON renderers.](docs/images/architecture.svg)

| Component | Job |
|---|---|
| HTTP Server | Serves the API on `PORT` (8080) and `/metrics` on `ADMIN_PORT` (9090). |
| Readiness Monitor | Runs dependency checks in the background for `/ready`. |
| Metrics | Prometheus instruments, exposed on the admin port. |
| Pipeline | Resolves the site, finds the newest scan, checks the cache, renders on a miss. |
| Discovery Cache | Remembers the newest scan per site for `DISCOVERY_TTL_SECONDS`. |
| Payload Cache | Holds rendered results, up to `CACHE_MAX_BYTES` and `CACHE_MAX_ENTRIES`. |
| Render Queue | Admits renders up to `RENDER_WORKERS` plus `RENDER_QUEUE_DEPTH`. |
| Prewarm Poller | *(optional)* Renders `PREWARM_TARGETS` when the queue is idle. |
| Level II and III Sources | Find, download and decode scans from the NOAA buckets. |
| PNG and GeoJSON Renderers | Draw a decoded scan as a map image or as isobands. |
| Embedded Data | The Natural Earth basemap layers and the DejaVu fonts. |

One `GET /v1/scan/{site}` takes this path through those components:

![A request is validated, the latest scan is found, and the payload cache is checked. A hit is answered from the cache; a miss joins a render flight, waits for a worker (or fails with 503 queue_full), then downloads, decodes, clips, masks, renders, caches and answers with an X-Radar-Metadata header. Bad input ends in 400, a missing scan in 404 and an undecodable scan in 502.](docs/images/request-flow.svg)

## Documentation

- [Running the radar container](docs/running-the-container.md) — build, run,
  configure, probe and operate the image.
- [Deploying radar](docs/deployment.md) — run it with Docker Compose, the
  Helm chart or the bjw-s app-template.
- [Using the radarclient Go client](docs/radarclient.md) — install the
  package, create a client, fetch scans and handle errors.
- [Testing radar](docs/testing.md) — run the suite, the 20-minute test
  timeout, and the test-only speed-ups (smaller renders, shared fixtures)
  that keep the code under test unchanged.
- [HTTP caching for /v1/scan](docs/schema/scan-http-caching.md) — the
  `Cache-Control`, `ETag` and `304` contract, GeoJSON compression, CORS and
  the canonical URL.

## Credits

- [Py-ART](https://github.com/ARM-DOE/pyart) — the sweep selection, gate-edge
  interpolation, beam model, clutter filtering and NWSRef colour table are
  ported from it (see [NOTICE](.github/licenses/NOTICE)).
- `jacaudi/dras` and `jacaudi/stormglass` — the two Python sidecars this
  service replaces; the HTTP retry transport is ported from dras.
- [Huma](https://github.com/danielgtaylor/huma) — the HTTP API framework.
- [bjw-s helm-charts](https://github.com/bjw-s-labs/helm-charts) — the
  `common` library chart the Helm chart is built on, and the `app-template`
  chart the deployment guide shows.
- [DejaVu fonts](https://dejavu-fonts.github.io/) — the typefaces drawn on
  the PNG maps.

## License

[MIT](LICENSE) © 2026 jacaudi

Third-party notices: [NOTICE](.github/licenses/NOTICE) covers code and data
radar includes or derives from (Py-ART, Natural Earth, DejaVu), and
[THIRD_PARTY_LICENSES](.github/licenses/THIRD_PARTY_LICENSES) collects the
licences of every Go module the binary links. Both ship in the container image
at `/NOTICE` and `/THIRD_PARTY_LICENSES`.
