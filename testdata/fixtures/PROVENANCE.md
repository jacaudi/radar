# Fixture provenance

Several fixtures below were captured with, or first used by, the Python
reference service and its tooling (`service/` and `tools/reference/`). Both
were removed after v0.1.0; the tag `v0.1.0` keeps them, scripts included.
Where a note names a Python module, it records where a rule came from; the
Go code that applies the rule today is named alongside.

## smoke_l3.nids

NEXRAD Level III N0B (Super Resolution Base Reflectivity, product code 153),
site TLX (Oklahoma City, OK). Copied from `jacaudi/stormglass` at
`radar/tests/fixtures/TLX_N0B.nids`, which records:

    source: s3://unidata-nexrad-level3/TLX_N0B_2026_07_20_16_30_55
    fetched: 2026-07-20T16:36:04Z

VCP 35, product_code 153, elevation_num 1.

## n1b_tlx.nids

NEXRAD Level III N1B (Super Resolution Base Reflectivity at the third tilt,
product code 153), site TLX (Oklahoma City, OK), the tilt-3 key of the
reflectivity catalogue (issue #47):

    source: s3://unidata-nexrad-level3/TLX_N1B_2026_12_12_03_35_40
    fetched: 2026-12-12T03:41Z
    sha256: 02e66be1818fa8ac1864a36c3085f6841237ec4f6fa8ead052c646ef67d9ed1c

VCP 35, product_code 153, elevation 1.3°. 65 KiB.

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
serves. A lone `-S` is not: discovery refuses that set (`headerOnly` in
`internal/source/level2`, from the Python service's `has_started_only`)
because it decodes to a fraction of a sweep or fails outright.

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
why the sweep-selection rule (`internal/nexrad/archive2/select.go`) is
explicit rather than `index 0`.

## TLX_N0B.nids

- `TLX_N0B.nids` is `smoke_l3.nids` above. The container's `smoke_render`
  readiness check needs it inside the image, where `.dockerignore` excludes
  this directory, so `internal/readiness/smokedata/` embeds a copy of it and
  of `smoke_l2.bin`.

## Measured GeoJSON payloads

Measured 2026-09-20 with the Python service (Py-ART 2.2.5, geojsoncontour
0.5.1), default `GEOJSON_DECIMATE=1` and default dBZ levels (5:80:5). Both are
single-digit to low-double-digit megabytes and well under `MAX_PAYLOAD_BYTES`
(64 MiB), so L2 -> GeoJSON is not dramatically larger than the L3 path.

| Scan                        | Payload size  | Features |
|------------------------------|--------------:|---------:|
| L2 KATX (base_reflectivity) |  3,881,151 B  |       13 |
| L3 TLX N0B                  | 11,918,580 B  |        7 |

## l2_storm.bin

NEXRAD Level II, site KIND, volume 20261129-210704, complete
(73 chunks, 11238949 bytes), concatenated in chunk order as
the Python service's `Level2Source.download` did. Chosen by the reference
tooling's `capture_fixtures.py storm` (at `v0.1.0`):
the site with the most unmasked gates >= 30 dBZ (125834) in its newest complete
volume, after the 230 km clip and the default clutter filter, out of
157 sites with a complete volume.

    fetched: 2026-11-29T21:31:59Z
    source keys:
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-001-S
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-002-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-003-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-004-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-005-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-006-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-007-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-008-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-009-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-010-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-011-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-012-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-013-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-014-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-015-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-016-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-017-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-018-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-019-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-020-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-021-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-022-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-023-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-024-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-025-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-026-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-027-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-028-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-029-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-030-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-031-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-032-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-033-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-034-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-035-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-036-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-037-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-038-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-039-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-040-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-041-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-042-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-043-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-044-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-045-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-046-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-047-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-048-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-049-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-050-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-051-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-052-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-053-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-054-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-055-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-056-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-057-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-058-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-059-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-060-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-061-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-062-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-063-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-064-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-065-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-066-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-067-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-068-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-069-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-070-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-071-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-072-I
            s3://unidata-nexrad-level2-chunks/KIND/372/20261129-210704-073-E

The source keys are dead within hours (ring buffer); verify by sha256:

    sha256: e8d99fedc7c821421d0ca727659e31ed2bb87fc22c21f0c73214748ec660c67c

NOAA public-domain data.

## l2_progress.bin

NEXRAD Level II, site KIND, volume 20261129-213144: only the first
5 chunks (the `-S` chunk plus four `-I`), the shape an in-progress
volume has 20-25 s after it starts (the volume had 39 chunks in all).
Produced by the reference tooling's `capture_fixtures.py progress --site KIND`
(at `v0.1.0`).

    fetched: 2026-11-29T21:34:44Z
    source keys:
            s3://unidata-nexrad-level2-chunks/KIND/376/20261129-213144-001-S
            s3://unidata-nexrad-level2-chunks/KIND/376/20261129-213144-002-I
            s3://unidata-nexrad-level2-chunks/KIND/376/20261129-213144-003-I
            s3://unidata-nexrad-level2-chunks/KIND/376/20261129-213144-004-I
            s3://unidata-nexrad-level2-chunks/KIND/376/20261129-213144-005-I

    sha256: a33e4b485b165ebff505c68bd77bc2abfeb0a4961bf659da22ff9192557e4e05

NOAA public-domain data.

## n0q_2022.nids

NEXRAD Level III N0Q (1 km reflectivity, product code 94), site TLX, the
2022 object kept in the bucket:

    source: s3://unidata-nexrad-level3/TLX_N0Q_2022_09_08_13_26_57
    fetched: 2026-11-29T21:34:49Z
    sha256: 87141d6fa97a93710214fec7e97e9d7710b10c357c87fc0dcf2a8d926aba8b93

NOAA public-domain data.

## nst_ewx.nids, nst_lsx.nids and nst_atx_empty.nids

NEXRAD Level III NST (Storm Tracking Information, product code 58), not
compressed, used by the storm-track overlay (issue #49):

    nst_ewx.nids
    source: s3://unidata-nexrad-level3/EWX_NST_2026_12_11_20_16_44
    fetched: 2026-12-12T03:41Z
    sha256: bfd56721d8f7464be81696581b59f557e20bab808c481c5d71b276f9c08d8ae2

    nst_lsx.nids
    source: s3://unidata-nexrad-level3/LSX_NST_2025_05_16_19_49_43
    fetched: 2026-12-12T03:45Z
    sha256: 78f215fdecf873fb56f2514287525e3bdd7b0552e76b0eb564580cf1a255abbc

    nst_atx_empty.nids
    source: s3://unidata-nexrad-level3/ATX_NST_2026_12_12_03_49_33
    fetched: 2026-12-12T03:57Z
    sha256: e2b1708b86394c961e7205084a4690f8a24dc9ef45c3e73d9953f89f15f3c1e2

ATX is a volume with no storm cells: its symbology offset is 0 and the
file holds only the text blocks, so it decodes to no cells.
EWX (VCP 215, volume 23) has 6 cells: forecasts of 4 and 2 steps, and a NEW
cell (E1). LSX (VCP 212, volume 29, the 2025-05-16 outbreak) has 36 cells,
among them a past track with no forecast (E3) and four NEW cells. Its tabular
block lists only 34 of them: K3 and V1 are missing, which is why the decoder
reads the symbology block. `nids.TestDecodeNSTMatchesTabularAzRan` checks
every decoded position against the tabular AZ/RAN.

NOAA public-domain data.

## ../discovery/listing-20261129.json.gz

The chunks bucket's full listing (every site's delimiter LIST plus a LIST of every
populated slot), captured 2026-11-29 by the reference tooling's
`capture_listing.py` (at `v0.1.0`) in about 18 minutes: 163 sites, 64,888
populated slots, 985,320 bytes (not trimmed). Format: the script's docstring,
and the reader in `internal/source/level2/listing_test.go`.

## hgx_n0g.nids, hgx_n0c.nids, hgx_n0x.nids

NEXRAD Level III products of one volume scan, site HGX (Houston/Galveston,
TX), elevation 0.5°, for issue #48: super-resolution base velocity (N0G,
product code 154), correlation coefficient (N0C, code 161) and differential
reflectivity (N0X, code 159). Fetched unmodified from the public bucket:

    source: s3://unidata-nexrad-level3/HGX_N0G_2026_12_12_03_43_25
            s3://unidata-nexrad-level3/HGX_N0C_2026_12_12_03_43_25
            s3://unidata-nexrad-level3/HGX_N0X_2026_12_12_03_43_25
    fetched: 2026-12-12T03:44:52Z to 03:44:53Z

    sha256: de6db2d8631040929a9511cbefbb987f214672f0bc7177829b499eb1a4e98e45  hgx_n0g.nids
            737d69bf816a1bd981741c8950d90c12b6be9617b6adb55b71719ef210b652c0  hgx_n0c.nids
            0f12afbd0ae8ef45ac92368155193a1ddbf4f76358c86b15d04e8868c9a65caa  hgx_n0x.nids

The decoder tests compare them with Py-ART 2.x `read_nexrad_level3` (run with
`uvx --with arm-pyart`, 2026-12-12): shape, gate spacing, elevation, and the
count, extremes and sum of the unmasked gates. The Level II product tests read
`l2_storm.bin` and compare with Py-ART's `read_nexrad_archive` of it: velocity
from sweep 1 (the Doppler cut), and differential reflectivity and correlation
coefficient from sweep 0 (the surveillance cut).

NOAA public-domain data.

## probsevere_v3_20260617_220241_ilx.json

NOAA/CIMSS ProbSevere v3 (MRMS), the national file of 2026-06-17 22:02:41
UTC, cut to the 26 objects whose mean position (`MLAT`, `MLON`) lies between
38.0 and 42.5 °N and 93 and 86 °W, around KILX (issue #50):

    source: s3://noaa-mrms-pds/ProbSevere/20260617/MRMS_PROBSEVERE_20260617_220241.json
    fetched: 2026-12-12T07:17Z
    sha256 (whole file): 1d225fff8e3f67f3bba83bc6a3720396ac573fe642451471110e9f159e4171d9
    cut: jq -c '.features |= map(select(((.properties.MLAT|tonumber) > 38.0) and ((.properties.MLAT|tonumber) < 42.5) and ((.properties.MLON|tonumber) > -93) and ((.properties.MLON|tonumber) < -86)))'

Values are unchanged; jq only re-serialises the JSON. Object 502517 near
Decatur is ProbSevere 94, ProbHail 89, ProbWind 86, ProbTor 59. 75 KiB.

## probsevere_v3_20261212_071436.json

ProbSevere v3, the whole live national file of 2026-12-12 07:14:36 UTC: 11
objects, every probability 0–1% (a quiet December night):

    source: s3://noaa-mrms-pds/ProbSevere/20261212/MRMS_PROBSEVERE_20261212_071436.json
    fetched: 2026-12-12T07:17Z
    sha256 (as fetched): 15e451371e009291970d93ae5e90b67f16c1d109fe79c8edcfc962fe65106d68
    cut: jq -c . (re-serialised only)

## probsevere_v2_20250516_000040.json

ProbSevere v2 (before v3 became operational in August 2025), the national
file of 2025-05-16 00:00:40 UTC, cut to its first 3 objects. Its `product` is
`ProbSevere` and its properties have no `ProbSevere` member; the `models`
member is the same as v3's:

    source: s3://noaa-mrms-pds/ProbSevere/20250516/MRMS_PROBSEVERE_20250516_000040.json
    fetched: 2026-12-12T08:13Z
    sha256 (whole file): 29c3ea64536d7bf906ca05253acf9c974d7b1d2b4f010ecda55f3ac04b645aea
    cut: jq -c '.features |= .[0:3]'
