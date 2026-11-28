"""The Go client's metadata contract, with Python as the source of truth.

service/tests/fixtures/metadata_envelope.json is committed and read by BOTH
suites: this test asserts Metadata.to_dict() still produces it, and
radarclient/contract_test.go asserts the Go decoder still reads it. A field added,
removed, renamed or re-typed in model.py fails here first.
"""

from __future__ import annotations

import json
from datetime import UTC, datetime
from pathlib import Path

from radar_service.model import DecodedScan, Metadata
from radar_service.sites import Site

FIXTURE = Path(__file__).parent / "fixtures" / "metadata_envelope.json"


def _known_scan() -> DecodedScan:
    """A DecodedScan with every field pinned, so to_dict() is deterministic."""
    return DecodedScan(
        radar=None,
        site=Site(code="TLX", icao="KTLX", lat=35.333333, lon=-97.277778),
        source="l3",
        product="N0Q",
        requested_product="N0B",
        scan_time=datetime(2026, 9, 22, 17, 4, 31, tzinfo=UTC),
        elevation_deg=0.5,
        vcp=212,
        field_name="reflectivity",
        complete=True,
        uploaded_at=datetime(2026, 9, 22, 17, 6, 54, tzinfo=UTC),
    )


def test_to_dict_matches_the_committed_fixture() -> None:
    metadata = Metadata.from_scan(
        _known_scan(),
        fmt="geojson",
        bbox=[-99.1, 34.0, -95.4, 36.6],
        data_age_seconds=143.25,
        service_version="1.4.0",
    )
    expected = json.loads(FIXTURE.read_text(encoding="utf-8"))
    assert metadata.to_dict() == expected
    # == is blind to JSON types: 212.0 == 212 and 1 == True in Python, but
    # "vcp": 212.0 or "complete": 1 on the wire would fail every Go decode.
    # Comparing the serialized text is what pins the types.
    assert json.dumps(metadata.to_dict(), sort_keys=True) == json.dumps(expected, sort_keys=True)
