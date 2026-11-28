"""Render a decoded scan to a PPI PNG."""

from __future__ import annotations

import io
import math
from datetime import UTC, datetime
from typing import Any

import cartopy.crs as ccrs  # type: ignore[import-untyped]
import cartopy.feature as cfeature  # type: ignore[import-untyped]
import matplotlib.pyplot as plt
import numpy as np
import pyart  # type: ignore[import-untyped]
from matplotlib.axes import Axes
from matplotlib.figure import Figure

from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, RenderOptions
from radar_service.renderers import basemap, furniture
from radar_service.renderers.base import RenderResult, extent_of
from radar_service.renderers.clutter import build_clutter_filter
from radar_service.renderers.style import RenderStyle
from radar_service.version import VERSION


def render_base_reflectivity(
    scan: DecodedScan,
    opts: RenderOptions,
    style: RenderStyle,
    *,
    data_age_seconds: float | None = None,
) -> bytes:
    """Render the lowest-tilt base reflectivity as a PPI on a Cartopy basemap.

    Returns PNG bytes exactly ``opts.width`` wide. ``opts.height`` is the
    height of the MAP: the colour bar and the footer each add a strip beneath
    it when switched on (``_strip_heights``).

    When ``data_age_seconds`` is provided, the axes title is overridden to
    show both the volume start time (``scan.scan_time``) and the freshest
    chunk's age at render time, so callers can see "+Δ Ns" at a glance.
    When ``None``, Py-ART's default title is left intact.
    """
    fig, _ax = _render_figure(scan, opts, style, data_age_seconds)
    try:
        buf = io.BytesIO()
        # IMPORTANT: do NOT pass bbox_inches="tight" — it crops to content
        # and produces non-deterministic output dimensions, which would
        # break test_render_dimensions_match_options. Caller asks for an
        # exact (width, height); honor it.
        fig.savefig(buf, format="png", dpi=style.dpi)
        return buf.getvalue()
    finally:
        plt.close(fig)


# The footer strip, as a fraction of the requested (map) height.
_FOOTER_HEIGHT_FRAC = 0.08


def _strip_heights(opts: RenderOptions, style: RenderStyle) -> tuple[int, int]:
    """Pixel heights of the (colour bar, footer) strips under the map.

    The requested height is the map's. Each strip that is switched on adds
    its own height beneath it, so the two are independent: either can be off.
    """
    colorbar_px = round(furniture.COLORBAR_STRIP_IN * style.dpi) if style.show_colorbar else 0
    footer_px = round(opts.height * _FOOTER_HEIGHT_FRAC) if style.show_footer else 0
    return colorbar_px, footer_px


