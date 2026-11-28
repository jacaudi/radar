"""Deployment-wide PNG styling.

DRAS carried ~25 render options on one dataclass. Six are genuinely
per-request and live on model.RenderOptions; the rest are styling choices for
a deployment, so they are read from the environment once at startup. Putting
them on the wire would make the cache key combinatorial for no benefit.

One rule for the empty string, applied to every key here, matching config.py:
UNSET falls back to the default, SET-BUT-BLANK is an error. A rendered-but-
empty Helm value produces RENDER_DPI="", and accepting it would silently
apply the default instead of failing startup the way Global Constraint 9
requires.
"""

from __future__ import annotations

from dataclasses import dataclass

# Single-sourced from config.py, the first module that needed env-var
# parsing: two copies of the same UNSET-falls-back / SET-BUT-BLANK-is-an-
# error rule had already drifted apart once (bool_env silently mapped any
# unrecognized spelling to False, and int/float lacked a minimum bound), so
# this module keeps none of its own.
from radar_service.config import bool_env, float_env, int_env, str_env


@dataclass(frozen=True)
class RenderStyle:
    """Styling knobs, environment-configured, DRAS's defaults."""

    dpi: int = 100
    border_px: int = 15
    # The dBZ span the colormap is stretched across, and it is NOT a cosmetic
    # choice: NWSRef allocates its green band to the bottom third, so a vmin of
    # -20 lands green at 0-15 dBZ -- underneath clutter_min_dbz (15.0), which
    # means light rain renders YELLOW and green never appears on any product.
    # vmin=5 puts 20-30 dBZ in green, 35-45 in yellow and 50+ in red, matching
    # the NWS reflectivity scale every forecaster reads. Pinned by
    # tests/test_colorscale.py; do not "restore" -20 without reading it.
    vmin: float = 5.0
    vmax: float = 75.0
    # The reflectivity colour scale, shared by EVERY renderer. Py-ART
    # registers "NWSRef" on import. This lives here rather than in png.py
    # because a GeoJSON client colours by the `fill` it is handed: two
    # renderers naming their own colormap is one contract in two places,
    # and they had already drifted -- geojson.py named none at all and
    # silently got matplotlib's viridis, which reads weak echo as purple
    # and strong as yellow, the inverse of every radar convention.
    cmap: str = "NWSRef"
    clutter_filter: bool = True
    # Reflectivity floor in dBZ. Anything weaker is suppressed -- kills the
    # noise floor plus most ground/sea clutter and biota. 15 dBZ is a typical
    # NWS display threshold: keeps moderate-light rain (drizzle and up) while
    # rejecting weak biological scatter and sub-precipitation echo.
    clutter_min_dbz: float = 15.0
    # Cross-correlation coefficient (RhoHV) floor. Real precipitation is
    # ~>0.95; non-meteorological returns (clutter, biology, AP) drop below
    # ~0.85. Only applied if the field is present -- NEXRAD has been dual-pol
    # since the 2013 upgrade, so every operational radar carries it.
    clutter_min_rhohv: float = 0.85
    # Despeckle: drop isolated gates smaller than this many connected cells.
    # 10 is conservative; raise to be more aggressive.
    despeckle_size: int = 10
    show_lakes: bool = True
    show_borders: bool = True
    show_cities: bool = True
    cities_max_scalerank: int = 8
    show_counties: bool = True
    show_roads: bool = True
    show_peaks: bool = True
    show_colorbar: bool = True
    show_scale_bar: bool = True
    show_north_arrow: bool = True
    show_footer: bool = True
    show_radar_marker: bool = True
    deconflict_labels: bool = True

    @classmethod
    def from_env(cls) -> RenderStyle:
        d = cls()
        return cls(
            # minimum=1: dpi feeds a division (png.py's figsize computation),
            # so 0 is not just nonsensical, it is a ZeroDivisionError at
            # render time rather than a startup failure.
            dpi=int_env("RENDER_DPI", d.dpi, minimum=1),
            # Pixel/gate/rank counts below: negative is not meaningful for
            # any of them, so 0 is the natural floor.
            border_px=int_env("RENDER_BORDER_PX", d.border_px, minimum=0),
            vmin=float_env("RENDER_VMIN", d.vmin),
            vmax=float_env("RENDER_VMAX", d.vmax),
            cmap=str_env("RENDER_CMAP", d.cmap),
            clutter_filter=bool_env("RENDER_CLUTTER_FILTER", d.clutter_filter),
            clutter_min_dbz=float_env("RENDER_CLUTTER_MIN_DBZ", d.clutter_min_dbz),
            clutter_min_rhohv=float_env("RENDER_CLUTTER_MIN_RHOHV", d.clutter_min_rhohv),
            despeckle_size=int_env("RENDER_DESPECKLE_SIZE", d.despeckle_size, minimum=0),
            show_lakes=bool_env("RENDER_SHOW_LAKES", d.show_lakes),
            show_borders=bool_env("RENDER_SHOW_BORDERS", d.show_borders),
            show_cities=bool_env("RENDER_SHOW_CITIES", d.show_cities),
            cities_max_scalerank=int_env(
                "RENDER_CITIES_MAX_SCALERANK", d.cities_max_scalerank, minimum=0
            ),
            show_counties=bool_env("RENDER_SHOW_COUNTIES", d.show_counties),
            show_roads=bool_env("RENDER_SHOW_ROADS", d.show_roads),
            show_peaks=bool_env("RENDER_SHOW_PEAKS", d.show_peaks),
            show_colorbar=bool_env("RENDER_SHOW_COLORBAR", d.show_colorbar),
            show_scale_bar=bool_env("RENDER_SHOW_SCALE_BAR", d.show_scale_bar),
            show_north_arrow=bool_env("RENDER_SHOW_NORTH_ARROW", d.show_north_arrow),
            show_footer=bool_env("RENDER_SHOW_FOOTER", d.show_footer),
            show_radar_marker=bool_env("RENDER_SHOW_RADAR_MARKER", d.show_radar_marker),
            deconflict_labels=bool_env("RENDER_DECONFLICT_LABELS", d.deconflict_labels),
        )
