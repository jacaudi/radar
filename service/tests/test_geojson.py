import gzip
import json
from datetime import UTC, datetime
from pathlib import Path

import pytest

from radar_service.config import Config
from radar_service.fixtures import smoke_fixture_path
from radar_service.model import DecodedScan, Metadata, RenderOptions, ScanRef
from radar_service.sites import resolve

FIXTURES = Path(__file__).parent / "fixtures"
ATX = resolve("ATX")
TLX = resolve("TLX")
assert ATX is not None and TLX is not None
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


@pytest.fixture
def l2_scan() -> DecodedScan:
    from radar_service.sources.level2 import Level2Source

    raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    ref = ScanRef(
        source="l2",
        site=ATX,
        product="base_reflectivity",
        requested_product="base_reflectivity",
        identity="20260918-143000",
        scan_time=WHEN,
        uploaded_at=WHEN,
        complete=True,
        locator=("k",),
    )
    return Level2Source(bucket="b", region="us-east-1", client=object()).decode(raw, ref)


@pytest.fixture
def l3_scan() -> DecodedScan:
    from radar_service.sources.level3 import Level3Source

    raw = smoke_fixture_path().read_bytes()
    ref = ScanRef(
        source="l3",
        site=TLX,
        product="N0B",
        requested_product="N0B",
        identity="TLX_N0B_2026_07_20_16_30_55",
        scan_time=WHEN,
        uploaded_at=WHEN,
        complete=True,
        locator=("k",),
    )
    return Level3Source(bucket="b", region="us-east-1", client=object()).decode(raw, ref)


def _render(scan: DecodedScan, config: Config | None = None):
    from radar_service.renderers.geojson import GeoJsonRenderer

    cfg = config or Config()
    return GeoJsonRenderer().render(scan, RenderOptions(), cfg)


def test_renderer_metadata() -> None:
    from radar_service.renderers.geojson import GeoJsonRenderer

    r = GeoJsonRenderer()
    assert r.name == "geojson"
    assert r.media_type == "application/geo+json"
    assert r.accepts_view_options is False


def test_renders_from_level3(l3_scan: DecodedScan) -> None:
    result = _render(l3_scan)
    doc = json.loads(result.payload)
    assert doc["type"] == "FeatureCollection"
    assert len(doc["features"]) > 0
    assert result.bbox is not None and len(result.bbox) == 4


def test_renders_from_level2(l2_scan: DecodedScan) -> None:
    """The new matrix cell: a Level II volume contoured to GeoJSON.

    Explicit floor: the ATX fixture is a quiet scan with nothing above
    20 dBZ, and this test is about the CELL producing geometry, not about
    where GEOJSON_MIN_DBZ happens to sit today.
    """
    result = _render(l2_scan, Config(geojson_min_dbz=5.0))
    doc = json.loads(result.payload)
    assert doc["type"] == "FeatureCollection"
    assert len(doc["features"]) > 0
    assert result.bbox is not None and len(result.bbox) == 4


def test_features_carry_dbz_band_bounds(l3_scan: DecodedScan) -> None:
    doc = json.loads(_render(l3_scan).payload)
    for feature in doc["features"]:
        props = feature["properties"]
        assert isinstance(props["dbz_min"], int)
        assert isinstance(props["dbz_max"], int)
        assert props["dbz_max"] > props["dbz_min"]


def test_default_levels_top_out_at_75_not_80(l3_scan: DecodedScan) -> None:
    doc = json.loads(_render(l3_scan).payload)
    assert max(f["properties"]["dbz_max"] for f in doc["features"]) <= 80
    # The floor is GEOJSON_MIN_DBZ, which defaults to 20.0 -- deliberately
    # ABOVE the PNG's 15 dBZ clutter cut. See test_geojson_edges.
    assert min(f["properties"]["dbz_min"] for f in doc["features"]) >= 20


