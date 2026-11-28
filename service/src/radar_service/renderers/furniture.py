"""Cartographic furniture: colorbar, scale bar, N arrow, footer.

Furniture functions add visual elements that are part of the *map*, not
the data — anything a cartographer would call "marginalia." Each function
takes the radar axes (and any other context it needs) and mutates it.
"""

from __future__ import annotations

import math
from typing import TYPE_CHECKING, Any

import cartopy.crs as ccrs  # type: ignore[import-untyped]
from matplotlib.cm import ScalarMappable
from matplotlib.colors import Normalize
from matplotlib.patheffects import withStroke

if TYPE_CHECKING:
    from matplotlib.figure import Figure

    from radar_service.model import DecodedScan
    from radar_service.renderers.style import RenderStyle

# The colour bar's strip under the map. In inches, not pixels and not a
# fraction of the image: its text is set in points, so the room that text needs
# follows the dpi and nothing else. From the top: a gap, the bar, then the
# tick labels with the unit at their right.
COLORBAR_STRIP_IN = 0.50
_COLORBAR_GAP_IN = 0.02
_COLORBAR_BAR_IN = 0.26
# The right end of the tick row belongs to the unit label.
_COLORBAR_UNIT_IN = 0.45
_COLORBAR_TICK_STEP = 10

# The footer's strip under the colour bar, in inches for the same reason: one
# line of 12 pt text. 88 px at the default dpi, as when it was 8% of the default
# map height, but no longer 16 px under a 200 px map.
FOOTER_STRIP_IN = 0.88
# With the footer off, its line moves to a strip above the map, just tall
# enough for it. An axes title would sit in the map's border and lose its top
# half to the image's edge.
TITLE_STRIP_IN = 0.30


def colorbar_ticks(vmin: float, vmax: float, bar_width_in: float) -> list[int]:
    """Every tenth dBZ on the scale, short of the bar's right end.

    A tick whose label would land in the last ``_COLORBAR_UNIT_IN`` of the bar
    is left out, because that is where the unit is drawn. On the default scale
    and width nothing is dropped; a scale that ends on a multiple of ten, or a
    narrow image, loses its last tick or two rather than printing them under
    the unit.
    """
    lo = math.ceil(vmin / _COLORBAR_TICK_STEP) * _COLORBAR_TICK_STEP
    hi = math.floor(vmax / _COLORBAR_TICK_STEP) * _COLORBAR_TICK_STEP
    last = vmax - (vmax - vmin) * _COLORBAR_UNIT_IN / bar_width_in
    return [tick for tick in range(lo, hi + 1, _COLORBAR_TICK_STEP) if tick <= last]


def add_colorbar(fig: Figure, style: RenderStyle, strip: tuple[float, float, float, float]) -> None:
    """Draw the reflectivity colour bar in the strip under the map.

    ``strip`` is that strip as (left, bottom, width, height) in figure
    fractions. The caller makes it exactly as wide as the map frame, and
    ``COLORBAR_STRIP_IN`` tall. The bar hangs from the strip's top.

    Uses the cmap and (vmin, vmax) the radar plot is rendered with, so the
    bar is exactly the active scale.
    """
    left, bottom, width, height = strip
    fig_width_in, fig_height_in = fig.get_size_inches()
    bar_height = _COLORBAR_BAR_IN / fig_height_in
    gap = _COLORBAR_GAP_IN / fig_height_in
    cax = fig.add_axes((left, bottom + height - gap - bar_height, width, bar_height))
    sm = ScalarMappable(norm=Normalize(vmin=style.vmin, vmax=style.vmax), cmap=style.cmap)
    cb = fig.colorbar(sm, cax=cax, orientation="horizontal")
    cb.set_ticks(colorbar_ticks(style.vmin, style.vmax, width * fig_width_in))
    cb.ax.tick_params(labelsize=9, length=3, pad=2)
    cb.outline.set_edgecolor("black")
    cb.outline.set_linewidth(0.8)
    # The unit goes on the tick-label row, flush with the bar's right end,
    # and is anchored in the bar's OWN coordinates. Anchoring it from the
    # bar's position in the figure is what once put it at the edge of the
    # map: an axes placed by a locator has no position until it is drawn.
    cax.annotate(
        "dBZ",
        xy=(1, 0),
        xycoords="axes fraction",
        xytext=(0, -5),  # the tick length plus the tick pad, in points
        textcoords="offset points",
        ha="right",
        va="top",
        fontsize=9,
        fontweight="bold",
        color="black",
    )


def add_scale_bar(ax: Any, length_km: float = 20.0) -> None:
    """Draw a fixed-length scale bar in the lower-right of the radar axes.

    Length is converted from km to projected coords using the latitude
    of the axes' center — accurate to within ~1% for any reasonable
    radar zoom (the projection distortion over 20 km at mid-latitudes
    is negligible).
    """
    west, east, south, north = ax.get_extent(crs=ccrs.PlateCarree())
    center_lat = (south + north) / 2.0
    # 1° lon ≈ 111 km · cos(lat); invert for "what fraction of a degree
    # is `length_km`?".
    deg_per_km = 1.0 / (111.0 * max(math.cos(math.radians(center_lat)), 1e-6))
    bar_deg = length_km * deg_per_km

    # Anchor at 5% in from the right edge, 5% up from the bottom.
    x_end = east - 0.05 * (east - west)
    x_start = x_end - bar_deg
    y = south + 0.05 * (north - south)

    ax.plot(
        [x_start, x_end],
        [y, y],
        color="black",
        linewidth=2,
        transform=ccrs.PlateCarree(),
        zorder=10,
    )
    ax.text(
        (x_start + x_end) / 2,
        y + 0.01 * (north - south),
        f"{int(length_km)} km",
        fontsize=7,
        color="black",
        ha="center",
        va="bottom",
        transform=ccrs.PlateCarree(),
        zorder=10,
        # The same white halo as the city and peak labels: the bar sits over
        # whatever echo is in the lower-right corner.
        path_effects=[withStroke(linewidth=2, foreground="white")],
    )


