"""Static checks: the failure classes that make an image start green and fail later."""

from __future__ import annotations

from pathlib import Path

import pytest

from radar_service.readiness.checks import (
    PHYSICAL_10M,
    PHYSICAL_50M,
    RAW_10M,
    STATIC_CHECKS,
    check_cartopy_cache,
    check_mpl_configdir,
    check_pyart_import,
    check_sites_table,
    timed,
)


def test_sites_table_passes_and_reports_the_count() -> None:
    r = check_sites_table()
    assert (r.status, r.name, r.kind, r.required) == ("pass", "sites_table", "static", True)
    assert "163" in r.detail


def test_pyart_import_reports_versions_and_the_backend() -> None:
    r = check_pyart_import()
    assert r.status == "pass"
    assert "Agg" in r.detail


def test_mpl_configdir_uses_the_env_var_not_a_literal_path(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    """Containerization moved MPLCONFIGDIR to /opt/share/matplotlib; the spec
    predates that, so the check must read the variable the process uses."""
    monkeypatch.setenv("MPLCONFIGDIR", str(tmp_path))
    r = check_mpl_configdir()
    assert r.status == "pass"
    assert str(tmp_path) in r.detail


def test_mpl_configdir_fails_when_the_directory_is_not_writable(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    target = tmp_path / "ro"
    target.mkdir()
    target.chmod(0o500)
    monkeypatch.setenv("MPLCONFIGDIR", str(target))
    try:
        r = check_mpl_configdir()
        assert r.status == "fail"
    finally:
        target.chmod(0o700)


def test_mpl_configdir_fails_when_the_variable_is_unset(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("MPLCONFIGDIR", raising=False)
    assert check_mpl_configdir().status == "fail"


def test_cartopy_cache_checks_every_warmed_layer() -> None:
    """Three of nine would pass while add_counties and add_roads still fail."""
    r = check_cartopy_cache()
    assert r.status == "pass", r.detail
    expected = len(PHYSICAL_50M) + len(PHYSICAL_10M) + len(RAW_10M) + 1  # +1 = populated_places
    assert f"{expected} Natural Earth layers" in r.detail


def test_timed_converts_an_exception_into_a_failed_check() -> None:
    """A check that raises must not take the probe handler down with it."""

    def boom() -> str:
        raise RuntimeError("disk on fire")

    r = timed("explodey", "static", True, boom)
    assert r.status == "fail"
    assert "disk on fire" in r.detail
    assert r.latency_ms >= 0.0


def test_timed_records_the_detail_a_passing_check_returns() -> None:
    r = timed("fine", "static", True, lambda: "all good")
    assert (r.status, r.detail) == ("pass", "all good")


def test_static_checks_carry_their_result_name_in_document_order() -> None:
    """The refresher retries a FAILED static check by name, so the name is
    carried on the entry rather than recovered from the function's __name__:
    a wrapped or substituted check would otherwise miss the lookup silently."""
    assert [name for name, _fn in STATIC_CHECKS] == [
        "sites_table",
        "pyart_import",
        "mpl_configdir",
        "cartopy_cache",
    ]
    assert [fn for _name, fn in STATIC_CHECKS] == [
        check_sites_table,
        check_pyart_import,
        check_mpl_configdir,
        check_cartopy_cache,
    ]


def test_cartopy_cache_fails_instead_of_downloading_a_missing_layer(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    """shapereader.natural_earth DOWNLOADS a layer it cannot find.

    A readiness check that fetches ~100 MB at startup instead of reporting a
    broken cache passes on the exact cache miss it exists to catch -- and the
    unit suite never touches the network.
    """
    import cartopy

    monkeypatch.setitem(cartopy.config, "pre_existing_data_dir", tmp_path)
    monkeypatch.setitem(cartopy.config, "data_dir", tmp_path)
    r = check_cartopy_cache()
    assert r.status == "fail"
    assert "not in the warmed cache" in r.detail
