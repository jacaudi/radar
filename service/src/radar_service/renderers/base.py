"""The Renderer protocol: everything about what goes on the wire.

Two implementors on day one (png, geojson). A renderer consumes a DecodedScan
and knows nothing about which source produced it -- that is what makes the
source x format matrix work.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any, Protocol, runtime_checkable

import numpy as np

from radar_service.config import Config
from radar_service.model import DecodedScan, RenderOptions


def extent_of(lon: np.ndarray[Any, Any], lat: np.ndarray[Any, Any]) -> list[float]:
    """The lon/lat bounding box of a set of gates, GeoJSON-ordered.

    Lives here because both renderers must produce the SAME bbox for the
    same scan: it describes the DATA extent, not the rendered view, and a
    center/range override must not change it. Two copies of this arithmetic
    would let RenderResult.bbox quietly mean two different things depending
    on the requested format.
    """
    return [
        float(lon.min()),
        float(lat.min()),
        float(lon.max()),
        float(lat.max()),
    ]


@dataclass(frozen=True)
class RenderResult:
    """Rendered bytes plus the data extent they describe."""

    payload: bytes
    bbox: list[float] | None


@runtime_checkable
class Renderer(Protocol):
    name: str
    media_type: str
    accepts_view_options: bool
    # The mirror of accepts_view_options. A renderer declares which
    # per-request knobs it honours, so the service can reject the rest
    # loudly instead of silently ignoring them -- and a third renderer
    # answers both questions for itself rather than editing a sibling.
    accepts_min_dbz: bool

    def render(self, scan: DecodedScan, opts: RenderOptions, config: Config) -> RenderResult:
        """Render one scan. Raises ServiceError on failure."""
        ...