def _render_figure(
    scan: DecodedScan,
    opts: RenderOptions,
    style: RenderStyle,
    data_age_seconds: float | None,
) -> tuple[Figure, Axes]:
    """Build the matplotlib figure + axes for a render.

    Split out from ``render_base_reflectivity`` so tests can introspect the
    axes (title, artists) before the figure is closed. The caller owns the
    returned ``Figure`` and is responsible for calling ``plt.close(fig)``.
    """
    radar = scan.radar
    radar_lat = float(radar.latitude["data"][0])
    radar_lon = float(radar.longitude["data"][0])

    center_lat = opts.center_lat if opts.center_lat is not None else radar_lat
    center_lon = opts.center_lon if opts.center_lon is not None else radar_lon

    projection = ccrs.LambertConformal(
        central_latitude=center_lat,
        central_longitude=center_lon,
    )

    colorbar_px, footer_px = _strip_heights(opts, style)
    total_height_px = opts.height + colorbar_px + footer_px

    fig = plt.figure(
        figsize=(opts.width / style.dpi, total_height_px / style.dpi),
        dpi=style.dpi,
    )
    try:
        # Carve the figure, top to bottom, into [radar plot, colour bar strip,
        # footer strip]. Nothing is drawn over the map.
        # ax is a Cartopy GeoAxes (since projection= is passed) — typed as Any
        # because mpl stubs return plain Axes from add_axes, which lacks the
        # GeoAxes-specific set_extent/add_feature methods we need below.
        # ``border_px`` insets the radar axes on all four sides so the basemap
        # is framed by white margin instead of bleeding to the figure edge.
        radar_top_frac = opts.height / total_height_px
        footer_frac = footer_px / total_height_px
        inset_x = style.border_px / opts.width
        inset_y = style.border_px / total_height_px
        ax: Any = fig.add_axes(
            (
                inset_x,
                (1 - radar_top_frac) + inset_y,
                1 - 2 * inset_x,
                radar_top_frac - 2 * inset_y,
            ),
            projection=projection,
        )
        footer_ax = fig.add_axes((0, 0, 1, footer_frac)) if style.show_footer else None

        # 1° lat ≈ 111 km everywhere; 1° lon ≈ 111 cos(lat) km. Without the
        # cos(lat) correction the east-west extent stretches by 33% at KATX
        # (lat ~48°) and ~50% at high-latitude AK stations.
        #
        # ``range_km`` defines the E-W half-extent. The N-S half-extent
        # scales with the radar axes' pixel aspect — when the figure is
        # taller than wide, the visible view extends further north/south so
        # edge-of-coverage features (e.g. Mt Rainier south of KATX) don't
        # crowd against the bottom margin.
        ax_w_px = (1 - 2 * inset_x) * opts.width
        ax_h_px = (radar_top_frac - 2 * inset_y) * total_height_px
        y_aspect = ax_h_px / ax_w_px

        delta_lon = opts.range_km / (111.0 * max(math.cos(math.radians(center_lat)), 1e-6))
        delta_lat = (opts.range_km / 111.0) * y_aspect
        extent = (
            center_lon - delta_lon,
            center_lon + delta_lon,
            center_lat - delta_lat,
            center_lat + delta_lat,
        )
        ax.set_extent(extent, crs=ccrs.PlateCarree())
        # Lock the visible projected box to a rectangle sized to the axes
        # aspect ratio, in meters. The projection is centered on
        # (center_lat, center_lon), so (0, 0) in projected coords is the
        # view center; a symmetric ±range_m_x by ±range_m_y box fills the
        # axes box exactly.
        #
        # Without this, Cartopy's set_extent projects the lat/lon corners
        # into a slightly-curved quadrilateral whose bounding rectangle has
        # a ~2.5% non-unit aspect at ~48° lat — and Cartopy's default
        # ``adjustable="box"`` then shrinks the axes box to match, leaving
        # uneven white margins inside the figure. Locking the projected
        # limits sidesteps the auto-aspect entirely so all four margins
        # equal the figure-level border_px inset.
        range_m_x = opts.range_km * 1000.0
        range_m_y = range_m_x * y_aspect
        ax.set_xlim(-range_m_x, range_m_x)
        ax.set_ylim(-range_m_y, range_m_y)

        basemap.add_land_water_fill(ax)

        if style.show_counties:
            basemap.add_counties(ax)

        # Remaining basemap layers, in the design z-order:
        # states → roads → coastline → lakes (outlined) → borders.
        # Lakes come after coastline so their outline isn't cut by the
        # coastline stroke where they touch the shore.
        ax.add_feature(cfeature.STATES.with_scale("50m"), edgecolor="gray", linewidth=0.5)
        if style.show_roads:
            basemap.add_roads(ax, extent)
        ax.add_feature(cfeature.COASTLINE.with_scale("50m"), edgecolor="black", linewidth=0.5)
        if style.show_lakes:
            # Two layers — the global ``lakes`` shapefile carries the Great
            # Lakes / large international lakes, and the NA-specific
            # ``lakes_north_america`` carries metro-scale lakes (Lake
            # Washington, Lake Tahoe, Lake Pontchartrain) that the global
            # layer drops at every resolution. Both fill with WATER_COLOR
            # since the 10m LAND polygon covers the water background
            # wherever it touches a lake bed — a hollow outline alone leaves
            # cream-on-cream and the lake disappears.
            ax.add_feature(
                cfeature.LAKES.with_scale("10m"),
                facecolor=basemap.WATER_COLOR,
                edgecolor=basemap.LAKE_OUTLINE,
                linewidth=0.4,
                zorder=3,
            )
            basemap.add_inland_lakes(ax)
        if style.show_borders:
            ax.add_feature(
                cfeature.BORDERS.with_scale("50m"),
                edgecolor="gray",
                linewidth=0.5,
            )

        gatefilter = (
            build_clutter_filter(radar, style, scan.field_name) if style.clutter_filter else None
        )

        display = pyart.graph.RadarMapDisplay(radar)
        # The scan carries exactly one sweep: the source selected it explicitly
        # (sources/level2.py::select_sweep). Index 0 is correct BY CONSTRUCTION.
        # Do NOT reintroduce the assumption that Py-ART orders sweeps by
        # elevation -- it returns VCP order.
        display.plot_ppi_map(
            scan.field_name,
            sweep=0,
            ax=ax,
            gatefilter=gatefilter,
            colorbar_flag=False,
            title_flag=True,
            vmin=style.vmin,
            vmax=style.vmax,
            cmap=style.cmap,
            embellish=False,  # We add our own basemap features above.
            # Py-ART's grid defaults to 30-45N, 110-76W, so it appeared on
            # some sites and not others, with labels outside the map frame.
            # For this projection it also draws the whole canvas once first.
            add_grid_lines=False,
        )

        # Override Py-ART's default title to surface both the volume start time
        # and the freshest-chunk age — answers "is this image stale?" at a glance.
        # MUST come after plot_ppi_map, which sets its own title via title_flag=True.
        if data_age_seconds is not None and not style.show_footer:
            ax.set_title(
                f"{scan.site.code} {scan.elevation_deg:.1f} Deg. "
                f"{scan.scan_time.isoformat()}  +Δ {data_age_seconds:.0f}s"
            )
        elif style.show_footer:
            ax.set_title("")  # suppress Py-ART's auto title

        if style.show_cities:
            basemap.add_cities(
                ax,
                extent,
                style.cities_max_scalerank,
                deconflict=style.deconflict_labels,
            )

        if style.show_peaks:
            basemap.add_peaks(ax, extent, scan.site.icao)

        if style.show_radar_marker:
            furniture.add_radar_marker(ax, radar_lat, radar_lon, scan.site.code)

        if style.show_colorbar:
            # Directly above the footer strip, and exactly as wide as the map
            # frame: the same left edge and the same right edge.
            furniture.add_colorbar(
                fig,
                style,
                (inset_x, footer_frac, 1 - 2 * inset_x, colorbar_px / total_height_px),
            )

        if style.show_scale_bar:
            furniture.add_scale_bar(ax)

        if style.show_north_arrow:
            furniture.add_north_arrow(ax)

        if style.show_footer and footer_ax is not None:
            furniture.add_footer(
                footer_ax,
                scan,
                data_age_seconds,
                service_version=VERSION,
            )

        return fig, ax
    except BaseException:
        # The caller closes the figure it RECEIVES; a figure that never gets
        # returned has no owner, and pyplot's global manager keeps it alive.
        plt.close(fig)
        raise


