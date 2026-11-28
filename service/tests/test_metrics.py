"""One MeterProvider, one Prometheus reader, and an exposition endpoint."""

from __future__ import annotations

from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.config import Config
from radar_service.metrics import build_instruments, build_meter_provider

from .test_app import FakeService


def test_recorded_values_appear_in_the_exposition() -> None:
    provider, render = build_meter_provider()
    inst = build_instruments(provider)
    inst.requests_total.add(1, {"source": "l2", "format": "png", "outcome": "ok"})
    body = render().decode()
    assert "radar_requests" in body
    assert 'source="l2"' in body, body[:3000]


def test_default_python_collectors_are_absent() -> None:
    """DRAS excludes these deliberately; the global registry reintroduces them."""
    _provider, render = build_meter_provider()
    body = render().decode()
    assert "python_gc_objects_collected_total" not in body
    assert "python_info" not in body


def test_render_duration_buckets_cover_a_real_render() -> None:
    """A render is 10-16s native and ~40s under Rosetta. OTel's default
    boundaries top out around 10 seconds' worth of millisecond-shaped
    buckets, which would put every render in one bucket."""
    provider, render = build_meter_provider()
    inst = build_instruments(provider)
    inst.render_duration.record(14.0, {"format": "png"})
    body = render().decode()
    assert 'le="15.0"' in body or 'le="15"' in body, body[:3000]


def test_metrics_endpoint_serves_the_exposition() -> None:
    resp = TestClient(build_app(config=Config(), service=FakeService())).get("/metrics")
    assert resp.status_code == 200
    assert resp.headers["content-type"].startswith("text/plain")
    assert "version=0.0.4" in resp.headers["content-type"]
    assert resp.content


def test_metrics_endpoint_is_not_cached() -> None:
    client = TestClient(build_app(config=Config(), service=FakeService()))
    assert client.get("/metrics").headers["cache-control"] == "no-store"