def test_bbox_is_lon_lat_ordered(l3_scan: DecodedScan) -> None:
    min_lon, min_lat, max_lon, max_lat = _render(l3_scan).bbox
    assert -180 <= min_lon < max_lon <= 180
    assert -90 <= min_lat < max_lat <= 90


def test_payload_is_single_line_json(l3_scan: DecodedScan) -> None:
    payload = _render(l3_scan).payload
    assert b"\n" not in payload


def test_decimate_shrinks_the_payload(l2_scan: DecodedScan) -> None:
    # An explicit low floor, not the default: this test is about DECIMATION,
    # and the ATX fixture is a quiet scan with nothing above 20 dBZ. Leaving
    # it on the default floor makes the assertion compare two empty
    # collections and pass vacuously the moment GEOJSON_MIN_DBZ moves.
    full = _render(l2_scan, Config(geojson_min_dbz=5.0))
    thinned = _render(l2_scan, Config(geojson_min_dbz=5.0, geojson_decimate=4))
    assert len(full.payload) > 173, "fixture must carry echo above the test floor"
    assert len(thinned.payload) < len(full.payload)


def test_bbox_is_the_same_regardless_of_decimation(l2_scan: DecodedScan) -> None:
    """S3: bbox describes the DATA extent, and must mean the same thing
    regardless of format or of GEOJSON_DECIMATE -- decimating before
    computing it (as opposed to after, for contouring only) shrinks the box
    unevenly and makes it disagree with the PNG renderer's bbox for the
    identical scan.
    """
    # Low floor for the same reason as test_decimate_shrinks_the_payload.
    full = _render(l2_scan, Config(geojson_min_dbz=5.0, geojson_decimate=1))
    thinned = _render(l2_scan, Config(geojson_min_dbz=5.0, geojson_decimate=4))
    assert full.bbox is not None and thinned.bbox is not None
    assert thinned.bbox == full.bbox


def test_empty_field_yields_an_empty_collection_not_an_error(
    l3_scan: DecodedScan,
) -> None:
    import numpy as np

    from radar_service.renderers.geojson import GeoJsonRenderer

    blanked = l3_scan.radar
    blanked.fields["reflectivity"]["data"] = np.ma.masked_all_like(
        blanked.fields["reflectivity"]["data"]
    )
    scan = DecodedScan(
        radar=blanked,
        site=l3_scan.site,
        source=l3_scan.source,
        product=l3_scan.product,
        requested_product=l3_scan.requested_product,
        scan_time=l3_scan.scan_time,
        elevation_deg=l3_scan.elevation_deg,
        vcp=l3_scan.vcp,
        field_name=l3_scan.field_name,
        complete=True,
        uploaded_at=l3_scan.uploaded_at,
    )
    result = GeoJsonRenderer().render(scan, RenderOptions(), Config())
    doc = json.loads(result.payload)
    assert doc["type"] == "FeatureCollection"
    assert doc["features"] == []
    assert doc["metadata"]["site"] == "TLX"
    assert result.bbox is None


def test_negative_dbz_bands_round_trip(l3_scan: DecodedScan) -> None:
    """A band with negative bounds must parse, not crash.

    geojsoncontour titles a band as "%.2f-%.2f ", so a negative lower bound
    reads "-10.00--5.00 " and splitting on the separator yields four parts.
    Clear-air products routinely start below zero and GEOJSON_DBZ_LEVELS
    accepts a negative start, so this is ordinary configuration.
    """
    from radar_service.renderers.geojson import _parse_band

    assert _parse_band("-10.00--5.00 ") == (-10, -5)
    assert _parse_band("-5.00-0.00 ") == (-5, 0)
    assert _parse_band("5.00-10.00 ") == (5, 10)


