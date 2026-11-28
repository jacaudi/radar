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

import os
from dataclasses import dataclass
from typing import NoReturn


def _blank(key: str) -> NoReturn:
    raise ValueError(f"{key} is set but empty; unset it to use the default")


def _bool_env(key: str, default: bool) -> bool:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    return raw.strip().lower() in {"1", "true", "yes", "on"}


def _float_env(key: str, default: float) -> float:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    return float(raw)


def _int_env(key: str, default: int) -> int:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    return int(raw)


@dataclass(frozen=True)
class RenderStyle:
    """Styling knobs, environment-configured, DRAS's defaults."""

    dpi: int = 100
    border_px: int = 15
    vmin: float = -20.0
    vmax: float = 75.0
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
            dpi=_int_env("RENDER_DPI", d.dpi),
            border_px=_int_env("RENDER_BORDER_PX", d.border_px),
            vmin=_float_env("RENDER_VMIN", d.vmin),
            vmax=_float_env("RENDER_VMAX", d.vmax),
            clutter_filter=_bool_env("RENDER_CLUTTER_FILTER", d.clutter_filter),
            clutter_min_dbz=_float_env("RENDER_CLUTTER_MIN_DBZ", d.clutter_min_dbz),
            clutter_min_rhohv=_float_env("RENDER_CLUTTER_MIN_RHOHV", d.clutter_min_rhohv),
            despeckle_size=_int_env("RENDER_DESPECKLE_SIZE", d.despeckle_size),
            show_lakes=_bool_env("RENDER_SHOW_LAKES", d.show_lakes),
            show_borders=_bool_env("RENDER_SHOW_BORDERS", d.show_borders),
            show_cities=_bool_env("RENDER_SHOW_CITIES", d.show_cities),
            cities_max_scalerank=_int_env("RENDER_CITIES_MAX_SCALERANK", d.cities_max_scalerank),
            show_counties=_bool_env("RENDER_SHOW_COUNTIES", d.show_counties),
            show_roads=_bool_env("RENDER_SHOW_ROADS", d.show_roads),
            show_peaks=_bool_env("RENDER_SHOW_PEAKS", d.show_peaks),
            show_colorbar=_bool_env("RENDER_SHOW_COLORBAR", d.show_colorbar),
            show_scale_bar=_bool_env("RENDER_SHOW_SCALE_BAR", d.show_scale_bar),
            show_north_arrow=_bool_env("RENDER_SHOW_NORTH_ARROW", d.show_north_arrow),
            show_footer=_bool_env("RENDER_SHOW_FOOTER", d.show_footer),
            show_radar_marker=_bool_env("RENDER_SHOW_RADAR_MARKER", d.show_radar_marker),
            deconflict_labels=_bool_env("RENDER_DECONFLICT_LABELS", d.deconflict_labels),
        )
