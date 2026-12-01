"""Write the Python reference data every Go parity test compares against.

Run from service/:

    UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python \
      uv run --frozen --with pyproj==3.7.1 python -I ../tools/reference/references.py

Per reference id, `testdata/reference/<id>/`:
  decoded.json                         the service's own decode of the selected sweep
  ref.f32.gz, rho.f32.gz               rays x gates float32 LE, NaN where masked (UNCLIPPED)
  az.f64, el.f64, range.f64            float64 LE (UNCLIPPED)
  mask_png.u8.gz, mask_geojson.u8.gz   gate_excluded after clip_to_range(230), min_dbz 15 / 20
  python.geojson.gz, bands.json        the GeoJSON renderer after the clip, and per-band areas
  placement.f64.gz, placement.json     katx only: gate-edge X,Y of sweep 6 in the LCC plane
`--bands-only` recomputes bands.json from the committed python.geojson.gz and decoded.json.
Once: lcc_grid.f64.gz, nwsref.json, nwsref_hex.json, metrics_python.txt, python_png/{katx,tlx-n0b,l2-storm}.png.
"""

from __future__ import annotations

import gzip
import io
import json
import sys
import tempfile
import warnings
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

warnings.filterwarnings("ignore")

import cartopy.crs as ccrs  # noqa: E402
import matplotlib  # noqa: E402
import numpy as np  # noqa: E402
import pyart  # noqa: E402
import pyproj  # noqa: E402
from fastapi.testclient import TestClient  # noqa: E402
from pyart.io.nexrad_level3 import NEXRADLevel3File  # noqa: E402

from radar_service.app import build_app  # noqa: E402
from radar_service.config import Config  # noqa: E402
from radar_service.metrics import register_observables, shared_metrics  # noqa: E402
from radar_service.model import DecodedScan, Metadata, RenderOptions, ScanRef, iso_z  # noqa: E402
from radar_service.rangeclip import clip_to_range  # noqa: E402
from radar_service.readiness.monitor import ReadinessMonitor  # noqa: E402
from radar_service.renderers.clutter import build_clutter_filter  # noqa: E402
from radar_service.renderers.geojson import GeoJsonRenderer  # noqa: E402
from radar_service.renderers.png import render_base_reflectivity  # noqa: E402
from radar_service.renderers.style import RenderStyle  # noqa: E402
from radar_service.renderqueue import RenderQueue  # noqa: E402
from radar_service.service import ScanResponse  # noqa: E402
from radar_service.sites import all_sites, resolve  # noqa: E402
from radar_service.sources.level2 import Level2Source, select_sweep  # noqa: E402
from radar_service.sources.level3 import Level3Source  # noqa: E402

matplotlib.use("Agg")
assert pyproj.__version__ == "3.7.1", pyproj.__version__  # noqa: S101

ROOT = Path(__file__).resolve().parents[2]
FIXTURES = ROOT / "testdata" / "fixtures"
REF = ROOT / "testdata" / "reference"
WHEN = datetime(2026, 1, 1, tzinfo=UTC)
CLIP_KM = 230.0
PNG_IDS = {"katx", "tlx-n0b", "l2-storm"}

# id -> (fixture file, kind, product, complete)
IDS: dict[str, tuple[str, str, str, bool]] = {
    "katx": ("KATX_test.ar2v.gz", "l2", "base_reflectivity", True),
    "ktlx-smoke": ("smoke_l2.bin", "l2", "base_reflectivity", False),
    "l2-storm": ("l2_storm.bin", "l2", "base_reflectivity", True),
    "l2-progress": ("l2_progress.bin", "l2", "base_reflectivity", False),
    "tlx-n0b": ("smoke_l3.nids", "l3", "N0B", True),
    "n0q-2022": ("n0q_2022.nids", "l3", "N0Q", True),
}


def gz_write(path: Path, data: bytes) -> None:
    path.write_bytes(gzip.compress(data, compresslevel=9, mtime=0))


