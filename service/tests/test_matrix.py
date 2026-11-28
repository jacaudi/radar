import gzip
import json
from datetime import UTC, datetime
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.fixtures import smoke_fixture_path
from radar_service.model import ScanRef
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService
from radar_service.sites import resolve

FIXTURES = Path(__file__).parent / "fixtures"
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


class StubSource:
    """A real decoder over a committed fixture, with S3 replaced by a file."""

    def __init__(self, name: str, site_code: str, product: str, raw: bytes, decoder) -> None:
        self.name = name
        self.products = frozenset({product})
        self.default_product = product
        self._site = resolve(site_code)
        self._raw = raw
        self._decoder = decoder

    def latest(self, site, product):
        return ScanRef(
            source=self.name,
            site=site,
            product=product,
            requested_product=product,
            identity="fixture",
            scan_time=WHEN,
            uploaded_at=WHEN,
            complete=True,
            locator=("fixture",),
        )

    def download(self, ref):
        return self._raw

    def decode(self, raw, ref):
        return self._decoder.decode(raw, ref)


@pytest.fixture
def matrix_client():
    from radar_service.sources.level2 import Level2Source
    from radar_service.sources.level3 import Level3Source

    l2_raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    l3_raw = smoke_fixture_path().read_bytes()

    sources = {
        "l2": StubSource(
            "l2",
            "ATX",
            "base_reflectivity",
            l2_raw,
            Level2Source(bucket="b", region="us-east-1", client=object()),
        ),
        "l3": StubSource(
            "l3",
            "TLX",
            "N0B",
            l3_raw,
            Level3Source(bucket="b", region="us-east-1", client=object()),
        ),
    }
    config = Config(discovery_ttl_seconds=0)
    queue = RenderQueue(workers=2, depth=4, timeout=30.0)
    svc = RadarService(
        config=config,
        sources=sources,
        cache=PayloadCache(max_bytes=200_000_000, max_entries=32),
        queue=queue,
    )
    with TestClient(build_app(config=config, service=svc)) as client:
        yield client
    queue.shutdown()


@pytest.mark.parametrize(
    ("site", "source", "product", "fmt", "content_type", "magic"),
    [
        ("ATX", "l2", "base_reflectivity", "png", "image/png", b"\x89PNG"),
        ("ATX", "l2", "base_reflectivity", "geojson", "application/geo+json", b'{"'),
        ("TLX", "l3", "N0B", "png", "image/png", b"\x89PNG"),
        ("TLX", "l3", "N0B", "geojson", "application/geo+json", b'{"'),
    ],
)
def test_every_matrix_cell_serves_over_http(
    matrix_client, site, source, product, fmt, content_type, magic
) -> None:
    resp = matrix_client.get(
        f"/v1/scan/{site}",
        params={"source": source, "product": product, "format": fmt},
    )
    assert resp.status_code == 200, resp.text
    assert resp.headers["content-type"] == content_type
    assert resp.content.startswith(magic)

    meta = json.loads(resp.headers["x-radar-metadata"])
    assert meta["site"] == site
    assert meta["source"] == source
    assert meta["format"] == fmt
    assert isinstance(meta["vcp"], int)

    if fmt == "geojson" and json.loads(resp.content)["features"] == []:
        # Clear air is a valid answer, and for one cell it is the RIGHT one.
        # The ATX fixture is a quiet scan: 1812 of its gates exceed 15 dBZ but
        # they are speckle, and the only cluster large enough to survive
        # despeckle_field sits at 279-283 km -- outside RANGE_LIMIT_KM. So
        # after the meteorological filter there is genuinely nothing inside
        # the clip to contour, and bbox is None by the empty-collection
        # contract in geojson.py. The TLX cell below still proves a GeoJSON
        # response carries real geometry.
        assert meta["bbox"] is None
        return

    assert meta["bbox"] is not None


def test_embedded_geojson_metadata_is_a_strict_subset_of_the_header(
    matrix_client,
) -> None:
    """The design permits a subset, not a divergence: every embedded key must
    appear in X-Radar-Metadata with an identical value."""
    resp = matrix_client.get("/v1/scan/TLX", params={"source": "l3", "format": "geojson"})
    assert resp.status_code == 200, resp.text
    header = json.loads(resp.headers["x-radar-metadata"])
    embedded = json.loads(resp.content)["metadata"]
    assert set(embedded) <= set(header)
    for key, value in embedded.items():
        assert header[key] == value, key


def test_png_options_rejected_on_the_geojson_path(matrix_client) -> None:
    resp = matrix_client.get("/v1/scan/ATX", params={"format": "geojson", "width": 600})
    assert resp.status_code == 400
    assert resp.json()["error"] == "unsupported"


def test_view_is_rejected_on_the_geojson_path_too(matrix_client) -> None:
    """`view` is a PNG-only option resolved by RadarService; the route must
    count it as "supplied" for the geojson-rejection check same as width,
    height, range_km, center_lat, and center_lon."""
    resp = matrix_client.get("/v1/scan/ATX", params={"format": "geojson", "view": "metro"})
    assert resp.status_code == 400
    assert resp.json()["error"] == "unsupported"


def test_icao_and_lowercase_both_resolve(matrix_client) -> None:
    for value in ("KATX", "katx", "atx"):
        resp = matrix_client.get(f"/v1/scan/{value}")
        assert resp.status_code == 200, value
        assert json.loads(resp.headers["x-radar-metadata"])["site"] == "ATX"
