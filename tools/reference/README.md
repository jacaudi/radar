# Reference tooling

Scripts that capture fixtures from NOAA's public S3 buckets and write the Python service's
output as reference data for the Go port's tests. They import the service's own code
(`service/src/radar_service/`), so each runs from `service/` under uv.

Run from `service/`:

```sh
export UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python
uv run --frozen --with pyproj==3.7.1 python -I ../tools/reference/<script>.py <args>
```

pyproj is pinned to 3.7.1: PROJ 9.8.1 / pyproj 3.8.0 shifts cartopy's `PlateCarree`
latitudes by about 25 km, which would corrupt every geometric reference. Each script asserts
the version first.

| Script | Writes | Run time |
|---|---|---|
| `capture_fixtures.py storm` | `testdata/fixtures/l2_storm.bin` (the site with the most gates >= 30 dBZ out of all sites) | 20-40 min |
| `capture_fixtures.py progress --site <ICAO>` | `l2_progress.bin` (first 5 chunks of the newest volume) | seconds |
| `capture_fixtures.py n0q` | `n0q_2022.nids` | seconds |
| `capture_listing.py` | `testdata/discovery/listing-<YYYYMMDD>.json.gz` (every site's slot listing) | 25-30 min |
| `references.py` | `testdata/reference/**` (decode, masks, GeoJSON, band areas, placement, LCC grid, colormap, metrics, Python PNGs) | several minutes |
| `contourpy_bands.py` | `testdata/reference/<id>/contourpy_bands.json` (every masked gate NaN) and `contourpy_bands_c.json` (floor-only gates kept as values, the renderer's rule) for `l2-storm`, `l2-progress`, `tlx-n0b` (contourpy `corner_mask=True` band areas in index space, for the Go isoband parity test; reads the outputs of `references.py`, no pyproj) | seconds |

The fixture and listing captures are one-offs against live data (the chunk bucket is a ring
buffer, so the source keys go stale within hours); the committed outputs are what tests read.
`references.py` is deterministic given the fixtures and can be re-run.

Clipping rule: `ref`/`rho`/`az`/`el`/`range` are the selected sweep before the range clip;
masks, `python.geojson.gz`, `bands.json` and the Python PNGs come after
`clip_to_range(scan, 230.0)`, as `service.py` applies it.

Reference ids: `katx`, `ktlx-smoke`, `l2-storm`, `l2-progress`, `tlx-n0b`, `n0q-2022`.