def f32(field: Any) -> np.ndarray[Any, Any]:
    return np.ma.filled(np.ma.asarray(field).astype("float32"), np.nan).astype("<f4")


def ref_for(kind: str, icao_or_code: str, product: str, complete: bool) -> ScanRef:
    site = resolve(icao_or_code)
    assert site is not None, icao_or_code  # noqa: S101
    return ScanRef(
        source=kind,
        site=site,
        product=product,
        requested_product=product,
        identity="x",
        scan_time=WHEN,
        uploaded_at=WHEN,
        complete=complete,
        locator=("k",),
    )


def decode(
    fixture: str, kind: str, product: str, complete: bool
) -> tuple[DecodedScan, dict[str, Any]]:
    raw = (FIXTURES / fixture).read_bytes()
    if fixture.endswith(".gz"):
        raw = gzip.decompress(raw)
    extra: dict[str, Any] = {}
    if kind == "l2":
        # The volume header carries the ICAO at bytes 20-24.
        icao = raw[20:24].decode()
        ref = ref_for("l2", icao, product, complete)
        src2 = Level2Source(bucket="b", region="us-east-1", client=object())
        full = pyart.io.read_nexrad_archive(io.BytesIO(raw))
        extra["sweep_index"] = select_sweep(full)
        del full
        scan = src2.decode(raw, ref)
    else:
        with tempfile.NamedTemporaryFile(suffix=".nids") as tmp:
            tmp.write(raw)
            tmp.flush()
            nf = NEXRADLevel3File(tmp.name)
            try:
                extra["product_code"] = int(nf.msg_header["code"])
            finally:
                nf.close()
        # Level III keys carry the 3-char code; the site comes from the file name's product.
        code = "TLX"
        ref = ref_for("l3", code, product, complete)
        scan = Level3Source(bucket="b", region="us-east-1", client=object()).decode(raw, ref)
    return scan, extra


def band_areas(collection: dict[str, Any], lat0: float, lon0: float) -> list[dict[str, Any]]:
    """Each band's area in Py-ART's ground plane, km^2: |sum of the signed ring areas|.

    Orientation, not the feature's own polygon grouping, decides what is a hole. matplotlib
    emits outer rings counter-clockwise and holes clockwise, but geojsoncontour groups the rings
    into Polygons wrongly (it labels some holes as outers and some outers as holes), so the area
    of the grouped polygons is off. The signed sum does not depend on the grouping.
    """
    to_plane = pyproj.Transformer.from_crs(
        "+proj=longlat +R=6370997 +no_defs",
        f"+proj=aeqd +R=6370997 +lat_0={lat0!r} +lon_0={lon0!r} +x_0=0 +y_0=0 +no_defs",
        always_xy=True,
    )
    bands = []
    for feat in collection["features"]:
        signed = 0.0
        for polygon in feat["geometry"]["coordinates"]:
            for ring in polygon:
                lon, lat = np.asarray(ring, dtype=float).T
                x, y = to_plane.transform(lon, lat)
                signed += 0.5 * float(np.sum(x * np.roll(y, -1) - np.roll(x, -1) * y))
        props = feat["properties"]
        bands.append(
            {
                "dbz_min": props["dbz_min"],
                "dbz_max": props["dbz_max"],
                "area_km2": abs(signed) / 1e6,
            }
        )
    return bands


def rewrite_bands() -> None:
    """Recompute every id's bands.json from its committed python.geojson.gz (no fixtures)."""
    for rid in IDS:
        out = REF / rid
        decoded = json.loads((out / "decoded.json").read_text())
        collection = json.loads(gzip.decompress((out / "python.geojson.gz").read_bytes()))
        bands = band_areas(collection, decoded["lat"], decoded["lon"])
        (out / "bands.json").write_text(json.dumps(bands, indent=2) + "\n")
        print(f"{rid}: bands {len(bands)}", flush=True)


