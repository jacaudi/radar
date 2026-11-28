# Test fixtures

## KATX_test.ar2v.gz

NEXRAD Level II archive volume, station KATX (Seattle/Everett, WA).
Copied from `jacaudi/dras` at `renderer/tests/fixtures/KATX_test.ar2v.gz`.
Decompresses to ~8.5 MB. VCP 35. A quiet scan: ~220,000 finite reflectivity
gates in the lowest sweep.

Note: this volume has four sweeps at the lowest elevation (0.48 deg), which is
why the sweep-selection rule in `sources/level2.py` is explicit rather than
`index 0`.

## TLX_N0B.nids

- `TLX_N0B.nids` moved to `src/radar_service/fixtures/smoke_l3.nids`, with its
  provenance, because it ships in the wheel so the `smoke_render` readiness
  check can run inside the container, where `.dockerignore` excludes this
  directory. Read it through `radar_service.fixtures.smoke_fixture_path()`.

## Measured GeoJSON payloads

Measured 2026-09-20, Py-ART 2.2.5, geojsoncontour 0.5.1, default
`GEOJSON_DECIMATE=1` and default dBZ levels (5:80:5). Both are single-digit to
low-double-digit megabytes and well under `MAX_PAYLOAD_BYTES` (64 MiB), so
L2 -> GeoJSON is not dramatically larger than the L3 path already in
production, confirming the note in `renderers/geojson.py`.

| Scan                        | Payload size  | Features |
|------------------------------|--------------:|---------:|
| L2 KATX (base_reflectivity) |  3,881,151 B  |       13 |
| L3 TLX N0B                  | 11,918,580 B  |        7 |
