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
