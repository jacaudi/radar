"""Capture the Level II / Level III fixtures the Go port tests against.

Run from service/ so the service's own sources are importable:

    UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python \
      uv run --frozen --with pyproj==3.7.1 python -I ../tools/reference/capture_fixtures.py storm
    ... capture_fixtures.py progress --site KXXX
    ... capture_fixtures.py n0q

Modes:
  storm     Pick the site whose newest complete volume has the most unmasked gates
            >= 30 dBZ (after the 230 km clip and the PNG clutter filter), write its
            chunks to testdata/fixtures/l2_storm.bin.
  progress  Write the first five chunks of the site's newest volume (S + 4 I) to
            testdata/fixtures/l2_progress.bin: what an in-progress volume looks like
            20-25 s after it starts.
  n0q       Download the 2022 N0Q object to testdata/fixtures/n0q_2022.nids.

Each mode appends its provenance to testdata/fixtures/PROVENANCE.md.
"""

from __future__ import annotations

import argparse
import datetime as dt
import hashlib
import itertools
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import boto3
import numpy as np
import pyproj
from botocore import UNSIGNED
from botocore.config import Config as BotocoreConfig

from radar_service.config import Config
from radar_service.model import ScanRef
from radar_service.rangeclip import clip_to_range
from radar_service.renderers.clutter import build_clutter_filter
from radar_service.renderers.style import RenderStyle
from radar_service.sites import all_sites, resolve
from radar_service.sources.level2 import Level2Source

assert pyproj.__version__ == "3.7.1", pyproj.__version__  # noqa: S101

ROOT = Path(__file__).resolve().parents[2]
FIXTURES = ROOT / "testdata" / "fixtures"
PROVENANCE = FIXTURES / "PROVENANCE.md"
PRODUCT = "base_reflectivity"
N0Q_KEY = "TLX_N0Q_2022_09_08_13_26_57"
PROGRESS_CHUNKS = 5
STORM_DBZ = 30.0


