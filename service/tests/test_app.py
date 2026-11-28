import base64
import json
from datetime import UTC, datetime

import pytest
from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import Metadata
from radar_service.service import ScanResponse

WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


class FakeService:
    def __init__(self) -> None:
        self.error: ServiceError | None = None
        self.last_request = None
        self.payload = b"\x89PNG\r\n\x1a\nDATA"
        self.media_type = "image/png"
        self.fmt = "png"

    def serve(self, request):
        self.last_request = request
        if self.error is not None:
            raise self.error
        # Mirrors RadarService._reject_unsupported_options just enough that a
        # test using this fake can observe whether the ROUTE computed
        # supplied_png_params correctly -- the real rejection decision lives
        # in RadarService, but nothing else in a fake-service test would ever
        # exercise the route's own query-string-to-supplied-set mapping.
        if request.fmt == "geojson" and request.supplied_png_params:
            raise ServiceError(
                "unsupported",
                f"{sorted(request.supplied_png_params)} are not supported for format 'geojson'",
            )
        meta = Metadata(
            site="ATX",
            icao="KATX",
            source=request.source,
            product="base_reflectivity",
            requested_product="base_reflectivity",
            fmt=self.fmt,
            scan_time=WHEN,
            elevation_deg=0.48,
            vcp=35,
            bbox=[-1.0, -1.0, 1.0, 1.0],
            data_age_seconds=12.5,
            complete=True,
            service_version="test",
        )
        return ScanResponse(
            payload=self.payload,
            metadata=meta,
            media_type=self.media_type,
            cache_hit=False,
        )


@pytest.fixture
def client_and_service():
    svc = FakeService()
    app = build_app(config=Config(), service=svc)
    # raise_server_exceptions=False: a real HTTP client never raises a Python
    # exception for a 5xx response, it gets a response object -- and
    # Starlette's ServerErrorMiddleware always re-raises after invoking a
    # registered Exception handler (it says so: "We always continue to raise
    # the exception... allows test clients to optionally raise the error").
    # With the default True, test_a_fault_outside_the_route_still_returns_the_envelope
    # would see the RuntimeError propagate out of client.get() instead of the
    # 500 response our handler built, even though the handler ran correctly.
    with TestClient(app, raise_server_exceptions=False) as client:
        yield client, svc


@pytest.mark.parametrize(
    "param,value",
    [
        ("width", "650"),
        ("height", "650"),
        ("range_km", "200"),
        ("center_lat", "35.0"),
        ("center_lon", "-97.0"),
        ("view", "metro"),
    ],
)
def test_every_png_only_param_is_rejected_for_geojson(client_and_service, param, value) -> None:
    """All six names, not just one.

    Measured: dropping height, range_km, center_lat and center_lon from
    _PNG_ONLY_PARAMS survived the entire 39-test file. The live behaviour
    was correct; nothing pinned it, and the regression is exactly the
    silent ignoring the design forbids -- ?format=geojson&height=650
    returning a default-geometry GeoJSON with a 200.
    """
    client, _svc = client_and_service
    resp = client.get(f"/v1/scan/ATX?format=geojson&{param}={value}")
    assert resp.status_code == 400
    assert resp.json()["error"] == "unsupported"
    assert param in resp.json()["detail"]


def test_validation_errors_never_echo_the_submitted_value(client_and_service) -> None:
    """The one place FastAPI most easily leaks caller input.

    Measured: appending pydantic's `input` field to the reshaped detail
    survived the whole file. The reshaping is correct today and uses only
    `msg` and `loc`; this is what stops that changing.
    """
    client, _svc = client_and_service
    resp = client.get("/v1/scan/ATX?center_lat=SENTINELVALUE")
    assert resp.status_code == 400
    assert "SENTINELVALUE" not in resp.text


def test_openapi_schema_is_not_served(client_and_service) -> None:
    """Disabling docs_url and redoc_url does not disable openapi_url.

    A live /openapi.json is a third public endpoint the contract never
    declared, and a schema a caller can generate a client from.
    """
    client, _svc = client_and_service
    resp = client.get("/openapi.json")
    assert resp.status_code == 404
    assert resp.json()["error"] == "unsupported"


