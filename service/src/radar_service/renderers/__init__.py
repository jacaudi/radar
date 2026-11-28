"""Renderer registry. A new renderer is a new module plus one entry here."""

from __future__ import annotations

from radar_service.errors import ServiceError
from radar_service.renderers.base import Renderer, RenderResult

RENDERER_NAMES: tuple[str, ...] = ("png", "geojson")
DEFAULT_RENDERER = "png"


def get_renderer(name: str) -> Renderer:
    """Construct a renderer by name.

    Task 9 adds the "png" branch along with png.py. Until then this builds the
    renderers that exist: a branch importing a module the next task creates is
    analysed by mypy --strict regardless of runtime reachability, so it needs
    two narrow ignores that someone has to remember to delete. RENDERER_NAMES
    still advertises both, because it is the wire contract the HTTP layer
    validates against and it does not change between tasks.
    """
    if name == "geojson":
        from radar_service.renderers.geojson import GeoJsonRenderer

        return GeoJsonRenderer()
    raise ServiceError("unsupported", f"format must be one of {list(RENDERER_NAMES)}")


__all__ = [
    "DEFAULT_RENDERER",
    "RENDERER_NAMES",
    "RenderResult",
    "Renderer",
    "get_renderer",
]
