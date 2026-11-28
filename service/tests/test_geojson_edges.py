"""The GeoJSON path must reject the same echo the PNG path rejects, and must
not fill across data holes.

Both failures were visible on a live map: weak non-meteorological returns the
PNG discarded survived into the GeoJSON, and tricontourf's Delaunay
triangulation bridged the holes they left with long radial wedges pointing
back at the radar.
"""

from __future__ import annotations

import gzip
import json
from datetime import UTC, datetime
from pathlib import Path

import pytest

from radar_service.config import Config
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.renderers.geojson import GeoJsonRenderer
from radar_service.renderers.style import RenderStyle
from radar_service.sites import resolve

FIXTURES = Path(__file__).parent / "fixtures"
ATX = resolve("ATX")
assert ATX is not None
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


def test_clutter_filter_removes_bands_below_the_threshold(l2_scan: DecodedScan) -> None:
    """The PNG excludes everything under clutter_min_dbz; so must the GeoJSON.

    With the filter on, no band may lie wholly beneath the threshold -- those
    gates are the noise floor, biota and ground clutter the PNG never draws.
    """
    style = RenderStyle()
    assert style.clutter_filter and style.clutter_min_dbz == 15.0

    collection = json.loads(
        GeoJsonRenderer(style).render(l2_scan, RenderOptions(), Config()).payload
    )

    below = [
        f["properties"]["title"]
        for f in collection["features"]
        if f["properties"]["dbz_max"] <= style.clutter_min_dbz
    ]
    assert below == [], f"bands under the clutter floor survived: {below}"


def test_no_polygon_bridges_a_data_hole(l2_scan: DecodedScan) -> None:
    """Triangles spanning a gap wider than adjacent gates must not be filled.

    A wedge is a triangle with one short edge near the radar and two very long
    ones reaching outward. Nothing legitimate in a 250 m-gate sweep produces a
    polygon edge tens of kilometres long, so the longest edge in the output is
    the measurable symptom.
    """
    import math
    from itertools import pairwise

    collection = json.loads(GeoJsonRenderer().render(l2_scan, RenderOptions(), Config()).payload)

    worst = 0.0
    for feature in collection["features"]:
        for polygon in feature["geometry"]["coordinates"]:
            for ring in polygon:
                for (lon1, lat1), (lon2, lat2) in pairwise(ring):
                    dx = (lon2 - lon1) * 111.32 * math.cos(math.radians((lat1 + lat2) / 2))
                    dy = (lat2 - lat1) * 110.57
                    worst = max(worst, math.hypot(dx, dy))

    assert worst < 10.0, f"a polygon edge spans {worst:.1f} km -- that is a bridged hole"
