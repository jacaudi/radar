import gzip
import io
from collections.abc import Iterator
from dataclasses import replace
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any

import matplotlib.pyplot as plt
import numpy as np
import pytest
from cartopy.mpl.gridliner import Gridliner  # type: ignore[import-untyped]
from matplotlib.figure import Figure
from PIL import Image

from radar_service.config import Config
from radar_service.fixtures import smoke_fixture_path
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.renderers import basemap, furniture, png
from radar_service.renderers.png import PngRenderer, _render_figure, render_base_reflectivity
from radar_service.renderers.style import RenderStyle
from radar_service.sites import resolve

FIXTURES = Path(__file__).parent / "fixtures"
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)
PNG_MAGIC = b"\x89PNG\r\n\x1a\n"


def _ref(source: str, site: str, product: str) -> ScanRef:
    resolved = resolve(site)
    assert resolved is not None
    return ScanRef(
        source=source,
        site=resolved,
        product=product,
        requested_product=product,
        identity="x",
        scan_time=WHEN,
        uploaded_at=WHEN,
        complete=True,
        locator=("k",),
    )


def _decode_l2() -> DecodedScan:
    from radar_service.sources.level2 import Level2Source

    raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    return Level2Source(bucket="b", region="us-east-1", client=object()).decode(
        raw, _ref("l2", "ATX", "base_reflectivity")
    )


@pytest.fixture
def l2_scan() -> DecodedScan:
    return _decode_l2()


@pytest.fixture(scope="module")
def default_figure() -> Iterator[tuple[Figure, Any]]:
    """One default render of the KATX fixture, drawn and left open.

    Shared by the layout tests below because a render takes seconds. They
    read the figure and never change it.
    """
    fig, ax = _render_figure(_decode_l2(), RenderOptions(), RenderStyle())
    fig.canvas.draw()
    yield fig, ax
    plt.close(fig)


def _colorbar_axes(fig: Figure) -> Any:
    """The axes that carries the "dBZ" unit: wherever the colour bar is."""
    for axes in fig.axes:
        if any(text.get_text() == "dBZ" for text in axes.texts):
            return axes
    raise AssertionError('no axes carries a "dBZ" label')


@pytest.fixture
def l3_scan() -> DecodedScan:
    from radar_service.sources.level3 import Level3Source

    raw = smoke_fixture_path().read_bytes()
    return Level3Source(bucket="b", region="us-east-1", client=object()).decode(
        raw, _ref("l3", "TLX", "N0B")
    )


def test_renders_png_from_level2(l2_scan: DecodedScan) -> None:
    assert PngRenderer().render(l2_scan, RenderOptions(), Config()).payload[:8] == PNG_MAGIC


def test_renders_png_from_level3(l3_scan: DecodedScan) -> None:
    """The new matrix cell: a Level III product rendered as a PNG."""
    assert PngRenderer().render(l3_scan, RenderOptions(), Config()).payload[:8] == PNG_MAGIC


def test_level3_render_survives_a_missing_rhohv_field(l3_scan: DecodedScan) -> None:
    assert "cross_correlation_ratio" not in l3_scan.radar.fields
    assert len(PngRenderer().render(l3_scan, RenderOptions(), Config()).payload) > 1000


def test_dimensions_match_the_requested_width(l2_scan: DecodedScan) -> None:
    result = PngRenderer().render(l2_scan, RenderOptions(width=600, height=650), Config())
    assert Image.open(io.BytesIO(result.payload)).width == 600


@pytest.mark.parametrize(
    ("style", "want"),
    [
        (RenderStyle(show_colorbar=True, show_footer=True), (0, 50, 88)),
        (RenderStyle(show_colorbar=False, show_footer=True), (0, 0, 88)),
        # With the footer off, its line moves to a title strip above the map.
        (RenderStyle(show_colorbar=True, show_footer=False), (30, 50, 0)),
        (RenderStyle(show_colorbar=False, show_footer=False), (30, 0, 0)),
        # Every strip is sized for its text, which is set in points: at twice
        # the dpi the same text needs twice the pixels.
        (RenderStyle(dpi=200), (0, 100, 176)),
    ],
)
def test_each_strip_around_the_map_adds_its_own_height(
    style: RenderStyle, want: tuple[int, int, int]
) -> None:
    """The requested height is the MAP's. The (title, colour bar, footer)
    strips each add their own height, and each depends only on its switch."""
    assert png._strip_heights(RenderOptions(width=1000, height=1100), style) == want


