"""Non-meteorological echo removal, shared by every renderer.

This lived inside png.py, which meant the PNG discarded the noise floor,
low-rhohv returns and speckle while the GeoJSON renderer contoured all of it
raw -- the same class of divergence as the colormap: one contract, two
siblings, only one of them honoring it. Where a gate is *drawn* differs per
format; whether a gate is METEOROLOGICAL does not.
"""

from __future__ import annotations

from typing import Any

import numpy as np
import pyart  # type: ignore[import-untyped]

from radar_service.renderers.style import RenderStyle


def build_clutter_filter(radar: Any, style: RenderStyle, field_name: str) -> Any:
    """Construct a Py-ART GateFilter for non-meteorological echo removal.

    Stack:
      1. exclude_invalid: drops missing/masked gates outright.
      2. exclude_below(field, clutter_min_dbz): kills noise floor and most
         clutter, biology, and weak returns.
      3. exclude_below(cross_correlation_ratio, clutter_min_rhohv): the
         dual-pol "is this meteorological?" test. Real precip >~0.95;
         non-met <~0.85. Skipped when the product carries no rhohv field,
         which is every Level III NIDS product.
      4. despeckle_field: drops isolated single-gate noise pixels left
         over after the threshold passes.

    ``field_name`` -- not a hardcoded "reflectivity" -- because both renderers
    key off scan.field_name to stay source-agnostic.
    """
    gf = pyart.filters.GateFilter(radar)
    gf.exclude_invalid(field_name)
    gf.exclude_below(field_name, style.clutter_min_dbz)
    if "cross_correlation_ratio" in radar.fields:
        gf.exclude_below("cross_correlation_ratio", style.clutter_min_rhohv)
    pyart.correct.despeckle_field(radar, field_name, gatefilter=gf, size=style.despeckle_size)
    return gf


def excluded_mask(radar: Any, style: RenderStyle, field_name: str) -> np.ndarray[Any, Any] | None:
    """The gates the filter rejects, as a boolean array, or None when off.

    For renderers that mask their own data rather than handing a GateFilter
    to Py-ART's plotting layer.
    """
    if not style.clutter_filter:
        return None
    mask: np.ndarray[Any, Any] = build_clutter_filter(radar, style, field_name).gate_excluded
    return mask
