"""The refresher, the snapshot, staleness, and static retry."""

from __future__ import annotations

from datetime import UTC, datetime

import boto3
import pytest
from moto import mock_aws

from radar_service.config import Config
from radar_service.readiness.checks import check_bucket
from radar_service.readiness.model import CheckResult
from radar_service.readiness.monitor import ReadinessMonitor
from radar_service.renderqueue import RenderQueue

BUCKET = "unidata-nexrad-level3"


@pytest.fixture
def s3():
    with mock_aws():
        client = boto3.client("s3", region_name="us-east-1")
        client.create_bucket(Bucket=BUCKET)
        yield client


def test_bucket_check_passes_against_a_reachable_bucket(s3) -> None:
    r = check_bucket("s3_l3", BUCKET, "us-east-1", True, client=s3)
    assert (r.status, r.kind) == ("pass", "network")
    assert BUCKET in r.detail


def test_bucket_check_fails_and_names_the_bucket(s3) -> None:
    r = check_bucket("s3_l2", "no-such-bucket-here", "us-east-1", True, client=s3)
    assert r.status == "fail"
    assert "no-such-bucket-here" in r.detail


class _Clock:
    """A monotonic clock the test advances by hand."""

    def __init__(self) -> None:
        self.t = 1000.0

    def __call__(self) -> float:
        return self.t


def _monitor(config: Config, clock=None) -> ReadinessMonitor:
    return ReadinessMonitor(
        config=config,
        queue=RenderQueue(workers=1, depth=1, timeout=1.0),
        clock=clock or _Clock(),
    )


def _result(name: str, kind: str = "network", status: str = "pass") -> CheckResult:
    return CheckResult(
        name=name,
        kind=kind,
        required=True,
        status=status,
        detail="ok",
        latency_ms=1.0,
        checked_at=datetime.now(UTC),
    )


def test_snapshot_performs_no_io(monkeypatch: pytest.MonkeyPatch) -> None:
    """The probe path must never call a check. Any call here is the bug."""
    mon = _monitor(Config())
    mon._put(_result("sites_table", kind="static"))

    import radar_service.readiness.checks as chk

    def forbidden(*a, **k):
        raise AssertionError("a check ran on the probe path")

    # Every path snapshot() could take, not just two: STATIC_CHECKS covers the
    # four static checks, and these are the remaining callables in the module
    # anything on this path could reach.
    monkeypatch.setattr(chk, "STATIC_CHECKS", (("sites_table", forbidden),))
    monkeypatch.setattr(chk, "check_bucket", forbidden)
    monkeypatch.setattr(chk, "check_smoke_render", forbidden)

    # "bootstrap" leads because this monitor has not bootstrapped; the point
    # of the test is that building the document ran no check at all. Only the
    # first two entries are pinned: Task 6 appends a live render_queue check
    # to every document, and this test must keep passing after it does.
    names = [c["name"] for c in mon.snapshot().to_dict("test")["checks"]]
    assert names[:2] == ["bootstrap", "sites_table"]


def test_a_network_result_older_than_three_ttls_is_stale_and_fails() -> None:
    clock = _Clock()
    mon = _monitor(Config(ready_cache_seconds=10), clock=clock)
    mon._put(_result("s3_l2"))
    # Bootstrapped, so the verdict turns on staleness alone rather than on
    # the `bootstrap` entry an un-bootstrapped monitor also reports.
    mon._bootstrapped = True
    clock.t += 31  # > 3 * 10
    reported = next(c for c in mon.snapshot().checks if c.name == "s3_l2")
    assert reported.stale is True
    assert mon.snapshot().is_ready() is False


def test_a_fresh_network_result_is_not_stale() -> None:
    clock = _Clock()
    mon = _monitor(Config(ready_cache_seconds=10), clock=clock)
    mon._put(_result("s3_l2"))
    clock.t += 29
    assert next(c for c in mon.snapshot().checks if c.name == "s3_l2").stale is False


def test_staleness_uses_the_monotonic_clock_not_the_wall_clock() -> None:
    """An NTP step backwards must not extend a TTL (service.py:76-80)."""
    clock = _Clock()
    mon = _monitor(Config(ready_cache_seconds=10), clock=clock)
    stamped_in_the_past = CheckResult(
        name="s3_l2",
        kind="network",
        required=True,
        status="pass",
        detail="ok",
        latency_ms=1.0,
        checked_at=datetime(2001, 1, 1, tzinfo=UTC),
    )
    mon._put(stamped_in_the_past)
    # Wall clock says 25 years old; the monotonic clock has not moved.
    assert next(c for c in mon.snapshot().checks if c.name == "s3_l2").stale is False