def test_a_short_map_keeps_a_footer_strip_tall_enough_for_its_text() -> None:
    """The footer strip was 8% of the map: 16 px at height=200, under one line
    of 12 pt text."""
    assert png._strip_heights(RenderOptions(width=200, height=200), RenderStyle()) == (0, 50, 88)


def test_with_the_footer_off_the_scan_time_is_whole_and_above_the_map(
    l2_scan: DecodedScan,
) -> None:
    """With the footer off, the scan time was an axes title drawn into the
    15 px border above the map, and the image's top edge cut it in half."""
    when = l2_scan.scan_time.strftime("%H:%M")
    fig, ax = _render_figure(l2_scan, RenderOptions(), RenderStyle(show_footer=False))
    try:
        fig.canvas.draw()
        renderer = fig.canvas.get_renderer()
        lines = [ax.title, *(text for axes in fig.axes for text in axes.texts)]
        line = next(text for text in lines if when in text.get_text())
        box = line.get_window_extent(renderer)
        frame = ax.get_window_extent()
        _width, height = fig.canvas.get_width_height()
        assert box.y1 <= height, f"the line spans y {box.y0:.0f}..{box.y1:.0f} of {height}"
        assert box.y0 >= frame.y1, f"the line starts at y {box.y0:.0f}, the map ends {frame.y1:.0f}"
        for other in fig.axes:
            if other is not ax:
                assert not frame.overlaps(other.get_window_extent())
    finally:
        plt.close(fig)


def _footer_text(fig: Figure) -> Any:
    """The footer's one line: the text in the axes that carries no other."""
    for axes in fig.axes:
        if len(axes.texts) == 1 and "UTC" in axes.texts[0].get_text():
            return axes.texts[0]
    raise AssertionError("no footer line")


def test_the_footer_line_fits_every_allowed_width(l2_scan: DecodedScan) -> None:
    """One 12 pt line measured 606 px, so at width=400 both ends were cut off,
    and width may be as small as 200. Fields are dropped as the width falls;
    the site and the scan time survive at every width."""
    when = l2_scan.scan_time.strftime("%H:%M UTC")
    for width in range(200, 1001, 50):
        fig = plt.figure(figsize=(width / 100, furniture.FOOTER_STRIP_IN), dpi=100)
        try:
            furniture.add_scan_line(fig.add_axes((0, 0, 1, 1)), l2_scan, service_version="0.1.0")
            fig.canvas.draw()
            line = _footer_text(fig)
            box = line.get_window_extent(fig.canvas.get_renderer())
            assert box.x0 >= 0 and box.x1 <= width, (width, line.get_text())
            assert l2_scan.site.code in line.get_text(), (width, line.get_text())
            assert when in line.get_text(), (width, line.get_text())
        finally:
            plt.close(fig)


def test_a_wide_footer_keeps_every_field(default_figure: tuple[Figure, Any]) -> None:
    fig, _ax = default_figure
    text = _footer_text(fig).get_text()
    assert "base reflectivity" in text and "radar " in text, text


@pytest.mark.parametrize(
    ("version", "want"),
    [
        ("0.1.0", "radar v0.1.0"),
        # A git tag passed straight through must not become "vv0.2.0".
        ("v0.2.0", "radar v0.2.0"),
        # An image built without a release version printed "radar vdevelopment".
        ("development", "radar development"),
    ],
)
def test_the_footer_prefixes_v_only_to_a_version_number(
    l2_scan: DecodedScan, version: str, want: str
) -> None:
    assert furniture.scan_lines(l2_scan, version)[0].endswith(f"•  {want}")


def test_the_footer_of_a_200_px_render_is_inside_the_image(l2_scan: DecodedScan) -> None:
    fig, _ax = _render_figure(l2_scan, RenderOptions(width=200, height=200), RenderStyle())
    try:
        fig.canvas.draw()
        box = _footer_text(fig).get_window_extent(fig.canvas.get_renderer())
        width, height = fig.canvas.get_width_height()
        assert box.x0 >= 0 and box.x1 <= width and box.y0 >= 0 and box.y1 <= height, box
    finally:
        plt.close(fig)


def test_the_default_image_is_the_map_plus_both_strips(
    default_figure: tuple[Figure, Any],
) -> None:
    fig, _ax = default_figure
    assert fig.canvas.get_width_height() == (1000, 1100 + 50 + 88)


