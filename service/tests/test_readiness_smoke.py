"""The startup smoke render.

Its failure class: cartopy compiled from source records no DT_NEEDED for
libstdc++ while requiring a C++ symbol from it, so the image builds, starts
green, and fails only at first render. Rendering once at startup converts
that into a boot-time failure a readiness probe can see.
"""

from __future__ import annotations

import pathlib
import re

import pytest

from radar_service.config import Config
from radar_service.readiness.checks import check_smoke_decode_l2, check_smoke_render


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


def test_smoke_decode_l2_passes_and_reports_a_real_ray_count() -> None:
    """Covers Level II decode, which smoke_render cannot reach.

    smoke_render decodes Level III through nexrad_level3.py, a different
    reader, so pyart.io.read_nexrad_archive -- the Message-31 parser, the
    per-chunk bz2 decompression, sweep selection and VCP extraction -- runs
    nowhere else at startup.

    Asserts the RAY COUNT, not the sweep count. decode() returns
    extract_sweeps([sweep]), so the sweep count is 1 by construction and
    asserting on it would assert a literal -- it would still pass against a
    stub that never touched pyart. Rays would be 0 there.
    """
    r = check_smoke_decode_l2(Config())
    assert r.status == "pass", r.detail
    assert (r.name, r.kind) == ("smoke_decode_l2", "startup")
    rays = int(re.search(r"(\d+) rays", r.detail).group(1))
    assert rays > 0, r.detail


def test_smoke_decode_l2_is_required_only_when_level_ii_is() -> None:
    """§7.3: a Level III-only deployment must not be held 503 by a Level II
    decode path it never uses -- the same rule check_bucket already honours
    for the s3_l2 bucket. The check still runs and is still reported."""
    assert check_smoke_decode_l2(Config()).required is True
    l3_only = Config(ready_require_sources=frozenset({"l3"}))
    assert check_smoke_decode_l2(l3_only).required is False


def test_smoke_decode_l2_fails_closed_when_the_fixture_is_missing(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    import radar_service.readiness.checks as mod

    def missing() -> object:
        raise FileNotFoundError("l2 fixture missing from the package")

    monkeypatch.setattr(mod, "l2_fixture_path", missing)
    r = check_smoke_decode_l2(Config())
    assert r.status == "fail"
    assert "l2 fixture missing" in r.detail


def test_l2_fixture_path_raises_when_the_file_is_absent(
    monkeypatch: pytest.MonkeyPatch, tmp_path: pathlib.Path
) -> None:
    """The accessor's own guard, which its Level III sibling's tests never run."""
    import radar_service.fixtures as fx

    monkeypatch.setattr(fx, "_HERE", tmp_path)
    with pytest.raises(FileNotFoundError, match="missing from the package"):
        fx.l2_fixture_path()
