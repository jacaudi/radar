"""Time the Python service's four cache-miss stages on the pinned scans.

The counterpart of `radar-perf measure`: it prints the same benchmark lines
(`BenchmarkMiss/<source>-<format>/<stage> 1 <ns> ns/op`) for the same four
source x format pairs, on the same recorded bytes (testdata/perf/), so
`go tool benchstat` can compare the two files.

Stages (identical on both sides):
  discovery  latest-scan search against live storage
  download   fetch the pinned scan's objects from live storage
  decode     pinned bytes -> decoded sweep
  render     range clip + clutter mask + renderer (the Python renderer builds its
             own clutter filter, so clip_to_range + renderer.render is the whole stage)

Run from service/ under uv (see taskfile.yml, perf:python):

    UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python \
      uv run --frozen python -I ../tools/reference/perf_python.py --runs 10
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import platform
import sys
import time
import warnings
from collections.abc import Callable
from pathlib import Path
from typing import Any

warnings.filterwarnings("ignore")

import matplotlib  # noqa: E402

matplotlib.use("Agg")

from radar_service.config import Config  # noqa: E402
from radar_service.model import RenderOptions, ScanRef  # noqa: E402
from radar_service.rangeclip import clip_to_range  # noqa: E402
from radar_service.renderers.geojson import GeoJsonRenderer  # noqa: E402
from radar_service.renderers.png import PngRenderer  # noqa: E402
from radar_service.sites import resolve  # noqa: E402
from radar_service.sources.level2 import Level2Source  # noqa: E402
from radar_service.sources.level3 import Level3Source  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
DEFAULT_DIR = ROOT / "testdata" / "perf"
GOARCH = {"aarch64": "arm64", "x86_64": "amd64"}


def load_ref(entry: dict[str, Any]) -> ScanRef:
    site = resolve(entry["site"])
    if site is None:
        raise SystemExit(f"refs.json names unknown site {entry['site']!r}")
    return ScanRef(
        source=entry["source"],
        site=site,
        product=entry["product"],
        requested_product=entry["requested_product"],
        identity=entry["identity"],
        scan_time=dt.datetime.fromisoformat(entry["scan_time"]),
        uploaded_at=dt.datetime.fromisoformat(entry["uploaded_at"]),
        complete=entry["complete"],
        locator=tuple(entry["locator"]),
    )


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--runs", type=int, default=10, help="timed repetitions of every stage")
    parser.add_argument("--dir", type=Path, default=DEFAULT_DIR, help="the pinned scans")
    args = parser.parse_args()
    if args.runs < 1:
        parser.error(f"--runs must be at least 1, got {args.runs}")

    cfg = Config.from_env()
    refs = json.loads((args.dir / "refs.json").read_text())
    pinned = {
        "l2": (
            Level2Source(bucket=cfg.s3_bucket_l2, region=cfg.aws_region),
            load_ref(refs["l2"]),
            (args.dir / "l2.bin").read_bytes(),
        ),
        "l3": (
            Level3Source(bucket=cfg.s3_bucket_l3, region=cfg.aws_region),
            load_ref(refs["l3"]),
            (args.dir / "l3.nids").read_bytes(),
        ),
    }
    renderers = {"png": PngRenderer(), "geojson": GeoJsonRenderer()}
    opts = RenderOptions()

    def render(fmt: str, scan: Any) -> None:
        clip_to_range(scan, cfg.range_limit_km)
        renderers[fmt].render(scan, opts, cfg)

    def timed(name: str, fn: Callable[[], object]) -> None:
        start = time.perf_counter_ns()
        fn()
        print(f"BenchmarkMiss/{name} 1 {time.perf_counter_ns() - start} ns/op", flush=True)

    pairs = [(s, f) for s in pinned for f in renderers]
    # One untimed pass per pair first: a long-lived service pays first-use costs
    # (imports, basemap and font caches) once, and so does the Go side.
    for source, fmt in pairs:
        src, ref, raw = pinned[source]
        render(fmt, src.decode(raw, ref))

    machine = platform.machine()
    print(f"goos: {sys.platform}\ngoarch: {GOARCH.get(machine, machine)}", flush=True)
    for _ in range(args.runs):
        for source, fmt in pairs:
            src, ref, raw = pinned[source]
            name = f"{source}-{fmt}"
            site, product = ref.site, ref.requested_product
            timed(f"{name}/discovery", lambda s=src, st=site, p=product: s.latest(st, p))
            timed(f"{name}/download", lambda s=src, r=ref: s.download(r))
            timed(f"{name}/decode", lambda s=src, r=ref, b=raw: s.decode(b, r))
            # Decoded afresh and untimed: the range clip edits the sweep in place.
            scan = src.decode(raw, ref)
            timed(f"{name}/render", lambda sc=scan, f=fmt: render(f, sc))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