def test_the_colour_bar_sits_under_the_map_and_spans_its_frame(
    default_figure: tuple[Figure, Any],
) -> None:
    fig, ax = default_figure
    frame = ax.get_window_extent()
    bar = _colorbar_axes(fig).get_window_extent()
    assert bar.x0 == pytest.approx(frame.x0, abs=0.5)
    assert bar.x1 == pytest.approx(frame.x1, abs=0.5)
    # Figure pixels count up from the bottom: the bar's top is below the map's
    # bottom edge.
    assert bar.y1 <= frame.y0


def test_nothing_is_drawn_over_the_map(default_figure: tuple[Figure, Any]) -> None:
    """An inset colour bar hides whatever is under it; on KATX that was the
    open water in the bottom-left corner."""
    fig, ax = default_figure
    frame = ax.get_window_extent()
    assert ax.child_axes == []
    for other in fig.axes:
        if other is not ax:
            assert not frame.overlaps(other.get_window_extent())


def test_the_colour_bar_is_ticked_every_ten_dbz(default_figure: tuple[Figure, Any]) -> None:
    fig, _ax = default_figure
    assert list(_colorbar_axes(fig).get_xticks()) == [10, 20, 30, 40, 50, 60, 70]


def test_the_unit_label_is_whole_and_clear_of_the_tick_labels(
    default_figure: tuple[Figure, Any],
) -> None:
    """The label was once placed from the inset's position before the inset
    had one. It landed at the map's right edge and the image cut it to "d"."""
    fig, _ax = default_figure
    renderer = fig.canvas.get_renderer()
    bar = _colorbar_axes(fig)
    unit = next(text for text in bar.texts if text.get_text() == "dBZ")
    box = unit.get_window_extent(renderer)
    width, height = fig.canvas.get_width_height()
    assert box.x0 >= 0 and box.x1 <= width, f"the label spans x {box.x0:.0f}..{box.x1:.0f}"
    assert box.y0 >= 0 and box.y1 <= height, f"the label spans y {box.y0:.0f}..{box.y1:.0f}"
    for axes in fig.axes:
        for label in axes.get_xticklabels():
            if label.get_text():
                assert not box.overlaps(label.get_window_extent(renderer)), label.get_text()


@pytest.mark.parametrize(
    ("vmin", "vmax", "bar_width_in", "want"),
    [
        (5.0, 75.0, 9.7, [10, 20, 30, 40, 50, 60, 70]),
        # 70 would sit at the bar's right end, under the unit.
        (5.0, 70.0, 9.7, [10, 20, 30, 40, 50, 60]),
        (-20.0, 75.0, 9.7, [-20, -10, 0, 10, 20, 30, 40, 50, 60, 70]),
        # A 200 px wide image: the unit takes the same inches of a short bar.
        (5.0, 75.0, 1.7, [10, 20, 30, 40, 50]),
    ],
)
def test_colour_bar_ticks_leave_the_right_end_for_the_unit(
    vmin: float, vmax: float, bar_width_in: float, want: list[int]
) -> None:
    assert furniture.colorbar_ticks(vmin, vmax, bar_width_in) == want


def test_no_latitude_longitude_grid_is_drawn(l3_scan: DecodedScan) -> None:
    """Py-ART draws a grid unless told not to, and only inside its default box
    of 30-45N, 110-76W. TLX is inside it and KATX is not, so one site got lines
    and labels and the other got neither; and the labels land outside the map
    frame, where the strips under the map cut them off."""
    fig, ax = _render_figure(l3_scan, RenderOptions(), RenderStyle())
    try:
        fig.canvas.draw()
        gridliners = [artist for artist in ax.artists if isinstance(artist, Gridliner)]
        # A GeoAxes keeps its two axis objects hidden; Py-ART's grid labels
        # were drawn by switching them on.
        assert (gridliners, ax.xaxis.get_visible(), ax.yaxis.get_visible()) == ([], False, False)
    finally:
        plt.close(fig)


def test_the_scale_bar_label_has_a_white_halo(default_figure: tuple[Figure, Any]) -> None:
    """City and peak labels survive over reflectivity on a white stroke. The
    "20 km" label had none, and on KSGF it sat over echoes, hard to read."""
    from matplotlib.patheffects import Stroke

    _fig, ax = default_figure
    label = next(text for text in ax.texts if text.get_text() == "20 km")
    halos = [
        effect
        for effect in label.get_path_effects()
        if isinstance(effect, Stroke) and effect._gc.get("foreground") == "white"
    ]
    assert halos, label.get_path_effects()


