"""The /ready document's shape is a wire contract; pin it."""

from __future__ import annotations

from datetime import UTC, datetime
from typing import Any

from radar_service.readiness.model import CheckResult, ReadinessSnapshot

WHEN = datetime(2026, 9, 18, 14, 31, 2, tzinfo=UTC)


def _check(name: str, status: str = "pass", required: bool = True, **kw: Any) -> CheckResult:
    return CheckResult(
        name=name,
        kind=kw.pop("kind", "static"),
        required=required,
        status=status,
        detail=kw.pop("detail", "ok"),
        latency_ms=kw.pop("latency_ms", 0.1),
        checked_at=WHEN,
        **kw,
    )


def test_check_serializes_every_documented_field() -> None:
    d = _check("sites_table", detail="163 sites loaded").to_dict()
    assert d == {
        "name": "sites_table",
        "kind": "static",
        "required": True,
        "status": "pass",
        "detail": "163 sites loaded",
        "latency_ms": 0.1,
        "checked_at": "2026-09-18T14:31:02Z",
    }


def test_a_stale_check_says_so() -> None:
    """`stale` appears only when true, so a healthy document stays quiet."""
    assert _check("s3_l2", kind="network", stale=True).to_dict()["stale"] is True


def test_snapshot_is_ready_when_every_required_check_passes() -> None:
    snap = ReadinessSnapshot(checks=(_check("a"), _check("b")))
    assert snap.is_ready() is True
    assert snap.to_dict("1.4.0")["status"] == "ready"


def test_a_failed_required_check_makes_it_not_ready() -> None:
    snap = ReadinessSnapshot(checks=(_check("a"), _check("b", status="fail")))
    assert snap.is_ready() is False
    assert snap.to_dict("1.4.0")["status"] == "not_ready"


def test_a_failed_optional_check_does_not() -> None:
    """§7.3: a non-required check still runs and is still reported."""
    snap = ReadinessSnapshot(checks=(_check("a"), _check("s3_l3", status="fail", required=False)))
    assert snap.is_ready() is True
    assert "s3_l3" in [c["name"] for c in snap.to_dict("1.4.0")["checks"]]


def test_a_stale_network_check_counts_as_failing() -> None:
    """A refresher that has stopped is itself a problem."""
    snap = ReadinessSnapshot(checks=(_check("s3_l2", kind="network", stale=True),))
    assert snap.is_ready() is False


def test_an_empty_document_is_never_ready() -> None:
    """all() over nothing is True; a snapshot with no checks must not be.

    A monitor that has evaluated nothing knows nothing, and "ready" is a
    claim about dependencies it has not looked at.
    """
    snap = ReadinessSnapshot()
    assert snap.is_ready() is False
    assert snap.to_dict("1.4.0")["status"] == "not_ready"


def test_document_carries_status_version_and_checks_in_order() -> None:
    doc = ReadinessSnapshot(checks=(_check("first"), _check("second"))).to_dict("1.4.0")
    assert list(doc) == ["status", "version", "checks"]
    assert doc["version"] == "1.4.0"
    assert [c["name"] for c in doc["checks"]] == ["first", "second"]
