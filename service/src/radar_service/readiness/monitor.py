"""Owns every check result and the thread that refreshes them.

The division of labour is §7.2's: static and startup checks are evaluated
once at boot and latched; failed static checks are retried by the refresher
so a fixed permission recovers without a restart; network checks are
refreshed on a background thread; and exactly one check -- render_queue --
is evaluated inline.

Nothing here performs I/O on a probe request.
"""

from __future__ import annotations

import logging
import threading
import time
from collections.abc import Callable
from datetime import UTC, datetime
from typing import Any

from radar_service.config import Config
from radar_service.readiness import checks as chk
from radar_service.readiness.model import CheckResult, ReadinessSnapshot
from radar_service.renderqueue import RenderQueue

_LOG = logging.getLogger("radar.readiness")

# A network result older than this multiple of the TTL is stale. Three
# intervals tolerates two consecutive misses before the probe reacts, which
# absorbs one slow pass without flapping.
_STALE_TTL_MULTIPLE = 3


class ReadinessMonitor:
    """Evaluates checks off the request path and answers from a snapshot."""

    def __init__(
        self,
        config: Config,
        queue: RenderQueue,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self._config = config
        self._queue = queue
        self._clock = clock
        self._lock = threading.Lock()
        self._latched: dict[str, CheckResult] = {}
        # Monotonic mark per check, for age. checked_at is a wall clock and is
        # REPORTED; it must never be compared (service.py:76-80).
        self._latched_at: dict[str, float] = {}
        # The PREVIOUS verdict, because §2.5's hysteresis is symmetric and
        # the recovery half cannot be derived from the queue's marks alone:
        # _on_release clears saturated_since the instant the queue drains.
        self._queue_failing = False
        # The last wall-clock time each check PASSED, retained across
        # failures. §7.4's last_success gauge is asked "how long has this
        # dependency been down?", which only a retained timestamp answers;
        # reading it off the current result would drop the series at exactly
        # the moment it matters (design §7.4 shows it beside dependency_up 0).
        self._last_pass: dict[str, datetime] = {}
        # False until bootstrap() finishes. start() returns immediately, so
        # the handler holds a live monitor for tens of seconds before any
        # check has run; without this the document is "ready" by vacuity.
        self._bootstrapped = False
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None

    # --------------------------------------------------------------- boot
    def bootstrap(self) -> None:
        """Every once-only check, then one network pass. Seconds, not ms."""
        for _name, fn in chk.STATIC_CHECKS:
            self._put(fn())
        self._put(chk.check_smoke_render(self._config))
        # Level II decode, which smoke_render cannot reach: it decodes
        # Level III, so pyart's read_nexrad_archive and its compiled
        # extension are exercised by nothing else at startup.
        self._put(chk.check_smoke_decode_l2(self._config))
        self.refresh()
        # Last: every check has a result, so the document stands on its own.
        with self._lock:
            self._bootstrapped = True
        _LOG.info("readiness bootstrap complete: %d checks latched", len(self._latched))

    def start(self) -> None:
        """Spawn the thread and RETURN. Bootstrap happens on it.

        Deliberately non-blocking: §7.4 notes that imports plus the smoke
        render take tens of seconds and prescribes a startup probe on /ready
        for exactly that. Blocking here would delay the listener bind, which
        no probe can observe -- an unready service that answers is strictly
        better than one that does not answer at all.

        Until bootstrap() finishes, snapshot() reports a failing `bootstrap`
        check, so /ready answers 503 not_ready for a stated reason rather
        than 200 by vacuity.
        """
        self._thread = threading.Thread(target=self._loop, name="radar-readiness", daemon=True)
        self._thread.start()

    def stop(self) -> None:
        """Signal and join. Safe before start()."""
        self._stop.set()
        thread = self._thread
        if thread is not None:
            # Bounded: a refresher wedged in a socket must not hold shutdown
            # open. The thread is a daemon, so the process can still exit.
            thread.join(timeout=10.0)

    # ------------------------------------------------------------ refresh
    def refresh(self, client: Any | None = None) -> None:
        """One pass: both buckets, plus any static check that is failing.

        Passing static checks are NOT re-run. cartopy_cache opens nine
        shapefiles and validates each one's header -- no record count -- and
        nothing it tests can change without a restart; re-reading it every 30
        seconds would be pure waste.
        """
        required = self._config.ready_require_sources
        self._put(
            chk.check_bucket(
                "s3_l2",
                self._config.s3_bucket_l2,
                self._config.aws_region,
                "l2" in required,
                client=client,
            )
        )
        self._put(
            chk.check_bucket(
                "s3_l3",
                self._config.s3_bucket_l3,
                self._config.aws_region,
                "l3" in required,
                client=client,
            )
        )
        # Each STATIC_CHECKS entry is (result name, function). The name is
        # carried, not derived from fn.__name__: a wrapped or substituted
        # check would miss the lookup and be re-run every pass -- or, worse,
        # never retried after it failed.
        for name, fn in chk.STATIC_CHECKS:
            with self._lock:
                previous = self._latched.get(name)
            if previous is not None and previous.status == "pass":
                continue
            self._put(fn())

    def _loop(self) -> None:
        try:
            # Belt and braces: every call inside bootstrap() goes through
            # timed(), which cannot raise, so this should be unreachable. It
            # stays because the thread dying silently would leave /ready
            # stuck on the bootstrap check forever with nothing in the log.
            self.bootstrap()
        except Exception:
            _LOG.exception("readiness bootstrap failed")
        interval = float(self._config.ready_cache_seconds)
        # wait() rather than sleep(): stop() returns promptly instead of
        # waiting out a full interval.
        while not self._stop.wait(interval):
            try:
                self.refresh()
            except Exception:
                # Never let the refresher die: if it does, every network
                # result goes stale and the probe fails closed -- correct,
                # but the log has to say why.
                _LOG.exception("readiness refresh failed")

    # ----------------------------------------------------------- snapshot
    def snapshot(self) -> ReadinessSnapshot:
        """The document. Performs no I/O.

        Not a pure read: the appended render_queue check advances the
        hysteresis latch (see _render_queue_check). That is safe -- the latch
        is a function of (previous verdict, the queue's monotonic marks, now),
        so an extra evaluation can only let a transition fire at the earliest
        instant its condition already holds -- but a caller scraping this in a
        loop should know it moves probe state, and should call it as FEW times
        per scrape as it can -- register_observables takes two, one per gauge
        that needs the check list, not one per metric.
        """
        with self._lock:
            latched = [(name, r, self._latched_at[name]) for name, r in self._latched.items()]
            bootstrapped = self._bootstrapped

        now = self._clock()
        stale_after = self._config.ready_cache_seconds * _STALE_TTL_MULTIPLE
        results: list[CheckResult] = []
        if not bootstrapped:
            # FIRST, so an operator reading the startup probe's 503 sees the
            # reason before the partial results that produced it. Required, so
            # it alone makes the verdict not_ready. It disappears the moment
            # bootstrap() latches, leaving §7.2's document order untouched.
            results.append(
                CheckResult(
                    name="bootstrap",
                    kind="startup",
                    required=True,
                    status="fail",
                    detail="startup checks have not completed",
                    latency_ms=0.0,
                    checked_at=datetime.now(UTC),
                )
            )
        for _name, result, marked in latched:
            age = now - marked
            if result.kind == "network" and age > stale_after:
                result = CheckResult(
                    name=result.name,
                    kind=result.kind,
                    required=result.required,
                    status=result.status,
                    detail=f"{result.detail} (stale: {age:.0f}s old)",
                    latency_ms=result.latency_ms,
                    checked_at=result.checked_at,
                    stale=True,
                )
            results.append(result)
        # Last, matching §7.2's example body order.
        results.append(self._render_queue_check())
        return ReadinessSnapshot(checks=tuple(results))

    def _render_queue_check(self) -> CheckResult:
        """Saturation with hysteresis in both directions, from monotonic marks.

        Evaluated INLINE, unlike every other check, and §7.2 calls this out so
        nobody "fixes" it into the 30-second snapshot: a 30-second sampler
        cannot observe a 15-second continuity window.

        The verdict is latched. Flipping reads saturated_since; RECOVERING
        reads unsaturated_since, which the queue resets on every re-fill, so a
        blip during recovery restarts the window rather than shortening it.
        """
        queue = self._queue
        window = self._config.ready_queue_saturated_seconds
        enabled = self._config.ready_fail_on_queue_full
        now = self._clock()

        depth, capacity, busy = queue.depth, queue.capacity, queue.busy
        saturated_since = queue.saturated_since
        unsaturated_since = queue.unsaturated_since

        # The latch runs regardless of `enabled`: §2.5 requires this check
        # ALWAYS reported, independent of whether it gates. `required=enabled`
        # below does the demotion; forcing status="pass" here would silence
        # the report instead, and §7.4's dependency_up gauge would read 1 for
        # a queue that has been saturated for minutes.
        with self._lock:
            if self._queue_failing:
                # Recover only after continuously BELOW full for the window.
                recovered = (
                    saturated_since is None
                    and unsaturated_since is not None
                    and (now - unsaturated_since) >= window
                )
                if recovered:
                    self._queue_failing = False
            elif saturated_since is not None and (now - saturated_since) >= window:
                self._queue_failing = True
            failing = self._queue_failing

        if failing and saturated_since is not None:
            detail = (
                f"saturated for {now - saturated_since:.0f}s (>= {window:.0f}s window); "
                f"{depth}/{capacity} queued, {busy} workers busy"
            )
        elif failing:
            # Latched failing, but the queue has already drained: the recovery
            # window is counting down. Report that, rather than claiming a
            # saturation the queue no longer has.
            below = now - unsaturated_since if unsaturated_since is not None else 0.0
            detail = (
                f"recovering: below capacity for {below:.0f}s of {window:.0f}s window; "
                f"{depth}/{capacity} queued, {busy} workers busy"
            )
        else:
            detail = f"{depth}/{capacity} queued, {busy} workers busy"

        return CheckResult(
            name="render_queue",
            kind="live",
            # required=False when the operator disabled the behaviour: still
            # REPORTED, but it cannot flip the verdict (§2.5).
            required=enabled,
            status="fail" if failing else "pass",
            detail=detail,
            latency_ms=0.0,
            checked_at=datetime.now(UTC),
        )

    # --------------------------------------------------------------- util
    def _put(self, result: CheckResult) -> None:
        with self._lock:
            self._latched[result.name] = result
            self._latched_at[result.name] = self._clock()
            if result.status == "pass":
                self._last_pass[result.name] = result.checked_at

    def last_pass(self) -> dict[str, datetime]:
        """Each check's most recent PASSING checked_at, retained.

        Read by §7.4's last_success gauge. Returned as a copy so a scrape
        never iterates the live map while the refresher writes it.
        """
        with self._lock:
            return dict(self._last_pass)