def test_water_reaches_the_bottom_edge_of_the_map(default_figure: tuple[Figure, Any]) -> None:
    """KATX's default view has open Pacific in its bottom-left corner. The
    water fill used to stop short of the frame there and leave it white."""
    fig, ax = default_figure
    pixels = np.asarray(fig.canvas.buffer_rgba())
    frame = ax.get_window_extent()
    # The buffer's rows count down from the top; the frame's count up.
    left = round(frame.x0) + 4
    bottom = pixels.shape[0] - round(frame.y0) - 4
    corner = pixels[bottom - 30 : bottom, left : left + 30, :3]
    water = [int(basemap.WATER_COLOR[i : i + 2], 16) for i in (1, 3, 5)]
    assert (corner == water).all(), f"corner colours: {np.unique(corner.reshape(-1, 3), axis=0)}"


@pytest.mark.parametrize("show_footer", [True, False], ids=["footer", "title"])
def test_the_image_does_not_depend_on_when_it_was_rendered(
    l2_scan: DecodedScan, show_footer: bool
) -> None:
    """The PNG is cached, so anything time-relative drawn into it is wrong for
    every later caller. The footer (or, with the footer off, the title) once
    printed the scan's age at render start: "age 3s" on an image the header
    called 38.8s old, and still "age 3s" on every cache hit after. Live age is
    the X-Radar-Metadata header's job."""
    renderer = PngRenderer(RenderStyle(show_footer=show_footer))
    opts = RenderOptions(width=400, height=400)
    now = datetime.now(UTC)
    fresh = renderer.render(replace(l2_scan, uploaded_at=now), opts, Config())
    stale = renderer.render(replace(l2_scan, uploaded_at=now - timedelta(hours=1)), opts, Config())
    assert fresh.payload == stale.payload


def test_clutter_filter_changes_the_output(l2_scan: DecodedScan) -> None:
    opts = RenderOptions(width=500, height=500)
    on = render_base_reflectivity(l2_scan, opts, RenderStyle(clutter_filter=True))
    off = render_base_reflectivity(l2_scan, opts, RenderStyle(clutter_filter=False))
    assert on != off


def test_bbox_describes_the_data_not_the_view(l2_scan: DecodedScan) -> None:
    wide = PngRenderer().render(l2_scan, RenderOptions(range_km=400.0), Config())
    narrow = PngRenderer().render(l2_scan, RenderOptions(range_km=50.0), Config())
    recentered = PngRenderer().render(
        l2_scan, RenderOptions(center_lat=45.0, center_lon=-120.0), Config()
    )
    assert wide.bbox == narrow.bbox == recentered.bbox
    assert wide.bbox is not None and len(wide.bbox) == 4


def test_peaks_are_keyed_on_the_icao_not_the_code(l2_scan: DecodedScan) -> None:
    from radar_service.renderers import basemap

    assert l2_scan.site.code == "ATX"
    assert l2_scan.site.icao == "KATX"
    assert "KATX" in basemap._PEAKS_BY_STATION
    assert "ATX" not in basemap._PEAKS_BY_STATION


def test_render_honors_the_scans_field_name_not_a_hardcoded_reflectivity(
    l2_scan: DecodedScan,
) -> None:
    """m3: the clutter filter and plot_ppi_map must key off scan.field_name.
    Renaming the fixture's field and pointing field_name at the new name
    would KeyError inside Py-ART if either call site still hardcoded
    "reflectivity"."""
    radar = l2_scan.radar
    data = radar.fields.pop("reflectivity")
    radar.fields["custom_field"] = data
    scan = DecodedScan(
        radar=radar,
        site=l2_scan.site,
        source=l2_scan.source,
        product=l2_scan.product,
        requested_product=l2_scan.requested_product,
        scan_time=l2_scan.scan_time,
        elevation_deg=l2_scan.elevation_deg,
        vcp=l2_scan.vcp,
        field_name="custom_field",
        complete=l2_scan.complete,
        uploaded_at=l2_scan.uploaded_at,
    )
    result = PngRenderer().render(scan, RenderOptions(), Config())
    assert result.payload[:8] == PNG_MAGIC


def test_no_reference_to_station_id_survives_the_port() -> None:
    """DecodedScan has `site`, not `station_id`; a stale reference raises only
    at render time, and only when show_footer is on."""
    import pathlib

    import radar_service.renderers.png as png_module

    assert "station_id" not in pathlib.Path(png_module.__file__).read_text(encoding="utf-8")
