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
from itertools import pairwise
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


def test_nothing_below_the_geojson_floor_survives(l2_scan: DecodedScan) -> None:
    """GEOJSON_MIN_DBZ is the data floor, and it is enforced.

    The GeoJSON floor is deliberately LOWER than the PNG's clutter_min_dbz:
    5-15 dBZ is drizzle and light rain, real data a consumer wants, but a
    display cut the PNG does not want on a map. What both formats share is
    the non-meteorological rejection (rhohv, despeckle), not the dBZ cut.
    """
    config = Config()
    assert config.geojson_min_dbz == 0.0

    collection = json.loads(GeoJsonRenderer().render(l2_scan, RenderOptions(), config).payload)

    below = [
        f["properties"]["title"]
        for f in collection["features"]
        if f["properties"]["dbz_max"] <= config.geojson_min_dbz
    ]
    assert below == [], f"bands under the GeoJSON floor survived: {below}"


def test_light_precipitation_is_captured(l2_scan: DecodedScan) -> None:
    """The 5-15 dBZ bands the PNG's display cut discards must reach GeoJSON."""
    style = RenderStyle()
    collection = json.loads(GeoJsonRenderer().render(l2_scan, RenderOptions(), Config()).payload)

    light = [
        f["properties"]["dbz_min"]
        for f in collection["features"]
        if f["properties"]["dbz_max"] <= style.clutter_min_dbz
    ]
    assert light, "no band under the PNG's 15 dBZ display cut -- light rain was dropped"


def test_no_polygon_bridges_a_data_hole(l2_scan: DecodedScan) -> None:
    """Triangles spanning a gap wider than adjacent gates must not be filled.

    A wedge is a triangle with one short edge near the radar and two very long
    ones reaching outward. Nothing legitimate in a 250 m-gate sweep produces a
    polygon edge tens of kilometres long, so the longest edge in the output is
    the measurable symptom.
    """
    import math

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


def test_polygon_edges_respect_the_spacing_at_their_own_range(l2_scan: DecodedScan) -> None:
    """The edge budget must follow gate spacing, which grows WITH range.

    A flat budget sized for the far edge of the sweep is far too generous
    close in: at 230 km a 0.5-degree sweep puts rays ~2.0 km apart, but at
    50 km they are ~0.44 km apart. A single flat number therefore lets
    mid-range holes fill with large flat-sided polygons while still looking
    correct at maximum range.
    """
    import math

    from radar_service.renderers.geojson import (
        _AZIMUTH_RAD,
        _EDGE_BUDGET_FACTOR,
        _GATE_SPACING_KM,
    )

    site_lat, site_lon = l2_scan.site.lat, l2_scan.site.lon
    coslat = math.cos(math.radians(site_lat))
    collection = json.loads(GeoJsonRenderer().render(l2_scan, RenderOptions(), Config()).payload)

    violations = []
    for feature in collection["features"]:
        for polygon in feature["geometry"]["coordinates"]:
            for ring in polygon:
                for (lon1, lat1), (lon2, lat2) in pairwise(ring):
                    dx = (lon2 - lon1) * 111.32 * coslat
                    dy = (lat2 - lat1) * 110.57
                    edge_km = math.hypot(dx, dy)
                    mid_range_km = math.hypot(
                        ((lon1 + lon2) / 2 - site_lon) * 111.32 * coslat,
                        ((lat1 + lat2) / 2 - site_lat) * 110.57,
                    )
                    budget = _EDGE_BUDGET_FACTOR * max(
                        mid_range_km * _AZIMUTH_RAD, _GATE_SPACING_KM
                    )
                    # A contour edge may cut a triangle rather than follow it,
                    # so allow the triangle's own budget with a little slack.
                    if edge_km > budget * 1.5:
                        violations.append((round(mid_range_km), round(edge_km, 1)))

    assert not violations, f"(range_km, edge_km) over budget: {sorted(violations)[:10]}"


def test_the_weakest_returns_reach_the_output(l2_scan: DecodedScan) -> None:
    """The floor sits at 0 dBZ, so a sub-5 dBZ band must be reachable.

    0-5 dBZ is the faintest returns a consumer can still use -- the leading
    edge of a shield, virga, the fringe of a cell. The PNG's 15 dBZ display
    cut discards them by design; a data product should not.
    """
    collection = json.loads(GeoJsonRenderer().render(l2_scan, RenderOptions(), Config()).payload)
    lowest = min(f["properties"]["dbz_min"] for f in collection["features"])
    assert lowest < 5, f"weakest band starts at {lowest} dBZ; nothing under 5 was captured"