class PngRenderer:
    """Cartopy-rendered PPI as a PNG."""

    name = "png"
    media_type = "image/png"
    accepts_view_options = True
    # The PNG's floor is clutter_min_dbz, a deployment-wide display cut, not
    # a per-request choice: a raster pixel of weak echo costs the caller
    # nothing, so there is no payload to trade away.
    accepts_min_dbz = False

    def __init__(self, style: RenderStyle | None = None) -> None:
        self._style = style if style is not None else RenderStyle.from_env()

    def render(self, scan: DecodedScan, opts: RenderOptions, config: Config) -> RenderResult:
        age = max(0.0, (datetime.now(UTC) - scan.uploaded_at).total_seconds())
        try:
            png = render_base_reflectivity(scan, opts, self._style, data_age_seconds=age)
            bbox = _data_bbox(scan)
        except ServiceError:
            raise
        except Exception as exc:
            raise ServiceError("internal", "render failed") from exc
        return RenderResult(payload=png, bbox=bbox)


def _data_bbox(scan: DecodedScan) -> list[float] | None:
    """The finite-gate lon/lat extent.

    The PNG path has no contour step to produce a bbox, but the metadata
    envelope carries one for both formats and it must mean the same thing:
    the extent of the DATA, not of the rendered view. A center/range override
    changes framing and must not change bbox.
    """
    lon = np.asarray(scan.radar.gate_longitude["data"]).ravel()
    lat = np.asarray(scan.radar.gate_latitude["data"]).ravel()
    values = np.asarray(
        np.ma.filled(  # type: ignore[no-untyped-call]
            scan.radar.fields[scan.field_name]["data"], np.nan
        )
    ).ravel()
    finite = np.isfinite(values) & np.isfinite(lon) & np.isfinite(lat)
    if not finite.any():
        return None
    # extent_of, not a second copy of the arithmetic: the GeoJSON renderer
    # calls the same helper, and two copies would let RenderResult.bbox quietly
    # mean different things depending on the requested format.
    return extent_of(lon[finite], lat[finite])
