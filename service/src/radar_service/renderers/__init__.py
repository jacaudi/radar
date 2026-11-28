"""Renderer registry. A new renderer is a new module plus one entry here."""

from __future__ import annotations

from radar_service.errors import ServiceError
from radar_service.renderers.base import Renderer, RenderResult

RENDERER_NAMES: tuple[str, ...] = ("png", "geojson")
DEFAULT_RENDERER = "png"


def get_renderer(name: str) -> Renderer:
    """Construct a renderer by name."""
    if name == "geojson":
        from radar_service.renderers.geojson import GeoJsonRenderer

        return GeoJsonRenderer()
    if name == "png":
        from radar_service.renderers.png import PngRenderer

        return PngRenderer()
    raise ServiceError("unsupported", f"format must be one of {list(RENDERER_NAMES)}")


__all__ = [
    "DEFAULT_RENDERER",
    "RENDERER_NAMES",
    "RenderResult",
    "Renderer",
    "get_renderer",
]
