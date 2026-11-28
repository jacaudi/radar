"""?min_dbz= — the GeoJSON capture floor, per request.

The mirror image of the PNG-only view options: a GeoJSON-only parameter that
must be rejected on the other format rather than silently ignored, and that
must reach the cache key, because two callers asking for different floors are
asking for genuinely different payloads.
"""

from __future__ import annotations

import json
from datetime import UTC, datetime
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService, ScanRequest
from radar_service.sites import resolve

from .test_app import FakeService

FIXTURES = Path(__file__).parent / "fixtures"
TLX = resolve("TLX")
assert TLX is not None
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


@pytest.fixture
def client() -> TestClient:
    svc = FakeService()
    svc.fmt = "geojson"
    svc.media_type = "application/geo+json"
    svc.payload = b'{"type":"FeatureCollection","features":[]}'
    return TestClient(build_app(config=Config(), service=svc))


def test_min_dbz_reaches_the_service(client: TestClient) -> None:
    resp = client.get("/v1/scan/ATX", params={"format": "geojson", "min_dbz": "35"})
    assert resp.status_code == 200, resp.text
    assert client.app.state.service.last_request.min_dbz == 35.0


def test_min_dbz_defaults_to_none_when_not_supplied(client: TestClient) -> None:
    """None, not the configured value: the service applies its own default.

    The route must not bake the current config into every request, or a
    cached payload would be keyed on a floor the caller never asked for.
    """
    client.get("/v1/scan/ATX", params={"format": "geojson"})
    assert client.app.state.service.last_request.min_dbz is None


def test_min_dbz_is_rejected_by_a_renderer_that_does_not_accept_it() -> None:
    """Fail loud, exactly as width= does on geojson -- never silently ignore.

    Asserted against the real RadarService: the route only forwards the
    value, and the rejection decision belongs to the renderer's declared
    capability. Through a fake service this would be testing the fake.
    """
    from radar_service.errors import ServiceError

    from .test_service import FakeRenderer, FakeSource

    assert FakeRenderer().accepts_min_dbz is False
    svc = RadarService(
        config=Config(discovery_ttl_seconds=0),
        sources={"l2": FakeSource()},
        cache=PayloadCache(max_bytes=10_000, max_entries=10),
        queue=RenderQueue(workers=2, depth=4, timeout=2.0),
        renderer_factory=lambda name: FakeRenderer(),
    )

    with pytest.raises(ServiceError) as excinfo:
        svc.serve(
            ScanRequest(
                site="ATX",
                source="l2",
                product=None,
                fmt="png",
                opts=RenderOptions(),
                supplied_png_params=frozenset(),
                min_dbz=20.0,
            )
        )
    assert excinfo.value.code == "unsupported"
    assert "min_dbz" in excinfo.value.detail


@pytest.mark.parametrize("value", ["-99", "120", "abc"])
def test_min_dbz_out_of_range_is_rejected(client: TestClient, value: str) -> None:
    resp = client.get("/v1/scan/ATX", params={"format": "geojson", "min_dbz": value})
    assert resp.status_code == 400
    assert resp.json()["error"] == "unsupported"


def test_two_floors_do_not_share_a_cache_entry() -> None:
    """The correctness case: different floors are different payloads.

    _cache_key is keyed on ref+format+options. If min_dbz is left out, the
    second caller is served the first caller's bytes under their own floor.
    """
    from .test_service import FakeSource, RecordingRenderer

    renderer = RecordingRenderer()
    svc = RadarService(
        config=Config(discovery_ttl_seconds=0),
        sources={"l2": FakeSource()},
        cache=PayloadCache(max_bytes=10_000, max_entries=10),
        queue=RenderQueue(workers=2, depth=4, timeout=2.0),
        renderer_factory=lambda name: renderer,
    )

    def serve(min_dbz: float | None):
        return svc.serve(
            ScanRequest(
                site="ATX",
                source="l2",
                product=None,
                fmt="png",
                opts=RenderOptions(),
                supplied_png_params=frozenset(),
                min_dbz=min_dbz,
            )
        )

    first = serve(20.0)
    second = serve(35.0)
    again = serve(20.0)

    assert first.cache_hit is False
    assert second.cache_hit is False, "a different floor was served a cached payload"
    assert again.cache_hit is True, "the same floor should hit the cache"


def test_the_floor_actually_changes_the_output() -> None:
    """End to end on a real scan: a higher floor drops the lower bands."""
    from radar_service.renderers.geojson import GeoJsonRenderer
    from radar_service.sources.level3 import Level3Source

    raw = (FIXTURES / "TLX_N0B.nids").read_bytes()
    ref = ScanRef(
        source="l3",
        site=TLX,
        product="N0B",
        requested_product="N0B",
        identity="k",
        scan_time=WHEN,
        uploaded_at=WHEN,
        complete=True,
        locator=("k",),
    )
    scan: DecodedScan = Level3Source(bucket="b", region="us-east-1", client=object()).decode(
        raw, ref
    )

    low = json.loads(
        GeoJsonRenderer().render(scan, RenderOptions(), Config(geojson_min_dbz=20.0)).payload
    )
    # 25, not 40: this fixture's echo is small, and despeckle_field drops the
    # clusters that a higher floor shrinks below its size threshold, so the
    # collection empties entirely well before 40. The assertion is therefore
    # about the RELATIONSHIP between two floors, not a hardcoded band.
    high = json.loads(
        GeoJsonRenderer().render(scan, RenderOptions(), Config(geojson_min_dbz=25.0)).payload
    )

    assert low["features"], "fixture must carry echo at the low floor"
    assert min(f["properties"]["dbz_min"] for f in low["features"]) == 20
    assert all(f["properties"]["dbz_min"] >= 25 for f in high["features"])
    assert len(high["features"]) < len(low["features"])