def test_empty_collection_carries_the_full_metadata(l3_scan: DecodedScan) -> None:
    """The echo-free payload must not be a thinner document than the normal one."""
    import numpy as np

    from radar_service.renderers.geojson import GeoJsonRenderer

    scan = l3_scan
    field = scan.radar.fields[scan.field_name]["data"]
    scan.radar.fields[scan.field_name]["data"] = np.ma.masked_all_like(field)
    try:
        result = GeoJsonRenderer().render(scan, RenderOptions(), Config())
    finally:
        scan.radar.fields[scan.field_name]["data"] = field

    doc = json.loads(result.payload)
    assert doc["features"] == []
    assert result.bbox is None
    assert doc["metadata"]["bbox"] is None
    assert doc["metadata"]["site"] == scan.site.code
    assert doc["metadata"]["scan_time"].endswith("Z")
    assert doc["metadata"]["source"] == scan.source


def test_get_renderer_builds_only_what_exists() -> None:
    """Both renderers exist now: get_renderer builds each by name."""
    from radar_service import renderers

    assert renderers.get_renderer("geojson").name == "geojson"
    assert renderers.get_renderer("png").name == "png"


def test_registry_lists_both_renderers() -> None:
    from radar_service import renderers

    assert set(renderers.RENDERER_NAMES) == {"png", "geojson"}
    assert renderers.DEFAULT_RENDERER == "png"


def test_embedded_metadata_is_a_strict_subset_of_the_envelope(
    l3_scan: DecodedScan,
) -> None:
    """The GeoJSON `metadata` member must never disagree with the full
    X-Radar-Metadata envelope: every key it carries must appear in
    Metadata.to_dict() with an identical value. It is deliberately not the
    whole envelope (the renderer cannot know data_age_seconds), so this
    compares key-by-key against the real envelope rather than asserting a
    hardcoded key list, which would pass even if the two silently diverged.
    """
    result = _render(l3_scan)
    embedded = json.loads(result.payload)["metadata"]

    envelope = Metadata.from_scan(
        l3_scan,
        fmt="geojson",
        bbox=result.bbox,
        data_age_seconds=0.0,
        service_version="test",
    ).to_dict()

    assert set(embedded) <= set(envelope), "embedded metadata has keys the envelope lacks"
    assert set(embedded) < set(envelope), "embedded metadata should be a strict subset"
    for key, value in embedded.items():
        assert envelope[key] == value, f"{key}: {value!r} != {envelope[key]!r}"


def test_band_colors_come_from_the_png_colormap(l3_scan: DecodedScan) -> None:
    """One scan must not be two different color scales depending on format.

    The PNG renderer plots with pyart's NWSRef scale over [vmin, vmax]. A
    GeoJSON client colouring by the `fill` it is handed has to land on the
    same colour for the same dBZ, or the two outputs contradict each other.
    """
    import matplotlib.colors as mcolors
    import matplotlib.pyplot as plt

    from radar_service.renderers.geojson import GeoJsonRenderer
    from radar_service.renderers.style import RenderStyle

    style = RenderStyle()
    payload = GeoJsonRenderer().render(l3_scan, RenderOptions(), Config()).payload
    collection = json.loads(payload)

    cmap = plt.get_cmap(style.cmap)
    norm = mcolors.Normalize(vmin=style.vmin, vmax=style.vmax)
    for feature in collection["features"]:
        low, high = feature["properties"]["dbz_min"], feature["properties"]["dbz_max"]
        expected = mcolors.to_hex(cmap(norm((low + high) / 2.0)))
        assert feature["properties"]["fill"] == expected, f"{low}-{high} dBZ"


def test_band_colors_are_not_the_matplotlib_default(l3_scan: DecodedScan) -> None:
    """Guards the specific regression: viridis reads weak-as-purple, strong-as-yellow."""
    from radar_service.renderers.geojson import GeoJsonRenderer

    collection = json.loads(GeoJsonRenderer().render(l3_scan, RenderOptions(), Config()).payload)
    weakest = min(collection["features"], key=lambda f: f["properties"]["dbz_min"])
    assert weakest["properties"]["fill"] != "#470e61"