def write_id(rid: str) -> None:
    fixture, kind, product, complete = IDS[rid]
    out = REF / rid
    out.mkdir(parents=True, exist_ok=True)
    scan, extra = decode(fixture, kind, product, complete)
    radar = scan.radar
    field = scan.field_name
    rng = np.asarray(radar.range["data"], dtype="<f8")

    decoded: dict[str, Any] = {
        "source": scan.source,
        "product": scan.product,
        "product_code": extra.get("product_code"),
        "sweep_index": extra.get("sweep_index"),
        "fixed_angle": scan.elevation_deg,
        "nrays": int(radar.nrays),
        "ngates": int(radar.ngates),
        "first_gate_m": float(rng[0]),
        "gate_spacing_m": float(rng[1] - rng[0]),
        "scan_time": iso_z(scan.scan_time),
        "vcp": scan.vcp,
        "lat": float(radar.latitude["data"][0]),
        "lon": float(radar.longitude["data"][0]),
        "complete": scan.complete,
    }
    decoded = {k: v for k, v in decoded.items() if v is not None}
    (out / "decoded.json").write_text(json.dumps(decoded, indent=2) + "\n")

    # Unclipped: the selected sweep as decoded.
    ref_vals = f32(radar.fields[field]["data"])
    gz_write(out / "ref.f32.gz", ref_vals.tobytes())
    if "cross_correlation_ratio" in radar.fields:
        gz_write(out / "rho.f32.gz", f32(radar.fields["cross_correlation_ratio"]["data"]).tobytes())
    np.asarray(radar.azimuth["data"], "<f8").tofile(out / "az.f64")
    np.asarray(radar.elevation["data"], "<f8").tofile(out / "el.f64")
    rng.tofile(out / "range.f64")
    finite = int(np.isfinite(ref_vals).sum())

    # Clipped at 230 km, as service.py does between decode and render.
    clip_to_range(scan, CLIP_KM)
    style = RenderStyle()
    before = np.ma.getmaskarray(radar.fields[field]["data"]).copy()
    mask_png = build_clutter_filter(radar, style, field).gate_excluded
    mask_geo = build_clutter_filter(radar, style, field, min_dbz=20.0).gate_excluded
    assert (np.ma.getmaskarray(radar.fields[field]["data"]) == before).all()  # noqa: S101
    gz_write(out / "mask_png.u8.gz", np.ascontiguousarray(mask_png, dtype="u1").tobytes())
    gz_write(out / "mask_geojson.u8.gz", np.ascontiguousarray(mask_geo, dtype="u1").tobytes())

    result = GeoJsonRenderer(style).render(scan, RenderOptions(), Config())
    gz_write(out / "python.geojson.gz", result.payload)
    collection = json.loads(result.payload)
    bands = band_areas(collection, decoded["lat"], decoded["lon"])
    (out / "bands.json").write_text(json.dumps(bands, indent=2) + "\n")

    if rid in PNG_IDS:
        (REF / "python_png").mkdir(parents=True, exist_ok=True)
        png = render_base_reflectivity(scan, RenderOptions(), style)
        (REF / "python_png" / f"{rid}.png").write_bytes(png)

    print(
        f"{rid}: {decoded['nrays']} x {decoded['ngates']}, finite gates {finite}, "
        f"bands {len(bands)}" + (f", png {len(png)} B" if rid in PNG_IDS else ""),
        flush=True,
    )


def write_placement() -> None:
    """Gate-edge X,Y of KATX's selected sweep (6) in the LCC plane: spike exp4 part B."""
    raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    radar = pyart.io.read_nexrad_archive(io.BytesIO(raw))
    assert select_sweep(radar) == 6  # noqa: S101
    radar = radar.extract_sweeps([6])
    lat0, lon0 = float(radar.latitude["data"][0]), float(radar.longitude["data"][0])
    x, y, _ = radar.get_gate_x_y_z(0, edges=True, filter_transitions=True)
    aeqd = ccrs.AzimuthalEquidistant(central_longitude=lon0, central_latitude=lat0)
    lcc = ccrs.LambertConformal(central_latitude=lat0, central_longitude=lon0)
    xy = lcc.transform_points(aeqd, x.ravel(), y.ravel())
    out = REF / "katx"
    gz_write(out / "placement.f64.gz", np.ascontiguousarray(xy[:, :2], "<f8").tobytes())
    (out / "placement.json").write_text(
        json.dumps({"lat0": lat0, "lon0": lon0, "edge_shape": list(x.shape)}, indent=2) + "\n"
    )
    print(f"katx placement: edge_shape {list(x.shape)}, {x.size} vertices", flush=True)


