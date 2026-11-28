"""The startup smoke render.

Its failure class: cartopy compiled from source records no DT_NEEDED for
libstdc++ while requiring a C++ symbol from it, so the image builds, starts
green, and fails only at first render. Rendering once at startup converts
that into a boot-time failure a readiness probe can see.
"""

from __future__ import annotations

import pytest

from radar_service.config import Config
from radar_service.readiness.checks import check_smoke_render


def test_smoke_render_passes_and_names_both_formats() -> None:
    r = check_smoke_render(Config())
    assert r.status == "pass", r.detail
    assert (r.name, r.kind, r.required) == ("smoke_render", "startup", True)
    assert "png" in r.detail and "geojson" in r.detail


def test_smoke_render_reports_a_real_latency() -> None:
    """A PNG render is seconds, not microseconds; a zero would mean it no-opped."""
    assert check_smoke_render(Config()).latency_ms > 1.0


def test_smoke_render_fails_closed_when_the_fixture_is_missing(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    import radar_service.readiness.checks as mod

    def missing() -> object:
        raise FileNotFoundError("smoke fixture missing from the package")

    monkeypatch.setattr(mod, "smoke_fixture_path", missing)
    r = check_smoke_render(Config())
    assert r.status == "fail"
    assert "smoke fixture missing" in r.detail
