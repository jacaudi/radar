"""Bounded render execution with explicit backpressure.

A render holds a decoded volume and a matplotlib figure for seconds, so
concurrency must be bounded. Crucially this uses its OWN ThreadPoolExecutor
rather than asyncio's default one: saturating renders must not starve
unrelated work, and asyncio.to_thread would share the default pool with
everything else in the process.

When capacity is exhausted the caller gets ServiceError("queue_full")
immediately rather than waiting -- holding a caller for its full client
timeout to deliver the same answer helps nobody. The timeout applies only to
waiting for a WORKER once admitted, never to admission itself.

saturated_since / unsaturated_since are monotonic marks maintained on every
admission and completion. M2's readiness check reads them to evaluate a
continuity condition at request time; sampling them on a background timer
could not observe a window shorter than the sampling interval.
"""

from __future__ import annotations

import threading
import time
from collections.abc import Callable
from concurrent.futures import Future, ThreadPoolExecutor
from types import TracebackType
from typing import TypeVar

from radar_service.errors import ServiceError

T = TypeVar("T")


class RenderQueue:
    """A bounded worker pool with fail-fast admission."""

    def __init__(self, *, workers: int, depth: int, timeout: float) -> None:
        if workers < 1:
            raise ValueError("workers must be >= 1")
        if depth < 1:
            raise ValueError("depth must be >= 1")
        if timeout <= 0:
            raise ValueError("timeout must be > 0")

        # Only the derived capacity and the local `workers` are used below;
        # storing workers/depth as fields invites a reader to trust
        # self._depth as the depth bound, while the `depth` PROPERTY returns
        # the admitted count. Keep exactly what is read.
        self._timeout = timeout
        # Total admitted work: in-flight plus waiting.
        self._capacity = workers + depth

        self._executor = ThreadPoolExecutor(max_workers=workers, thread_name_prefix="radar-render")
        # Bounded, not plain: a plain Semaphore silently GAINS capacity if a
        # future edit ever releases more than it acquires -- the inverse of
        # the leak this class is built around, and just as silent.
        # BoundedSemaphore raises on over-release instead.
        self._slots = threading.BoundedSemaphore(self._capacity)
        self._lock = threading.Lock()
        self._admitted = 0
        self._busy = 0
        self._saturated_since: float | None = None
        self._unsaturated_since: float | None = time.monotonic()

    @property
    def capacity(self) -> int:
        return self._capacity

    @property
    def depth(self) -> int:
        """Admitted work not yet complete."""
        with self._lock:
            return self._admitted

    @property
    def busy(self) -> int:
        with self._lock:
            return self._busy

    @property
    def saturated_since(self) -> float | None:
        """Monotonic time the queue became full, or None if it is not."""
        with self._lock:
            return self._saturated_since

    @property
    def unsaturated_since(self) -> float | None:
        """Monotonic time the queue stopped being full, or None if it is full."""
        with self._lock:
            return self._unsaturated_since

    def submit(self, fn: Callable[[], T]) -> T:
        """Run fn on a worker. Two distinct rejection paths, both immediate.

        1. The queue is FULL -> reject now, without waiting. A full queue is a
           present fact, not something to wait on.
        2. Admitted, but no worker frees within `timeout` -> reject.

        These must not be collapsed into one timed wait on admission: that
        holds every rejected caller for the full timeout before answering,
        which is the hot-potato behavior the bounded queue exists to prevent.
        """
        if not self._slots.acquire(blocking=False):
            raise ServiceError("queue_full", "render queue is saturated")

        self._on_admit()
        started = threading.Event()
        try:
            future: Future[T] = self._executor.submit(self._run, fn, started)
            if not started.wait(timeout=self._timeout):
                # Still queued behind other work. cancel() succeeds unless the
                # worker picked it up in the race window since the wait expired.
                # If it did, we fall through to future.result() and the caller
                # waits out the full render rather than getting a 503 -- the
                # work is genuinely running and genuinely holding the slot, so
                # answering 503 here would orphan a result we are still paying
                # for. A caller that loses this race by microseconds therefore
                # exceeds its own worker-wait budget.
                if future.cancel():
                    raise ServiceError("queue_full", "no render worker became available in time")
            return future.result()
        finally:
            self._on_release()
            self._slots.release()

    def _run(self, fn: Callable[[], T], started: threading.Event) -> T:
        started.set()
        with self._lock:
            self._busy += 1
        try:
            return fn()
        finally:
            with self._lock:
                self._busy -= 1

    def _on_admit(self) -> None:
        with self._lock:
            self._admitted += 1
            if self._admitted >= self._capacity and self._saturated_since is None:
                self._saturated_since = time.monotonic()
                self._unsaturated_since = None

    def _on_release(self) -> None:
        with self._lock:
            self._admitted -= 1
            if self._admitted < self._capacity and self._unsaturated_since is None:
                self._unsaturated_since = time.monotonic()
                self._saturated_since = None

    def shutdown(self) -> None:
        self._executor.shutdown(wait=True)

    def __enter__(self) -> RenderQueue:
        return self

    def __exit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> None:
        self.shutdown()
