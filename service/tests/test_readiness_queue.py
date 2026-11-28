"""Symmetric hysteresis on queue saturation -- in BOTH directions."""

from __future__ import annotations

from radar_service.config import Config
from radar_service.readiness.model import ReadinessSnapshot
from radar_service.readiness.monitor import ReadinessMonitor
from radar_service.renderqueue import RenderQueue


class FakeQueue:
    """Only the five properties the check reads."""

    def __init__(self, *, capacity=8, depth=0, busy=0, saturated_since=None, unsaturated_since=0.0):
        self.capacity = capacity
        self.depth = depth
        self.busy = busy
        self.saturated_since = saturated_since
        self.unsaturated_since = unsaturated_since

    def saturate(self, at: float) -> None:
        """What _on_admit does when the queue fills."""
        self.depth = self.capacity
        self.saturated_since = at
        self.unsaturated_since = None

    def drain(self, at: float) -> None:
        """What _on_release does the instant it drops below capacity."""
        self.depth = self.capacity - 1
        self.saturated_since = None
        self.unsaturated_since = at


class _Clock:
    def __init__(self, t: float = 100.0) -> None:
        self.t = t

    def __call__(self) -> float:
        return self.t


def _monitor(queue, clock, **cfg) -> ReadinessMonitor:
    return ReadinessMonitor(config=Config(**cfg), queue=queue, clock=clock)


def test_an_idle_queue_passes() -> None:
    r = _monitor(FakeQueue(), _Clock())._render_queue_check()
    assert (r.status, r.name, r.kind) == ("pass", "render_queue", "live")


def test_the_detail_reports_depth_and_workers() -> None:
    r = _monitor(FakeQueue(capacity=8, depth=3, busy=4), _Clock())._render_queue_check()
    assert r.detail == "3/8 queued, 4 workers busy"


def test_brief_saturation_does_not_flip_it() -> None:
    """Full for 5s against a 15s window."""
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=95.0)
    assert _monitor(q, clock)._render_queue_check().status == "pass"


def test_sustained_saturation_flips_it() -> None:
    """Full for 20s against a 15s window."""
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=80.0)
    r = _monitor(q, clock)._render_queue_check()
    assert r.status == "fail"
    assert "saturated" in r.detail.lower()


def test_recovery_requires_the_full_window_below_capacity() -> None:
    """THE regression this task exists for.

    saturated_since is cleared the instant the queue drains, so a check that
    reads only that mark snaps back to pass immediately -- the oscillation
    §2.5 forbids. Below full for 5s of a 15s window must still read fail.
    """
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=80.0)
    mon = _monitor(q, clock)
    assert mon._render_queue_check().status == "fail"  # flipped

    clock.t = 105.0
    q.drain(at=105.0)
    clock.t = 110.0  # only 5s below full
    r = mon._render_queue_check()
    assert r.status == "fail", "recovered without the window"
    assert "recovering" in r.detail, r.detail
    assert "5s of 15s" in r.detail, r.detail


def test_recovery_completes_after_the_full_window() -> None:
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=80.0)
    mon = _monitor(q, clock)
    assert mon._render_queue_check().status == "fail"

    q.drain(at=105.0)
    clock.t = 121.0  # 16s below full, past the 15s window
    assert mon._render_queue_check().status == "pass"


def test_a_saturation_blip_during_recovery_restarts_the_window() -> None:
    """unsaturated_since is reset by the queue on every re-fill."""
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=80.0)
    mon = _monitor(q, clock)
    assert mon._render_queue_check().status == "fail"

    q.drain(at=105.0)
    clock.t = 115.0
    q.saturate(at=115.0)  # blip
    q.drain(at=116.0)  # window restarts here
    clock.t = 125.0  # only 9s since the restart
    assert mon._render_queue_check().status == "fail"


def test_fail_on_queue_full_false_reports_the_failure_without_gating_it() -> None:
    """§2.5: the check is ALWAYS reported, independent of whether it gates.

    required=False demotes it so it cannot flip the verdict; it must not be
    silenced into reporting `pass` while the queue is saturated, or §7.4's
    dependency_up gauge reads 1 for a queue that has been full for minutes.
    """
    clock = _Clock(1000.0)
    q = FakeQueue()
    q.saturate(at=0.0)
    r = _monitor(q, clock, ready_fail_on_queue_full=False)._render_queue_check()
    assert r.status == "fail"
    assert r.required is False
    assert ReadinessSnapshot(checks=(r,)).is_ready() is True


def test_a_zero_window_flips_immediately() -> None:
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=100.0)
    r = _monitor(q, clock, ready_queue_saturated_seconds=0.0)._render_queue_check()
    assert r.status == "fail"


def test_it_works_against_a_real_queue() -> None:
    """The five properties the check reads must exist on the real class."""
    mon = ReadinessMonitor(
        config=Config(), queue=RenderQueue(workers=1, depth=1, timeout=1.0), clock=_Clock()
    )
    assert mon._render_queue_check().status == "pass"


def test_the_live_check_is_the_last_entry_in_the_document() -> None:
    """§7.2's example body ends with render_queue."""
    mon = ReadinessMonitor(
        config=Config(), queue=RenderQueue(workers=1, depth=1, timeout=1.0), clock=_Clock()
    )
    assert mon.snapshot().checks[-1].name == "render_queue"
