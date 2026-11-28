"""Renderer registry. A new renderer is a new module plus one entry here."""

from __future__ import annotations

from radar_service.errors import ServiceError
from radar_service.renderers.base import Renderer, RenderResult

RENDERER_NAMES: tuple[str, ...] = ("png", "geojson")
DEFAULT_RENDERER = "png"


def get_renderer(name: str) -> Renderer:
    if name == "geojson":
        from radar_service.renderers.geojson import GeoJsonRenderer

        return GeoJsonRenderer()
    if name == "png":
        # png.py does not exist until Task 9. mypy --strict analyzes this
        # branch statically regardless of runtime reachability, so it needs
        # the same two narrow, coded ignores as any unresolved import: one at
        # the import line, one at the call site that returns its Any result.
        # Both become genuinely unused once Task 9 adds a typed module, at
        # which point mypy's --warn-unused-ignores will flag and remove them.
        from radar_service.renderers.png import PngRenderer  # type: ignore[import-untyped]

        return PngRenderer()  # type: ignore[no-any-return]
    raise ServiceError("unsupported", f"format must be one of {list(RENDERER_NAMES)}")


__all__ = [
    "DEFAULT_RENDERER",
    "RENDERER_NAMES",
    "RenderResult",
    "Renderer",
    "get_renderer",
]
