# Fixture provenance

## smoke_l3.nids

NEXRAD Level III N0B (Super Resolution Base Reflectivity, product code 153),
site TLX (Oklahoma City, OK). Copied from `jacaudi/stormglass` at
`radar/tests/fixtures/TLX_N0B.nids`, which records:

    source: s3://unidata-nexrad-level3/TLX_N0B_2026_07_20_16_30_55
    fetched: 2026-07-20T16:36:04Z

VCP 35, product_code 153, elevation_num 1.

## smoke_l2.bin

NEXRAD Level II, site KTLX (Oklahoma City, OK), VCP 212. Two consecutive
chunks from the real-time chunks bucket, concatenated in chunk-number order
exactly as `Level2Source.download` concatenates them:

    source: s3://unidata-nexrad-level2-chunks/KTLX/66/20260922-030713-001-S
            s3://unidata-nexrad-level2-chunks/KTLX/66/20260922-030713-002-I
    fetched: 2026-09-22T03:08:55Z

403 KiB. Decodes to one sweep of 120 rays — about a sixth of a 720-ray
super-resolution surveillance cut, i.e. itself a partial sweep. That is fine:
the service renders in-progress volumes, so `-S`+`-I` is a shape it really
serves. A lone `-S` is not: `sources/level2.py`'s `has_started_only` refuses
that set because it decodes to a fraction of a sweep or fails outright.

**The source keys are already dead.** The chunks bucket is a ring buffer and
slot 66 is overwritten within hours, so this file cannot be re-fetched from
the URIs above. Verify the committed artifact instead:

    sha256: a11ad89289862d3f7733c7ea01beabd7f499dc34b7bd79909fabbcc40b1c5415

NOAA public-domain data.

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
