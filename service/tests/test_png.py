import gzip
import io
from datetime import UTC, datetime
from pathlib import Path

import pytest
from PIL import Image

from radar_service.config import Config
from radar_service.fixtures import smoke_fixture_path
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.renderers.png import PngRenderer, render_base_reflectivity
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


@pytest.fixture
def l2_scan() -> DecodedScan:
    from radar_service.sources.level2 import Level2Source

    raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    return Level2Source(bucket="b", region="us-east-1", client=object()).decode(
        raw, _ref("l2", "ATX", "base_reflectivity")
    )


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


def test_footer_adds_height_and_disabling_it_does_not(l2_scan: DecodedScan) -> None:
    """Ported from DRAS's dimensions tests, against the new options split."""
    opts = RenderOptions(width=600, height=650)
    with_footer = Image.open(
        io.BytesIO(render_base_reflectivity(l2_scan, opts, RenderStyle(show_footer=True)))
    )
    without = Image.open(
        io.BytesIO(render_base_reflectivity(l2_scan, opts, RenderStyle(show_footer=False)))
    )
    assert without.height == 650
    assert with_footer.height > without.height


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