def add_radar_marker(ax: Any, lat: float, lon: float, station_id: str) -> None:
    """Mark the radar site with a scope-style glyph + station label.

    Drawn as a small dot inside an open ring — a "scope center" cue that
    reads as radar at a glance and gives the eye a fixed origin for the
    sweep. The station ID sits to the right with a white halo so it
    survives over reflectivity returns.
    """
    import matplotlib.patheffects as path_effects

    pc = ccrs.PlateCarree()
    # Outer ring: open circle, 10pt diameter — the "scope" silhouette.
    ax.plot(
        lon,
        lat,
        marker="o",
        markersize=10,
        markerfacecolor="none",
        markeredgecolor="black",
        markeredgewidth=1.2,
        transform=pc,
        zorder=11,
    )
    # Inner dot: solid 3pt — the antenna location.
    ax.plot(
        lon,
        lat,
        marker="o",
        markersize=3,
        markerfacecolor="black",
        markeredgecolor="black",
        transform=pc,
        zorder=12,
    )
    label = ax.text(
        lon,
        lat,
        f"  {station_id}",
        transform=pc,
        fontsize=8,
        fontweight="bold",
        color="black",
        ha="left",
        va="center",
        zorder=12,
    )
    label.set_path_effects(
        [
            path_effects.Stroke(linewidth=2.5, foreground="white"),
            path_effects.Normal(),
        ]
    )


def add_north_arrow(ax: Any) -> None:
    """Place a small N + upward arrow glyph in the upper-right of the axes.

    Uses axes-fraction coords so position is invariant to data extent.
    The arrow is drawn separately from the "N" label so the head points
    *up* (toward the label) — ``annotate`` always points its arrow toward
    ``xy``, so the previous single-call form had the head at the bottom.
    """
    # Upward-pointing arrow: tail at 0.91, head at 0.96.
    ax.annotate(
        "",
        xy=(0.95, 0.96),
        xytext=(0.95, 0.91),
        xycoords="axes fraction",
        textcoords="axes fraction",
        arrowprops={
            "facecolor": "black",
            "edgecolor": "black",
            "width": 2,
            "headwidth": 8,
            "headlength": 8,
        },
        zorder=10,
    )
    ax.text(
        0.95,
        0.97,
        "N",
        transform=ax.transAxes,
        ha="center",
        va="bottom",
        fontsize=12,
        fontweight="bold",
        color="black",
        zorder=10,
    )


def add_scan_line(strip_ax: Any, scan: DecodedScan, service_version: str) -> None:
    """Write the scan's one line of metadata into its strip.

    The strip is the footer under the colour bar, or the title strip above the
    map when the footer is off. Single line, center-aligned, 12 pt: the longest
    of ``scan_lines`` that fits the strip's width, so a narrow image drops
    fields instead of cutting both ends off. No age: the image is cached, so
    it would be frozen at render time.
    """
    strip_ax.set_facecolor("white")
    strip_ax.set_xticks([])
    strip_ax.set_yticks([])
    for spine in strip_ax.spines.values():
        spine.set_visible(False)

    lines = scan_lines(scan, service_version)
    text = strip_ax.text(
        0.5,
        0.5,
        lines[0],
        ha="center",
        va="center",
        fontsize=12,
        color="#333",
        transform=strip_ax.transAxes,
    )
    renderer = strip_ax.figure.canvas.get_renderer()
    room = strip_ax.get_window_extent(renderer).width - 2 * _LINE_MARGIN_IN * strip_ax.figure.dpi
    for line in lines:
        text.set_text(line)
        if text.get_window_extent(renderer).width <= room:
            break


# Clear space kept at each end of the scan's line.
_LINE_MARGIN_IN = 0.10


def scan_lines(scan: DecodedScan, service_version: str) -> list[str]:
    """The scan's line, longest first, each form dropping one more field.

    Every form keeps the site and the scan time; the last, for the narrowest
    images, keeps nothing else.
    """
    site = scan.site.code
    when = scan.scan_time.strftime("%Y-%m-%d %H:%M UTC")
    elevation = f"{scan.elevation_deg:.1f}°"
    # "v" belongs before a version number only: not before "development", and
    # not before a git tag that already carries its own.
    version = f"v{service_version}" if service_version[:1].isdigit() else service_version
    return [
        f"{site}  •  {elevation} base reflectivity  •  {when}  •  radar {version}",
        f"{site}  •  {elevation} base reflectivity  •  {when}",
        f"{site}  •  {elevation}  •  {when}",
        f"{site}  •  {when}",
        f"{site}  {scan.scan_time.strftime('%H:%M UTC')}",
    ]