def test_a_fault_outside_the_route_still_returns_the_envelope(
    client_and_service, monkeypatch
) -> None:
    """Everything after service.serve() is outside the route's try.

    Measured: with no Exception handler registered, a failure in response
    construction answers text/plain "Internal Server Error" -- not JSON,
    not the envelope.
    """

    def boom(self):  # type: ignore[no-untyped-def]
        raise RuntimeError("header build failed")

    client, _svc = client_and_service
    monkeypatch.setattr("radar_service.model.Metadata.to_header", boom)
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == 500
    assert resp.headers["content-type"].startswith("application/json")
    assert resp.json() == {"error": "internal", "detail": "internal error"}


def test_health_is_liveness_only(client_and_service) -> None:
    client, _svc = client_and_service
    resp = client.get("/health")
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "ok"
    assert "version" in body
    assert "uptime_seconds" in body


def test_raw_png_returns_image_bytes_with_a_metadata_header(client_and_service) -> None:
    client, svc = client_and_service
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == 200
    assert resp.headers["content-type"] == "image/png"
    assert resp.content == svc.payload
    meta = json.loads(resp.headers["x-radar-metadata"])
    assert meta["site"] == "ATX"
    assert meta["icao"] == "KATX"
    assert meta["vcp"] == 35
    assert meta["scan_time"].endswith("Z")


def test_metadata_header_is_single_line(client_and_service) -> None:
    client, _svc = client_and_service
    assert "\n" not in client.get("/v1/scan/ATX").headers["x-radar-metadata"]


def test_base64_encoding_returns_a_json_envelope(client_and_service) -> None:
    client, svc = client_and_service
    resp = client.get("/v1/scan/ATX", params={"encoding": "base64"})
    assert resp.status_code == 200
    assert resp.headers["content-type"].startswith("application/json")
    body = resp.json()
    assert base64.b64decode(body["data"]) == svc.payload
    assert body["metadata"]["site"] == "ATX"
    assert "x-radar-metadata" in resp.headers


def test_geojson_raw_uses_the_geo_json_media_type(client_and_service) -> None:
    client, svc = client_and_service
    svc.payload = b'{"type":"FeatureCollection","features":[]}'
    svc.media_type = "application/geo+json"
    svc.fmt = "geojson"
    resp = client.get("/v1/scan/ATX", params={"format": "geojson"})
    assert resp.status_code == 200
    assert resp.headers["content-type"] == "application/geo+json"
    assert json.loads(resp.content)["type"] == "FeatureCollection"


def test_defaults_are_l2_png_raw(client_and_service) -> None:
    client, svc = client_and_service
    client.get("/v1/scan/ATX")
    assert svc.last_request.source == "l2"
    assert svc.last_request.fmt == "png"
    assert svc.last_request.product is None


def test_query_parameters_reach_the_service(client_and_service) -> None:
    client, svc = client_and_service
    client.get(
        "/v1/scan/TLX",
        params={
            "source": "l3",
            "product": "N0B",
            "format": "geojson",
        },
    )
    assert svc.last_request.site == "TLX"
    assert svc.last_request.source == "l3"
    assert svc.last_request.product == "N0B"
    assert svc.last_request.fmt == "geojson"


def test_png_options_are_forwarded(client_and_service) -> None:
    client, svc = client_and_service
    client.get(
        "/v1/scan/ATX",
        params={
            "width": 600,
            "height": 650,
            "range_km": 200,
            "center_lat": 47.5,
            "center_lon": -122.3,
        },
    )
    opts = svc.last_request.opts
    assert opts.width == 600
    assert opts.height == 650
    assert opts.range_km == 200.0
    assert opts.center_lat == 47.5
    assert opts.center_lon == -122.3


@pytest.mark.parametrize(
    ("code", "status"),
    [
        ("unknown_site", 400),
        ("unsupported", 400),
        ("no_recent_scan", 404),
        ("decode_failed", 502),
        ("queue_full", 503),
        ("internal", 500),
    ],
)
def test_every_error_code_maps_to_its_status(client_and_service, code, status) -> None:
    client, svc = client_and_service
    svc.error = ServiceError(code, "detail text")
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == status
    assert resp.json() == {"error": code, "detail": "detail text"}


