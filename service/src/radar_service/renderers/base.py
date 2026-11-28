"""The Renderer protocol: everything about what goes on the wire.

Two implementors on day one (png, geojson). A renderer consumes a DecodedScan
and knows nothing about which source produced it -- that is what makes the
source x format matrix work.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Protocol, runtime_checkable

from radar_service.config import Config
from radar_service.model import DecodedScan, RenderOptions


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

    def render(self, scan: DecodedScan, opts: RenderOptions, config: Config) -> RenderResult:
        """Render one scan. Raises ServiceError on failure."""
        ...
