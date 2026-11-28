"""Contour a scan's reflectivity field into GeoJSON isobands.

Ported from stormglass's radar/decode.py, generalized to take a DecodedScan
from either source rather than reading NIDS bytes itself.

On payload size: a Level II sweep and an N0B product are the same geometry to
within half a percent -- N0B is product code 153, the super-resolution
0.5-degree reflectivity cut derived from that same sweep, not a decimated
product. So L2 -> GeoJSON is not denser than the L3 path already running in
production, and GEOJSON_DECIMATE defaults to 1.
"""

from __future__ import annotations

import json
import re
from typing import Any

import geojsoncontour  # type: ignore[import-untyped]
import matplotlib.colors as mcolors
import matplotlib.pyplot as plt
import numpy as np
import pyart  # type: ignore[import-untyped]  # noqa: F401 - registers "NWSRef"
from matplotlib.tri import Triangulation

from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, RenderOptions, iso_z
from radar_service.renderers.base import RenderResult, extent_of
from radar_service.renderers.clutter import excluded_mask
from radar_service.renderers.style import RenderStyle


class GeoJsonRenderer:
    """Reflectivity isobands as a GeoJSON FeatureCollection."""

    name = "geojson"
    media_type = "application/geo+json"
    accepts_view_options = False
    accepts_min_dbz = True

    def __init__(self, style: RenderStyle | None = None) -> None:
        self._style = style if style is not None else RenderStyle.from_env()

    def render(self, scan: DecodedScan, opts: RenderOptions, config: Config) -> RenderResult:
        # bbox is computed from the UNDECIMATED gates, deliberately separate
        # from the (possibly decimated) gates used for contouring below.
        # extent_of was single-sourced across both renderers specifically so
        # `bbox` could not mean two different things per format -- decimating
        # before computing it would silently reopen that: GEOJSON_DECIMATE=4
        # drops edge gates unevenly and shrinks the box versus the PNG
        # renderer's (always-undecimated) bbox for the identical scan.
        # Same rejection the PNG applies, from the same module: a gate that is
        # not meteorological is not meteorological in either format.
        excluded = excluded_mask(
            scan.radar, self._style, scan.field_name, min_dbz=config.geojson_min_dbz
        )
        full_lon, full_lat, full_values = _finite_gates(scan, decimate=1, excluded=excluded)
        if full_values.size == 0:
            # Clear air is a valid answer, not a failure: on a quiet day there
            # genuinely is no echo above the lowest band. Returning an empty
            # FeatureCollection is what stormglass does today, and reusing
            # no_recent_scan here would contradict its own definition ("no
            # object found") after a successful discovery, download and decode.
            return RenderResult(payload=_empty_collection(scan), bbox=None)

        bbox = extent_of(full_lon, full_lat)

        if config.geojson_decimate > 1:
            lon, lat, values = _finite_gates(scan, config.geojson_decimate, excluded=excluded)
            if values.size == 0:
                # Decimation, not clear air, emptied the contouring set --
                # still not a failure, and bbox stays None to match the
                # rest of the empty-collection contract.
                return RenderResult(payload=_empty_collection(scan), bbox=None)
        else:
            lon, lat, values = full_lon, full_lat, full_values

        levels = config.dbz_level_values()
        fig, ax = plt.subplots()
        try:
            # cmap and norm, not matplotlib's defaults: the band colours
            # geojsoncontour copies into each feature's `fill` are what a
            # GeoJSON client draws, so they must be the same scale the PNG
            # renderer plots. norm spans the FULL [vmin, vmax] range rather
            # than the requested levels, so a band's colour does not shift
            # when GEOJSON_DBZ_LEVELS changes.
            contours = ax.tricontourf(
                _triangulation(lon, lat, config.geojson_decimate, scan.site.lat, scan.site.lon),
                values,
                levels=levels,
                extend="neither",
                cmap=self._style.cmap,
                norm=mcolors.Normalize(vmin=self._style.vmin, vmax=self._style.vmax),
            )
            collection: dict[str, Any] = geojsoncontour.contourf_to_geojson(
                contours, ndigits=5, serialize=False
            )
            # Inside the try: band tagging reads geojsoncontour's own
            # output, so a surprise in that format is part of the same
            # failure surface as the contouring itself. Outside, it would
            # escape uncoded after the expensive work had already completed.
            for feature in collection["features"]:
                low, high = _parse_band(feature["properties"]["title"])
                feature["properties"]["dbz_min"] = low
                feature["properties"]["dbz_max"] = high
        except ServiceError:
            raise
        except Exception as exc:
            raise ServiceError("internal", "could not contour reflectivity") from exc
        finally:
            plt.close(fig)

        collection["metadata"] = _embedded_metadata(scan, bbox)

        payload = json.dumps(collection, separators=(",", ":")).encode("utf-8")
        return RenderResult(payload=payload, bbox=bbox)


# geojsoncontour writes contourf titles as "%.2f-%.2f ". Both bounds may be
# negative, so the separator is the hyphen that is NOT preceded by the start
# of the string or by another hyphen.
# The edge budget is RANGE-AWARE, because gate spacing is. Adjacent rays of a
# 0.5-degree sweep are ~0.44 km apart at 50 km and ~2.0 km apart at the 230 km
# clip, so a single flat number sized for the far edge is ~7x too generous at
# mid range -- which shows up as large flat-sided polygons swallowing the gaps
# in weak echo, while the far edge still looks correct.
#
#   budget = factor * max(range_km * azimuth_rad, gate_spacing) * decimate
#
# The max() is the near-range floor: azimuthal spacing goes to zero at the
# radar, but gates along the beam stay 250 m apart. factor=3 accepts a
# triangle spanning up to three neighbouring rays, which covers legitimately
# ragged echo edges and 1-degree legacy products without admitting a bridged
# hole. decimate scales it because taking every n-th ray multiplies spacing.
_EDGE_BUDGET_FACTOR = 3.0
_AZIMUTH_RAD = 0.00873  # 0.5 degrees, NEXRAD super-resolution
_GATE_SPACING_KM = 0.25

