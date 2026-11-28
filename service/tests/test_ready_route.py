"""/ready over HTTP: status codes, the document, and the no-cache header."""

from __future__ import annotations

from datetime import UTC, datetime

from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.config import Config
from radar_service.readiness.model import CheckResult, ReadinessSnapshot
from radar_service.version import VERSION

from .test_app import FakeService


class FakeMonitor:
    def __init__(self, ready: bool = True) -> None:
        self._ready = ready
        self.snapshot_calls = 0

    def snapshot(self) -> ReadinessSnapshot:
        self.snapshot_calls += 1
        return ReadinessSnapshot(
            checks=(
                CheckResult(
                    name="sites_table",
                    kind="static",
                    required=True,
                    status="pass" if self._ready else "fail",
                    detail="163 sites loaded",
                    latency_ms=0.1,
                    checked_at=datetime.now(UTC),
                ),
            )
        )


def _client(monitor: object) -> TestClient:
    app = build_app(config=Config(), service=FakeService())
    app.state.readiness = monitor
    return TestClient(app)


def test_ready_returns_200_and_the_document() -> None:
    resp = _client(FakeMonitor(ready=True)).get("/ready")
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "ready"
    assert body["checks"][0]["name"] == "sites_table"
    assert body["version"] == VERSION


def test_not_ready_returns_503_with_the_same_shape() -> None:
    """503 is a readiness document, NOT the six-code error envelope."""
    resp = _client(FakeMonitor(ready=False)).get("/ready")
    assert resp.status_code == 503
    body = resp.json()
    assert body["status"] == "not_ready"
    assert "error" not in body
    assert body["checks"][0]["status"] == "fail"
    assert resp.headers["cache-control"] == "no-store"


def test_ready_is_not_cached() -> None:
    assert _client(FakeMonitor()).get("/ready").headers["cache-control"] == "no-store"


def test_ready_asks_the_monitor_every_time() -> None:
    mon = FakeMonitor()
    client = _client(mon)
    client.get("/ready")
    client.get("/ready")
    assert mon.snapshot_calls == 2


def test_ready_answers_503_when_no_monitor_is_wired() -> None:
    """Fail closed on the None branch -- an app built without a monitor.

    This is NOT the bootstrap-window case: main.run() assigns
    app.state.readiness immediately, so production leaves this branch within
    microseconds. The window itself is covered by
    test_an_unbootstrapped_monitor_is_not_ready_and_says_why in Task 5,
    against a real monitor.
    """
    app = build_app(config=Config(), service=FakeService())
    resp = TestClient(app).get("/ready")
    assert resp.status_code == 503
    assert resp.json()["status"] == "not_ready"
    assert resp.json()["checks"] == []


def test_health_still_touches_nothing() -> None:
    """/health is liveness and must not gain dependency checks."""
    body = _client(FakeMonitor(ready=False)).get("/health").json()
    assert body["status"] == "ok"
    assert "checks" not in body
