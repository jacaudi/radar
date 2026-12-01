"""Capture the Level II chunks bucket's listing, for every site, as a compact JSON.

Run from service/:

    UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python \
      uv run --frozen --with pyproj==3.7.1 python -I ../tools/reference/capture_listing.py

For every site: the delimiter LIST (`{ICAO}/`, raw CommonPrefixes in received order),
then a LIST of every populated slot (32 concurrent per site, sites sequential).
Output `testdata/discovery/listing-<YYYYMMDD>.json.gz`:

    {"captured": <unix s>,
     "sites": {ICAO: {"prefixes": [raw CommonPrefixes],
                      "t": <unix s when this site's slot LISTs finished>,
                      "slots": {slot: {"s": winning stamp,
                                       "c": chunk types of the winning stamp, e.g. "SIIIE",
                                       "n": winning chunk numbers,
                                       "m": max LastModified of the winning chunks (unix s),
                                       "o": [other stamps in the slot]}}}}}

The winning stamp is the largest stamp in the slot, the rule `Level2Source.history`
applies (`stamp_of` on the key-sorted entries). A fake lister can rebuild keys as
`{ICAO}/{slot}/{stamp}-{NNN:03d}-{T}` from `n`/`c` (LastModified = `m`) and one
`{ICAO}/{slot}/{stamp}-001-I` per other stamp (LastModified = `m - 3600`).

If the file would exceed 30 MB, only slots whose winning stamp is within 3 days of
the site's `t` are stored, and the run says so.
"""

from __future__ import annotations

import gzip
import json
import re
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from datetime import UTC, datetime
from pathlib import Path

import boto3
import pyproj
from botocore import UNSIGNED
from botocore.config import Config as BotocoreConfig

from radar_service.config import Config
from radar_service.sites import all_sites

assert pyproj.__version__ == "3.7.1", pyproj.__version__  # noqa: S101

ROOT = Path(__file__).resolve().parents[2]
OUT_DIR = ROOT / "testdata" / "discovery"
SLOT_WORKERS = 32
MAX_BYTES = 30 * 1024 * 1024
KEY_RE = re.compile(
    r"^(?P<icao>[A-Z0-9]{4})/(?P<slot>\d+)/(?P<stamp>\d{8}-\d{6})-(?P<n>\d{3})-(?P<t>[SIE])$"
)


def list_all(client, bucket: str, **kw) -> tuple[list[str], list[tuple[str, datetime]]]:  # type: ignore[no-untyped-def]
    prefixes: list[str] = []
    entries: list[tuple[str, datetime]] = []
    for page in client.get_paginator("list_objects_v2").paginate(Bucket=bucket, **kw):
        prefixes += [p["Prefix"] for p in page.get("CommonPrefixes", [])]
        entries += [(o["Key"], o["LastModified"]) for o in page.get("Contents", [])]
    return prefixes, entries


def slot_record(entries: list[tuple[str, datetime]]) -> dict:  # type: ignore[type-arg]
    parsed = []
    for key, modified in entries:
        m = KEY_RE.match(key)
        if m is None:
            raise ValueError(f"unexpected key shape: {key!r}")
        parsed.append((key, m["stamp"], int(m["n"]), m["t"], modified))
    parsed.sort(key=lambda p: p[0])
    stamp = parsed[-1][1]
    winning = [p for p in parsed if p[1] == stamp]
    return {
        "s": stamp,
        "c": "".join(p[3] for p in winning),
        "n": [p[2] for p in winning],
        "m": int(max(p[4] for p in winning).timestamp()),
        "o": sorted({p[1] for p in parsed if p[1] != stamp}),
    }


def capture_site(client, bucket: str, icao: str) -> dict:  # type: ignore[no-untyped-def,type-arg]
    prefixes, _ = list_all(client, bucket, Prefix=f"{icao}/", Delimiter="/")
    slots_by_prefix = {p: p.split("/")[1] for p in prefixes}

    def one(prefix: str) -> tuple[str, dict]:  # type: ignore[type-arg]
        _, entries = list_all(client, bucket, Prefix=prefix)
        return slots_by_prefix[prefix], slot_record(entries) if entries else {}

    with ThreadPoolExecutor(SLOT_WORKERS) as pool:
        results = list(pool.map(one, prefixes))
    return {
        "prefixes": prefixes,
        "t": int(time.time()),
        "slots": {slot: rec for slot, rec in results if rec},
    }


def trim(sites: dict) -> dict:  # type: ignore[type-arg]
    for rec in sites.values():
        cutoff = rec["t"] - 3 * 86400
        rec["slots"] = {
            slot: s
            for slot, s in rec["slots"].items()
            if datetime.strptime(s["s"], "%Y%m%d-%H%M%S").replace(tzinfo=UTC).timestamp() >= cutoff
        }
    return sites


def main() -> int:
    cfg = Config()
    client = boto3.client(
        "s3",
        region_name=cfg.aws_region,
        config=BotocoreConfig(
            signature_version=UNSIGNED,
            max_pool_connections=SLOT_WORKERS + 8,
            retries={"max_attempts": 10, "mode": "standard"},
        ),
    )
    captured = int(time.time())
    sites: dict[str, dict] = {}  # type: ignore[type-arg]
    failed: list[str] = []
    started = time.time()
    icaos = [s.icao for s in all_sites()]
    for i, icao in enumerate(icaos, 1):
        try:
            sites[icao] = capture_site(client, cfg.s3_bucket_l2, icao)
        except Exception as exc:
            print(f"[{i}/{len(icaos)}] {icao}: FAILED, retry at end: {exc!r}", flush=True)
            failed.append(icao)
            continue
        rec = sites[icao]
        print(
            f"[{i}/{len(icaos)}] {icao}: {len(rec['prefixes'])} prefixes, "
            f"{len(rec['slots'])} populated, {time.time() - started:.0f}s elapsed",
            flush=True,
        )
    still: list[str] = []
    for icao in failed:
        try:
            sites[icao] = capture_site(client, cfg.s3_bucket_l2, icao)
            print(f"retry {icao}: ok", flush=True)
        except Exception as exc:
            print(f"retry {icao}: FAILED again: {exc!r}", flush=True)
            still.append(icao)
    if still:
        print(f"failed sites: {', '.join(still)}", file=sys.stderr)
        return 1

    sites = {icao: sites[icao] for icao in icaos}
    doc = {"captured": captured, "sites": sites}
    blob = gzip.compress(json.dumps(doc, separators=(",", ":")).encode(), mtime=0)
    trimmed = False
    if len(blob) > MAX_BYTES:
        doc["sites"] = trim(sites)
        blob = gzip.compress(json.dumps(doc, separators=(",", ":")).encode(), mtime=0)
        trimmed = True
    OUT_DIR.mkdir(parents=True, exist_ok=True)
    out = OUT_DIR / f"listing-{datetime.fromtimestamp(captured, UTC):%Y%m%d}.json.gz"
    out.write_bytes(blob)
    total_slots = sum(len(r["slots"]) for r in doc["sites"].values())
    print(
        f"wrote {out} ({len(blob)} bytes, {len(sites)} sites, {total_slots} slots, "
        f"trimmed to 3 days: {trimmed}, {time.time() - started:.0f}s)"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