_BAND_TITLE = re.compile(r"(-?\d+(?:\.\d+)?)-(-?\d+(?:\.\d+)?)")


def _empty_collection(scan: DecodedScan) -> bytes:
    """A well-formed, echo-free FeatureCollection."""
    return json.dumps(
        {
            "type": "FeatureCollection",
            "features": [],
            "metadata": _embedded_metadata(scan, None),
        },
        separators=(",", ":"),
    ).encode("utf-8")


def _embedded_metadata(scan: DecodedScan, bbox: list[float] | None) -> dict[str, Any]:
    """A documented STRICT SUBSET of the X-Radar-Metadata envelope.

    The renderer cannot know data_age_seconds, and re-serializing a
    multi-megabyte FeatureCollection just to add seven fields is not worth it.
    Every key here must appear in Metadata.to_dict() with an identical value;
    a contract test asserts exactly that.

    scan_time goes through model.iso_z rather than a local strftime call:
    that function is the single funnel every datetime in the envelope passes
    through, and it raises on a naive datetime instead of silently emitting
    an ambiguous timestamp. Bypassing it here would reopen exactly the
    defect it exists to close.
    """
    return {
        "site": scan.site.code,
        "icao": scan.site.icao,
        "source": scan.source,
        "product": scan.product,
        "scan_time": iso_z(scan.scan_time),
        "bbox": bbox,
    }


def _triangulation(
    lon: np.ndarray[Any, Any],
    lat: np.ndarray[Any, Any],
    decimate: int,
    site_lat: float,
    site_lon: float,
) -> Triangulation:
    """Delaunay triangulation with over-long triangles masked out.

    tricontourf triangulates GATE CENTRES, so wherever the filters leave a
    hole it happily bridges the gap with a long thin triangle and fills it.
    On a map those read as wedges with their apex at the radar and their base
    at long range -- the classic false-echo artifact. Masking every triangle
    with an edge longer than the budget removes the fill without touching any
    triangle formed by genuinely adjacent gates.
    """
    tri = Triangulation(lon, lat)
    corners = tri.triangles
    # Equirectangular, centred on the radar: exact enough over a 230 km sweep
    # and avoids a haversine per edge across millions of triangles.
    coslat = np.cos(np.radians(site_lat))
    x = tri.x[corners] * 111.32 * coslat
    y = tri.y[corners] * 110.57
    edges = [np.hypot(x[:, a] - x[:, b], y[:, a] - y[:, b]) for a, b in ((0, 1), (1, 2), (2, 0))]
    longest = np.maximum.reduce(edges)

    # Each triangle is judged against the gate spacing at ITS OWN distance.
    range_km = np.hypot(
        x.mean(axis=1) - site_lon * 111.32 * coslat,
        y.mean(axis=1) - site_lat * 110.57,
    )
    budget = _EDGE_BUDGET_FACTOR * np.maximum(range_km * _AZIMUTH_RAD, _GATE_SPACING_KM) * decimate
    tri.set_mask(longest > budget)
    return tri


def _finite_gates(
    scan: DecodedScan,
    decimate: int,
    excluded: np.ndarray[Any, Any] | None = None,
) -> tuple[np.ndarray[Any, Any], np.ndarray[Any, Any], np.ndarray[Any, Any]]:
    """Flatten to finite (lon, lat, dBZ) triples, optionally decimated.

    Decimation is 2-D (`[::n, ::n]`), so a stride of n cuts point count by
    roughly n squared.
    """
    field = scan.radar.fields[scan.field_name]["data"]
    lon = np.asarray(scan.radar.gate_longitude["data"])
    lat = np.asarray(scan.radar.gate_latitude["data"])
    # np.ma.filled is unannotated in numpy 2.1.3, so a bare call is a
    # [no-untyped-call] error under mypy --strict.
    values = np.asarray(np.ma.filled(field, np.nan))  # type: ignore[no-untyped-call]
    if excluded is not None:
        # NaN, not deletion: the arrays stay aligned with gate_longitude and
        # gate_latitude, and the finite-value filter below drops them anyway.
        values = np.where(excluded, np.nan, values)

    if decimate > 1:
        lon = lon[::decimate, ::decimate]
        lat = lat[::decimate, ::decimate]
        values = values[::decimate, ::decimate]

    lon_flat = lon.ravel()
    lat_flat = lat.ravel()
    val_flat = np.asarray(values).ravel()

    finite = np.isfinite(val_flat) & np.isfinite(lon_flat) & np.isfinite(lat_flat)
    return lon_flat[finite], lat_flat[finite], val_flat[finite]


def _parse_band(title: str) -> tuple[int, int]:
    """Parse geojsoncontour's 'LOW.00-HIGH.00 ' title into band bounds.

    A regex, not split("-"): geojsoncontour formats the title as
    "%.2f-%.2f ", so a band with a negative bound reads "-10.00--5.00 " and
    splitting on the separator yields four parts. Negative dBZ bands are
    ordinary configuration -- clear-air products routinely start at -28 or
    -10 dBZ, and GEOJSON_DBZ_LEVELS accepts a negative start -- so this must
    parse them, not reject them.
    """
    match = _BAND_TITLE.fullmatch(title.strip())
    if match is None:
        raise ServiceError("internal", "contour band title was not in the expected format")
    return round(float(match.group(1))), round(float(match.group(2)))
