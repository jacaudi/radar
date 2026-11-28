import json
from dataclasses import FrozenInstanceError
from datetime import UTC, datetime, timedelta, timezone

import pytest

from radar_service.model import DecodedScan, Metadata, RenderOptions, ScanRef
from radar_service.sites import resolve

TLX = resolve("TLX")
assert TLX is not None
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


def _scan(scan_time: datetime = WHEN) -> DecodedScan:
    return DecodedScan(
        radar=object(),
        site=TLX,
        source="l2",
        product="base_reflectivity",
        requested_product="base_reflectivity",
        scan_time=scan_time,
        elevation_deg=0.48,
        vcp=35,
        field_name="reflectivity",
        complete=True,
        uploaded_at=WHEN,
    )


def test_render_options_defaults() -> None:
    opts = RenderOptions()
    assert opts.width == 1000
    assert opts.height == 1100
    assert opts.range_km == 150.0
    assert opts.center_lat is None
    assert opts.center_lon is None
    assert opts.view is None


def test_scan_ref_is_hashable_and_frozen() -> None:
    ref = ScanRef(
        source="l3",
        site=TLX,
        product="N0B",
        requested_product="N0B",
        identity="TLX_N0B_2026_09_18_14_32_07",
        scan_time=WHEN,
        uploaded_at=WHEN,
        complete=True,
        locator=("TLX_N0B_2026_09_18_14_32_07",),
    )
    # Assert hashability by using the hash. `hash(ref) is not None` can
    # never be false, so it asserted nothing.
    assert {ref, ref} == {ref}
    assert ref.locator == ("TLX_N0B_2026_09_18_14_32_07",)
    with pytest.raises(FrozenInstanceError):
        ref.source = "l2"  # type: ignore[misc]


def test_metadata_carries_both_site_forms() -> None:
    meta = Metadata.from_scan(
        _scan(),
        fmt="png",
        bbox=[-99.1, 34.3, -96.2, 36.5],
        data_age_seconds=74.2,
        service_version="1.4.0",
    )
    d = meta.to_dict()
    assert d["site"] == "TLX"
    assert d["icao"] == "KTLX"


def test_metadata_vcp_is_a_plain_int() -> None:
    meta = Metadata.from_scan(
        _scan(), fmt="png", bbox=None, data_age_seconds=0.0, service_version="x"
    )
    assert meta.to_dict()["vcp"] == 35
    assert isinstance(meta.to_dict()["vcp"], int)


def test_metadata_reports_the_served_product_and_the_requested_one() -> None:
    scan = DecodedScan(
        radar=object(),
        site=TLX,
        source="l3",
        product="N0Q",
        requested_product="N0B",
        scan_time=WHEN,
        elevation_deg=0.5,
        vcp=35,
        field_name="reflectivity",
        complete=True,
        uploaded_at=WHEN,
    )
    d = Metadata.from_scan(
        scan, fmt="geojson", bbox=None, data_age_seconds=1.0, service_version="x"
    ).to_dict()
    assert d["product"] == "N0Q"
    assert d["requested_product"] == "N0B"


def test_header_is_single_line_compact_json() -> None:
    meta = Metadata.from_scan(
        _scan(),
        fmt="png",
        bbox=[-99.1, 34.3, -96.2, 36.5],
        data_age_seconds=74.25,
        service_version="1.4.0",
    )
    header = meta.to_header()
    assert "\n" not in header
    assert ", " not in header  # compact separators
    parsed = json.loads(header)
    assert parsed["scan_time"] == "2026-09-18T14:32:07Z"
    assert parsed["format"] == "png"
    assert parsed["data_age_seconds"] == 74.25
    assert parsed["complete"] is True


def test_scan_time_serializes_with_a_z_suffix_not_plus_00_00() -> None:
    meta = Metadata.from_scan(
        _scan(), fmt="png", bbox=None, data_age_seconds=0.0, service_version="x"
    )
    assert meta.to_dict()["scan_time"].endswith("Z")
    assert "+00:00" not in meta.to_dict()["scan_time"]


def test_naive_datetime_is_refused() -> None:
    """A naive datetime must not be stamped Z and shipped as authoritative."""
    naive = datetime(2026, 9, 18, 14, 32, 7)
    meta = Metadata.from_scan(
        _scan(scan_time=naive),
        fmt="png",
        bbox=None,
        data_age_seconds=0.0,
        service_version="x",
    )
    with pytest.raises(ValueError, match="naive datetime"):
        meta.to_dict()


def test_non_utc_datetime_is_converted_not_relabelled() -> None:
    """A UTC-5 time must shift to UTC, not keep its wall clock and gain a Z."""
    minus_five = timezone(timedelta(hours=-5))
    aware = datetime(2026, 9, 18, 9, 32, 7, tzinfo=minus_five)
    meta = Metadata.from_scan(
        _scan(scan_time=aware),
        fmt="png",
        bbox=None,
        data_age_seconds=0.0,
        service_version="x",
    )
    assert meta.to_dict()["scan_time"] == "2026-09-18T14:32:07Z"


def test_to_dict_bbox_is_a_copy() -> None:
    """A caller must not be able to mutate a frozen Metadata's bbox."""
    original = [-99.1, 34.3, -96.2, 36.5]
    meta = Metadata.from_scan(
        _scan(),
        fmt="png",
        bbox=original,
        data_age_seconds=0.0,
        service_version="x",
    )
    d = meta.to_dict()
    d["bbox"][0] = 0.0
    assert meta.bbox is not None
    assert meta.bbox[0] == -99.1


def test_bbox_is_omitted_when_absent() -> None:
    d = Metadata.from_scan(
        _scan(), fmt="png", bbox=None, data_age_seconds=0.0, service_version="x"
    ).to_dict()
    assert d["bbox"] is None