def test_queue_full_carries_retry_after(client_and_service) -> None:
    client, svc = client_and_service
    svc.error = ServiceError("queue_full", "saturated")
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == 503
    assert resp.headers["retry-after"] == "2"


def test_unexpected_exception_becomes_internal_without_leaking(client_and_service) -> None:
    client, svc = client_and_service

    def boom(_request):
        raise RuntimeError("s3://secret-bucket/key exploded")

    svc.serve = boom  # type: ignore[assignment]
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == 500
    assert resp.json()["error"] == "internal"
    assert "secret-bucket" not in resp.text


@pytest.mark.parametrize(
    "params",
    [
        {"source": "l9"},
        {"format": "jpeg"},
        {"encoding": "rot13"},
        {"width": 10},
        {"width": 99999},
        {"range_km": 1},
        {"range_km": 9999},
        {"center_lat": 200},
        {"center_lon": -500},
    ],
)
def test_bad_parameters_are_rejected_in_the_six_code_envelope(client_and_service, params) -> None:
    """Every rejection uses our envelope, including FastAPI validation ones.

    `source` and `format` must be validated in the ROUTE: the service layer
    validates them too, but a caller supplying a fake service (as this test
    does) would otherwise get a 200.
    """
    client, _svc = client_and_service
    resp = client.get("/v1/scan/ATX", params=params)
    assert resp.status_code == 400, resp.text
    body = resp.json()
    assert body["error"] == "unsupported"
    assert isinstance(body["detail"], str)


def test_view_is_forwarded(client_and_service) -> None:
    client, svc = client_and_service
    client.get("/v1/scan/ATX", params={"view": "metro"})
    assert svc.last_request.opts.view == "metro"


def test_only_named_png_params_count_as_supplied(client_and_service) -> None:
    """FastAPI fills unsupplied Query params with defaults, so values cannot
    distinguish omitted from explicitly-default. The raw query string can."""
    client, svc = client_and_service
    client.get("/v1/scan/ATX")
    assert svc.last_request.supplied_png_params == frozenset()
    client.get("/v1/scan/ATX", params={"width": 1000})  # the default value
    assert svc.last_request.supplied_png_params == frozenset({"width"})


def test_the_scan_handler_is_not_a_coroutine(client_and_service) -> None:
    """RadarService.serve() blocks for seconds. On the event loop that would
    stall /health and every cache hit; Starlette runs a sync handler in a
    threadpool instead. Asserted structurally because TestClient drives
    requests sequentially and cannot observe the stall."""
    import inspect

    client, _svc = client_and_service
    route = next(r for r in client.app.routes if getattr(r, "path", "") == "/v1/scan/{site}")
    assert not inspect.iscoroutinefunction(route.endpoint)


def test_unknown_route_uses_the_envelope_too(client_and_service) -> None:
    client, _svc = client_and_service
    resp = client.get("/v1/nope")
    assert resp.status_code == 404
    assert resp.json() == {"error": "unsupported", "detail": "Not Found"}


async def test_router_http_exception_handler_maps_status_to_code(client_and_service) -> None:
    """Mutation coverage for the <500/>=500 split in the StarletteHTTPException
    handler. A router-level 404 only exercises the <500 branch; nothing else
    in this suite drives a >=500 StarletteHTTPException through this handler,
    so it is tested directly here rather than left unobserved."""
    from starlette.exceptions import HTTPException as StarletteHTTPException

    client, _svc = client_and_service
    handler = client.app.exception_handlers[StarletteHTTPException]

    below_500 = await handler(None, StarletteHTTPException(status_code=404, detail="d"))
    assert json.loads(below_500.body) == {"error": "unsupported", "detail": "d"}

    at_500 = await handler(None, StarletteHTTPException(status_code=503, detail="d"))
    assert json.loads(at_500.body) == {"error": "internal", "detail": "d"}


def test_health_reports_uptime(client_and_service) -> None:
    client, _svc = client_and_service
    body = client.get("/health").json()
    assert isinstance(body["uptime_seconds"], float)
    assert body["uptime_seconds"] >= 0.0