def test_require_sources_controls_which_bucket_checks_gate(s3) -> None:
    """§7.3: a Level III outage must not unready a Level II-only deployment."""
    mon = _monitor(Config(ready_require_sources=frozenset({"l2"})))
    mon.refresh(client=s3)
    by_name = {c.name: c for c in mon.snapshot().checks}
    assert by_name["s3_l2"].required is True
    assert by_name["s3_l3"].required is False
    assert {"s3_l2", "s3_l3"} <= set(by_name)


def test_refresh_retries_a_failed_static_check(monkeypatch: pytest.MonkeyPatch, s3) -> None:
    """§7.2: a fixed permission must recover without a restart."""
    mon = _monitor(Config())
    mon._put(_result("mpl_configdir", kind="static", status="fail"))

    import radar_service.readiness.checks as chk

    calls: list[str] = []

    def recovered() -> CheckResult:
        calls.append("mpl_configdir")
        return _result("mpl_configdir", kind="static", status="pass")

    # The entry carries the result name; refresh() looks it up from the
    # tuple, never from recovered.__name__.
    monkeypatch.setattr(chk, "STATIC_CHECKS", (("mpl_configdir", recovered),))
    mon.refresh(client=s3)

    assert calls, "the refresher never retried the failed static check"
    assert next(c for c in mon.snapshot().checks if c.name == "mpl_configdir").status == "pass"


def test_refresh_does_not_rerun_a_passing_static_check(monkeypatch: pytest.MonkeyPatch, s3) -> None:
    """cartopy_cache opens nine shapefiles and checks headers; re-running it every 30s is waste."""
    mon = _monitor(Config())
    mon._put(_result("cartopy_cache", kind="static", status="pass"))

    import radar_service.readiness.checks as chk

    calls: list[str] = []

    def spy() -> CheckResult:
        calls.append("cartopy_cache")
        return _result("cartopy_cache", kind="static", status="pass")

    monkeypatch.setattr(chk, "STATIC_CHECKS", (("cartopy_cache", spy),))
    mon.refresh(client=s3)

    assert calls == [], "a passing static check was re-run"


def test_an_unbootstrapped_monitor_is_not_ready_and_says_why() -> None:
    """THE regression this guard exists for.

    main.run() assigns app.state.readiness BEFORE the thread latches
    anything, so the handler holds a real, un-bootstrapped monitor for tens
    of seconds. is_ready() must be False for a reason that is in the
    document, not by the accident of an empty checks list -- which is not
    even empty once Task 6 appends a passing render_queue entry.
    """
    mon = _monitor(Config())
    doc = mon.snapshot().to_dict("1.4.0")
    assert doc["status"] == "not_ready"
    assert doc["checks"][0]["name"] == "bootstrap"
    assert doc["checks"][0]["status"] == "fail"


def test_the_bootstrap_entry_disappears_once_bootstrapped() -> None:
    """§7.2's steady-state document must not carry an extra check."""
    mon = _monitor(Config())
    mon._put(_result("s3_l2"))
    mon._bootstrapped = True
    names = [c.name for c in mon.snapshot().checks]
    assert "bootstrap" not in names
    assert names[0] == "s3_l2"


def test_the_last_passing_timestamp_is_retained_across_a_failure() -> None:
    """§7.4's last_success answers "how long has this been down?".

    Reading it off the current result drops the series at exactly the moment
    it matters; the design's own example shows it beside dependency_up 0.
    """
    mon = _monitor(Config())
    passed = _result("s3_l2")
    mon._put(passed)
    mon._put(_result("s3_l2", status="fail"))
    assert mon.last_pass()["s3_l2"] == passed.checked_at


def test_stop_is_safe_before_start() -> None:
    _monitor(Config()).stop()


def test_bootstrap_latches_both_startup_checks(monkeypatch: pytest.MonkeyPatch, s3) -> None:
    """smoke_decode_l2 must actually be wired, not merely defined.

    It covers pyart's Level II decode path, which smoke_render cannot reach;
    a check nobody calls is dead code and /ready would omit it.
    """
    import radar_service.readiness.checks as chk

    def stub(name: str):
        def fn(_config: object = None) -> CheckResult:
            return _result(name, kind="startup")

        return fn

    monkeypatch.setattr(chk, "STATIC_CHECKS", ())
    monkeypatch.setattr(chk, "check_smoke_render", stub("smoke_render"))
    monkeypatch.setattr(chk, "check_smoke_decode_l2", stub("smoke_decode_l2"))
    monkeypatch.setattr(chk, "check_bucket", lambda *a, **k: _result("s3_stub"))

    mon = _monitor(Config())
    mon.bootstrap()

    names = {c.name for c in mon.snapshot().checks}
    assert {"smoke_render", "smoke_decode_l2"} <= names
