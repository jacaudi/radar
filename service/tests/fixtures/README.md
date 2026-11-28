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

NEXRAD Level III N0B (Super Resolution Base Reflectivity, product code 153),
site TLX (Oklahoma City, OK). Copied from `jacaudi/stormglass` at
`radar/tests/fixtures/TLX_N0B.nids`, which records:

    source: s3://unidata-nexrad-level3/TLX_N0B_2026_07_20_16_30_55
    fetched: 2026-07-20T16:36:04Z

VCP 35, product_code 153, elevation_num 1.