def write_lcc_grid() -> None:
    # Geodetic (WGS84 lon/lat), NOT PlateCarree: under pyproj 3.8.0 / PROJ 9.8.1
    # cartopy's PlateCarree shifts latitude by ~25 km. The assert above pins 3.7.1.
    geo = ccrs.Geodetic()
    g = np.linspace(-300_000.0, 300_000.0, 21)
    gx, gy = np.meshgrid(g, g)
    rows = []
    for s in all_sites():
        lcc = ccrs.LambertConformal(central_latitude=s.lat, central_longitude=s.lon)
        ll = geo.transform_points(lcc, gx.ravel(), gy.ravel())
        for (lon, lat, _), px, py in zip(ll, gx.ravel(), gy.ravel(), strict=True):
            rows.append([s.lat, s.lon, lon, lat, px, py])
    arr = np.asarray(rows, "<f8")
    gz_write(REF / "lcc_grid.f64.gz", arr.tobytes())
    print(f"lcc_grid: {arr.shape[0]} rows ({len(all_sites())} sites)", flush=True)


def write_nwsref() -> None:
    cmap = matplotlib.colormaps["NWSRef"]
    assert cmap.N == 256  # noqa: S101
    lut = cmap(np.arange(256), bytes=True)
    (REF / "nwsref.json").write_text(json.dumps(lut.astype(int).tolist()) + "\n")
    # bytes=True truncates (lut*255).astype(uint8); GeoJSON `fill` goes through
    # to_hex, which rounds the float table. The two differ on 186 of 256 entries.
    hexes = [matplotlib.colors.to_hex(cmap(i)) for i in range(cmap.N)]
    (REF / "nwsref_hex.json").write_text(json.dumps(hexes) + "\n")
    print(f"nwsref: {len(lut)} entries", flush=True)


class _FakeService:
    def serve(self, request: Any) -> ScanResponse:
        meta = Metadata(
            site="ATX",
            icao="KATX",
            source=request.source,
            product="base_reflectivity",
            requested_product="base_reflectivity",
            fmt=request.fmt,
            scan_time=WHEN,
            elevation_deg=0.48,
            vcp=35,
            bbox=[-1.0, -1.0, 1.0, 1.0],
            data_age_seconds=12.5,
            complete=True,
            service_version="test",
        )
        return ScanResponse(
            payload=b"\x89PNG\r\n\x1a\nDATA", metadata=meta, media_type="image/png", cache_hit=False
        )


def write_metrics() -> None:
    cfg = Config()
    queue = RenderQueue(workers=1, depth=1, timeout=1)
    monitor = ReadinessMonitor(config=cfg, queue=queue)
    monitor.bootstrap()  # every check once: static, smoke renders, both buckets
    with TestClient(build_app(config=cfg, service=_FakeService())) as client:
        assert client.get("/v1/scan/KATX").status_code == 200  # noqa: S101
        register_observables(shared_metrics()[0], monitor, queue)
        resp = client.get("/metrics")
    assert resp.status_code == 200  # noqa: S101
    (REF / "metrics_python.txt").write_text(resp.text)
    families = sorted({ln.split()[2] for ln in resp.text.splitlines() if ln.startswith("# TYPE")})
    print(f"metrics: {len(families)} families: {', '.join(families)}", flush=True)


def main() -> None:
    if sys.argv[1:] == ["--bands-only"]:
        rewrite_bands()
        return
    REF.mkdir(parents=True, exist_ok=True)
    for rid in IDS:
        write_id(rid)
    write_placement()
    write_lcc_grid()
    write_nwsref()
    write_metrics()


if __name__ == "__main__":
    sys.exit(main())