def now_utc() -> str:
    return dt.datetime.now(dt.UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def l2_source() -> Level2Source:
    cfg = Config()
    return Level2Source(bucket=cfg.s3_bucket_l2, region=cfg.aws_region)


def append_provenance(text: str) -> None:
    with PROVENANCE.open("a", encoding="utf-8") as f:
        f.write("\n" + text.strip("\n") + "\n")


def newest_complete(src: Level2Source, icao: str) -> ScanRef | None:
    site = resolve(icao)
    assert site is not None, icao  # noqa: S101
    complete = [r for r in src.history(site, PRODUCT, 3) if r.complete]
    return complete[-1] if complete else None


def storm_count(src: Level2Source, ref: ScanRef) -> tuple[int, bytes]:
    raw = src.download(ref)
    scan = src.decode(raw, ref)
    clip_to_range(scan, 230.0)
    gf = build_clutter_filter(scan.radar, RenderStyle(), "reflectivity")
    data = np.ma.filled(scan.radar.fields["reflectivity"]["data"].astype(np.float64), np.nan)
    keep = ~np.asarray(gf.gate_excluded)
    with np.errstate(invalid="ignore"):
        return int(np.count_nonzero(keep & (data >= STORM_DBZ))), raw


def mode_storm() -> None:
    src = l2_source()
    sites = all_sites()
    t0 = time.time()

    counter = itertools.count(1)

    def discover(site):  # type: ignore[no-untyped-def]
        try:
            refs = [r for r in src.history(site, PRODUCT, 3) if r.complete]
        except Exception as exc:
            print(f"discover {site.icao}: skipped: {exc!r}", flush=True)
            return site, None
        done = next(counter)
        print(f"discover {done}/{len(sites)} {site.icao}: {len(refs)} complete", flush=True)
        return site, refs[-1] if refs else None

    with ThreadPoolExecutor(8) as pool:
        found = [(s, r) for s, r in pool.map(discover, sites) if r is not None]
    print(f"phase 1 done in {time.time() - t0:.0f}s: {len(found)} candidates", flush=True)

    best: tuple[int, ScanRef, bytes] | None = None
    for i, (site, ref) in enumerate(found, 1):
        try:
            count, raw = storm_count(src, ref)
        except Exception as exc:
            print(f"[{i}/{len(found)}] {site.icao}: skipped: {exc!r}", flush=True)
            continue
        print(f"[{i}/{len(found)}] {site.icao} {ref.identity}: {count} gates >= 30 dBZ", flush=True)
        if best is None or count > best[0]:
            best = (count, ref, raw)
        del raw
    assert best is not None, "no site decoded"  # noqa: S101

    count, ref, raw = best
    data = raw
    out = FIXTURES / "l2_storm.bin"
    out.write_bytes(data)
    print(f"STORM SITE {ref.site.icao} stamp {ref.identity} count {count}")
    print(f"wrote {out} ({len(data)} bytes, {len(ref.locator)} chunks)")
    keys = "\n".join(f"            s3://{src.bucket}/{k}" for k in ref.locator)
    append_provenance(
        f"""## l2_storm.bin

NEXRAD Level II, site {ref.site.icao}, volume {ref.identity}, complete
({len(ref.locator)} chunks, {len(data)} bytes), concatenated in chunk order as
`Level2Source.download` does. Chosen by `tools/reference/capture_fixtures.py storm`:
the site with the most unmasked gates >= 30 dBZ ({count}) in its newest complete
volume, after the 230 km clip and the default clutter filter, out of
{len(found)} sites with a complete volume.

    fetched: {now_utc()}
    source keys:
{keys}

The source keys are dead within hours (ring buffer); verify by sha256:

    sha256: {hashlib.sha256(data).hexdigest()}

NOAA public-domain data."""
    )


def mode_progress(icao: str) -> None:
    src = l2_source()
    site = resolve(icao)
    assert site is not None, icao  # noqa: S101
    refs = src.history(site, PRODUCT, 3)
    ref = refs[-1]
    if len(ref.locator) < PROGRESS_CHUNKS:
        ref = refs[-2]
    assert len(ref.locator) >= PROGRESS_CHUNKS, ref.locator  # noqa: S101
    keys = ref.locator[:PROGRESS_CHUNKS]
    data = b"".join(src._client.get_object(Bucket=src.bucket, Key=k)["Body"].read() for k in keys)
    out = FIXTURES / "l2_progress.bin"
    out.write_bytes(data)
    print(f"wrote {out} ({len(data)} bytes, {len(keys)} of {len(ref.locator)} chunks)")
    listing = "\n".join(f"            s3://{src.bucket}/{k}" for k in keys)
    append_provenance(
        f"""## l2_progress.bin

NEXRAD Level II, site {ref.site.icao}, volume {ref.identity}: only the first
{PROGRESS_CHUNKS} chunks (the `-S` chunk plus four `-I`), the shape an in-progress
volume has 20-25 s after it starts (the volume had {len(ref.locator)} chunks in all).
Produced by `tools/reference/capture_fixtures.py progress --site {ref.site.icao}`.

    fetched: {now_utc()}
    source keys:
{listing}

    sha256: {hashlib.sha256(data).hexdigest()}

NOAA public-domain data."""
    )


def mode_n0q() -> None:
    cfg = Config()
    client = boto3.client(
        "s3",
        region_name=cfg.aws_region,
        config=BotocoreConfig(signature_version=UNSIGNED),
    )
    data = client.get_object(Bucket=cfg.s3_bucket_l3, Key=N0Q_KEY)["Body"].read()
    out = FIXTURES / "n0q_2022.nids"
    out.write_bytes(data)
    print(f"wrote {out} ({len(data)} bytes)")
    append_provenance(
        f"""## n0q_2022.nids

NEXRAD Level III N0Q (1 km reflectivity, product code 94), site TLX, the
2022 object kept in the bucket:

    source: s3://{cfg.s3_bucket_l3}/{N0Q_KEY}
    fetched: {now_utc()}
    sha256: {hashlib.sha256(data).hexdigest()}

NOAA public-domain data."""
    )


def main() -> None:
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = p.add_subparsers(dest="mode", required=True)
    sub.add_parser("storm")
    pp = sub.add_parser("progress")
    pp.add_argument("--site", required=True)
    sub.add_parser("n0q")
    args = p.parse_args()
    FIXTURES.mkdir(parents=True, exist_ok=True)
    if args.mode == "storm":
        mode_storm()
    elif args.mode == "progress":
        mode_progress(args.site)
    else:
        mode_n0q()


if __name__ == "__main__":
    sys.exit(main())
