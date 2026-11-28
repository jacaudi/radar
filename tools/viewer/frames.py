#!/usr/bin/env python3
"""Build the viewer's frame set: N consecutive scans as GeoJSON, plus a manifest.

Two sources, one manifest format:

  --from http://localhost:8080   fetch over HTTP from a running container.
                                 This is what `task smoke` uses: it exercises
                                 the real wire contract, so a broken route,
                                 envelope or media type fails the smoke test.

  (default)                      render in-process via the library, using the
                                 public Source.history() API. Faster, and the
                                 only way to get more than the freshest scan,
                                 because the v1 API serves latest() only.

Usage:
    uv run python tools/viewer/frames.py --site KSGF --frames 20
    uv run python tools/viewer/frames.py --site KSGF --frames 1 --from http://localhost:8080
"""

from __future__ import annotations

import argparse
import json
import pathlib
import sys
import time
import urllib.request

DEFAULT_OUT = pathlib.Path(__file__).parent / "frames"


def _manifest_entry(name: str, scan_time: str, bbox, complete: bool) -> dict:
    return {"file": name, "time": scan_time, "bbox": bbox, "complete": complete}


def from_service(base_url: str, site: str, out: pathlib.Path) -> list[dict]:
    """One frame, fetched the way any client would fetch it."""
    url = f"{base_url.rstrip('/')}/v1/scan/{site}?source=l3&format=geojson"
    with urllib.request.urlopen(url, timeout=180) as resp:  # noqa: S310 - operator-supplied URL
        if resp.status != 200:
            raise SystemExit(f"{url} returned {resp.status}")
        media_type = resp.headers.get("content-type", "")
        if media_type != "application/geo+json":
            raise SystemExit(f"expected application/geo+json, got {media_type!r}")
        body = resp.read()
        header = json.loads(resp.headers["X-Radar-Metadata"])

    (out / "f00.geojson").write_bytes(body)
    print(f"  fetched {len(body) / 1e6:.1f} MB from {base_url} ({header['scan_time']})")
    return [_manifest_entry("f00.geojson", header["scan_time"], header["bbox"], header["complete"])]


def in_process(site_code: str, frames: int, out: pathlib.Path) -> list[dict]:
    """N consecutive scans, rendered locally through the public library API."""
    from radar_service.config import Config
    from radar_service.model import RenderOptions
    from radar_service.rangeclip import clip_to_range
    from radar_service.renderers import get_renderer
    from radar_service.sites import resolve
    from radar_service.sources.level2 import Level2Source

    site = resolve(site_code)
    if site is None:
        raise SystemExit(f"unknown site {site_code!r}")

    cfg = Config()
    src = Level2Source(bucket=cfg.s3_bucket_l2, region=cfg.aws_region)
    refs = src.history(site, src.default_product, frames)
    if not refs:
        raise SystemExit(f"no recent volumes for {site.code}")
    print(f"  {len(refs)} volumes from Source.history()")

    renderer, opts, manifest = get_renderer("geojson"), RenderOptions(), []
    for i, ref in enumerate(refs):
        t0 = time.monotonic()
        scan = src.decode(src.download(ref), ref)
        # The service layer does this between decode and render; a tool
        # driving the renderer directly has to do it too, or it renders a
        # wider extent than the API would ever return.
        clip_to_range(scan, cfg.range_limit_km)
        result = renderer.render(scan, opts, cfg)
        name = f"f{i:02d}.geojson"
        (out / name).write_bytes(result.payload)
        manifest.append(
            _manifest_entry(
                name,
                ref.scan_time.strftime("%Y-%m-%dT%H:%M:%SZ"),
                result.bbox,
                ref.complete,
            )
        )
        print(
            f"  {i:2d}  {ref.scan_time:%H:%M:%S}Z  "
            f"{len(result.payload) / 1e6:5.2f} MB  {time.monotonic() - t0:4.1f}s"
        )
    return manifest


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--site", default="KSGF")
    ap.add_argument("--frames", type=int, default=20)
    ap.add_argument("--from", dest="base_url", default=None, help="fetch from a running service")
    ap.add_argument("--out", type=pathlib.Path, default=DEFAULT_OUT)
    args = ap.parse_args()

    from radar_service.sites import resolve

    site = resolve(args.site)
    if site is None:
        raise SystemExit(f"unknown site {args.site!r}")

    args.out.mkdir(parents=True, exist_ok=True)
    for stale in args.out.glob("*.geojson"):
        stale.unlink()

    if args.base_url:
        manifest = from_service(args.base_url, args.site, args.out)
    else:
        manifest = in_process(args.site, args.frames, args.out)

    (args.out / "frames.json").write_text(
        json.dumps(
            {
                "site": site.code,
                "icao": site.icao,
                "lat": site.lat,
                "lon": site.lon,
                "frames": manifest,
            },
            indent=1,
        )
    )
    total = sum(f.stat().st_size for f in args.out.glob("*.geojson"))
    print(f"\n{len(manifest)} frame(s), {total / 1e6:.1f} MB -> {args.out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
