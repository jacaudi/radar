"""The queue reaches the monitor, §7.4's gauges export, and the request path counts."""

from __future__ import annotations

from datetime import UTC, datetime

from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.metrics import build_instruments, build_meter_provider, register_observables
from radar_service.readiness.model import CheckResult, ReadinessSnapshot
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService

from .test_app import FakeService
from .test_service import FakeRenderer, FakeSource


def test_service_exposes_its_queue() -> None:
    """The monitor needs the LIVE queue; a second one would report nothing."""
    queue = RenderQueue(workers=1, depth=1, timeout=1.0)
    svc = RadarService(
        config=Config(),
        sources={"l2": FakeSource()},
        cache=PayloadCache(max_bytes=1000, max_entries=4),
        queue=queue,
        renderer_factory=lambda name: FakeRenderer(),
    )
    assert svc.queue is queue


class _StubMonitor:
    """A monitor whose one check is FAILING but which has succeeded before.

    That combination is the interesting one: dependency_up must read 0 and
    last_success must still carry a timestamp.
    """

    def snapshot(self) -> ReadinessSnapshot:
        return ReadinessSnapshot(
            checks=(
                CheckResult(
                    name="s3_l2",
                    kind="network",
                    required=True,
                    status="fail",
                    detail="connect timeout",
                    latency_ms=5001.0,
                    checked_at=datetime.now(UTC),
                ),
            )
        )

    def last_pass(self) -> dict[str, datetime]:
        return {"s3_l2": datetime(2026, 9, 21, 12, 0, tzinfo=UTC)}


def test_dependency_gauges_export_every_check() -> None:
    """§7.4: every check is exported so failures are visible before a probe flips."""
    provider, render = build_meter_provider()
    register_observables(provider, _StubMonitor(), RenderQueue(workers=2, depth=2, timeout=1.0))
    body = render().decode()
    assert "radar_dependency_up" in body
    assert 'name="s3_l2"' in body
    assert "radar_dependency_check_duration_seconds" in body
    # Retained: s3_l2 is FAILING and its last success must still be exported,
    # because "how long has it been down?" is the question this answers.
    assert 'radar_dependency_last_success_timestamp_seconds{name="s3_l2"' in body, body[:3000]
    # The RETAINED value, not checked_at: the stub's check is failing and its
    # checked_at is datetime.now(), so asserting the fixed last_pass() epoch is
    # what separates the correct implementation from the one that reads the
    # current result and loses the series exactly when it matters.
    assert "1.789992e+09" in body, body[:3000]


def test_queue_gauges_export() -> None:
    provider, render = build_meter_provider()
    register_observables(provider, _StubMonitor(), RenderQueue(workers=2, depth=2, timeout=1.0))
    body = render().decode()
    assert "radar_render_queue_depth" in body
    assert "radar_render_queue_capacity" in body
    assert "radar_render_workers_busy" in body


def test_the_request_path_counts_a_successful_scan() -> None:
    """Exercises the ROUTE, not the instrument: this is what Task 9 changes."""
    provider, render = build_meter_provider()
    app = build_app(config=Config(), service=FakeService())
    app.state.metrics = build_instruments(provider)

    assert TestClient(app).get("/v1/scan/ATX", params={"format": "png"}).status_code == 200

    body = render().decode()
    assert 'outcome="ok"' in body, body[:3000]
    assert 'source="l2"' in body, body[:3000]


def test_the_request_path_labels_a_failure_with_its_error_code() -> None:
    """A saturated service must be distinguishable from a failing one."""
    provider, render = build_meter_provider()
    svc = FakeService()
    svc.error = ServiceError("queue_full", "render queue is saturated")
    app = build_app(config=Config(), service=svc)
    app.state.metrics = build_instruments(provider)

    assert TestClient(app).get("/v1/scan/ATX", params={"format": "png"}).status_code == 503

    assert 'outcome="queue_full"' in render().decode()
