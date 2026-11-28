import matplotlib.pyplot as plt
import pytest

from radar_service.renderers import basemap, furniture, views
from radar_service.renderers.style import RenderStyle


def test_style_defaults_match_dras() -> None:
    """Every default is DRAS's, so ported PNG output is unchanged.

    ONE DELIBERATE DIVERGENCE: vmin is 5.0, not DRAS's -20.0. DRAS's value
    stretched NWSRef so its green band fell at 0-15 dBZ, below the 15 dBZ
    clutter floor -- light rain rendered yellow and green never appeared.
    The colour meanings are pinned in tests/test_colorscale.py.
    """
    s = RenderStyle()
    assert (s.dpi, s.border_px, s.vmin, s.vmax) == (100, 15, 5.0, 75.0)
    assert (s.clutter_filter, s.clutter_min_dbz, s.clutter_min_rhohv) == (True, 15.0, 0.85)
    assert (s.despeckle_size, s.cities_max_scalerank) == (10, 8)
    for flag in (
        "show_lakes",
        "show_borders",
        "show_cities",
        "show_counties",
        "show_roads",
        "show_peaks",
        "show_colorbar",
        "show_scale_bar",
        "show_north_arrow",
        "show_footer",
        "show_radar_marker",
        "deconflict_labels",
    ):
        assert getattr(s, flag) is True, flag


def test_style_reads_the_environment(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("RENDER_SHOW_ROADS", "false")
    monkeypatch.setenv("RENDER_CLUTTER_MIN_DBZ", "22.5")
    monkeypatch.setenv("RENDER_DPI", "150")
    s = RenderStyle.from_env()
    assert s.show_roads is False
    assert s.clutter_min_dbz == 22.5
    assert s.dpi == 150


def test_style_set_but_blank_is_an_error(monkeypatch: pytest.MonkeyPatch) -> None:
    """Task 3's Config idiom: unset falls back to the default, set-but-blank
    is an error. A rendered-but-empty Helm value must not silently apply the
    default -- it should fail startup instead."""
    monkeypatch.setenv("RENDER_DPI", "")
    with pytest.raises(ValueError, match="RENDER_DPI"):
        RenderStyle.from_env()


def test_zero_dpi_is_rejected(monkeypatch: pytest.MonkeyPatch) -> None:
    """m1: dpi=0 divides into png.py's figsize computation. Before this
    fix, style.py's own _int_env had no minimum bound at all, so this
    crashed at render time (ZeroDivisionError) instead of at startup."""
    monkeypatch.setenv("RENDER_DPI", "0")
    with pytest.raises(ValueError, match="RENDER_DPI"):
        RenderStyle.from_env()


def test_unrecognized_boolean_spelling_is_rejected_not_silently_false(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """m1: before this fix, style.py's own _bool_env mapped ANY string that
    wasn't a recognized truthy spelling to False -- so a typo like "flase"
    silently disabled roads instead of failing startup."""
    monkeypatch.setenv("RENDER_SHOW_ROADS", "flase")
    with pytest.raises(ValueError, match="RENDER_SHOW_ROADS"):
        RenderStyle.from_env()


def test_the_nwsref_colormap_name_is_the_unprefixed_one() -> None:
    """Py-ART 2.x dropped the pyart_ prefix; the prefixed name raises."""
    import pyart  # noqa: F401 - importing registers the colormaps

    assert "NWSRef" in plt.colormaps()
    assert "pyart_NWSRef" not in plt.colormaps()


def test_no_source_file_still_references_a_prefixed_colormap() -> None:
    import pathlib

    root = pathlib.Path(furniture.__file__).parent
    for path in root.glob("*.py"):
        assert "pyart_NWSRef" not in path.read_text(encoding="utf-8"), path


def test_views_resolve_by_three_char_code_any_case() -> None:
    for value in ("ATX", "atx", "KATX", "katx"):
        preset = views.resolve(value, "metro")
        assert preset is not None, value
        assert -180.0 <= preset.center_lon <= 180.0
        assert -90.0 <= preset.center_lat <= 90.0
        assert preset.range_km > 0


def test_views_resolve_returns_none_for_unknown_combinations() -> None:
    assert views.resolve("ATX", None) is None
    assert views.resolve("ATX", "nope") is None
    assert views.resolve("TLX", "metro") is None  # no preset for TLX


def test_peaks_are_keyed_on_icao_not_the_three_char_code() -> None:
    keys = list(basemap._PEAKS_BY_STATION)
    assert keys, "the peak table should not be empty"
    assert all(len(k) == 4 for k in keys), keys


def test_add_north_arrow_works_on_a_plain_axes() -> None:
    """add_north_arrow draws in axes coordinates only."""
    fig, ax = plt.subplots()
    try:
        furniture.add_north_arrow(ax)
    finally:
        plt.close(fig)


def test_add_scale_bar_needs_a_projected_axes() -> None:
    """add_scale_bar calls ax.get_extent(crs=...), which is cartopy GeoAxes
    API -- a bare matplotlib Axes raises AttributeError. Build the real thing
    rather than concluding the helper is broken."""
    import cartopy.crs as ccrs

    fig = plt.figure()
    try:
        ax = fig.add_subplot(1, 1, 1, projection=ccrs.PlateCarree())
        ax.set_extent([-123.5, -121.5, 47.5, 49.0], crs=ccrs.PlateCarree())
        furniture.add_scale_bar(ax, length_km=20.0)
    finally:
        plt.close(fig)
