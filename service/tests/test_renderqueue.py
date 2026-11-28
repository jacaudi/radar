import threading
import time

import pytest

from radar_service.errors import ServiceError
from radar_service.renderqueue import RenderQueue


def test_runs_work_and_returns_the_result() -> None:
    with RenderQueue(workers=2, depth=4, timeout=5.0) as q:
        assert q.submit(lambda: 21 * 2) == 42


def test_propagates_the_callables_exception() -> None:
    def boom() -> None:
        raise RuntimeError("nope")

    with RenderQueue(workers=1, depth=2, timeout=5.0) as q:
        with pytest.raises(RuntimeError, match="nope"):
            q.submit(boom)


def test_concurrency_never_exceeds_the_worker_count() -> None:
    peak = 0
    live = 0
    lock = threading.Lock()
    release = threading.Event()

    def work() -> None:
        nonlocal peak, live
        with lock:
            live += 1
            peak = max(peak, live)
        release.wait(timeout=5.0)
        with lock:
            live -= 1

    with RenderQueue(workers=2, depth=8, timeout=5.0) as q:
        threads = [threading.Thread(target=lambda: q.submit(work)) for _ in range(6)]
        for t in threads:
            t.start()
        time.sleep(0.3)
        assert peak <= 2
        release.set()
        for t in threads:
            t.join(timeout=5.0)


def test_a_full_queue_rejects_immediately_without_waiting() -> None:
    release = threading.Event()
    started = threading.Event()

    def blocker() -> None:
        started.set()
        release.wait(timeout=10.0)

    # capacity = workers + depth = 2. A long timeout proves the rejection
    # does NOT wait on it.
    with RenderQueue(workers=1, depth=1, timeout=30.0) as q:
        threading.Thread(target=lambda: q.submit(blocker), daemon=True).start()
        started.wait(timeout=5.0)
        threading.Thread(target=lambda: q.submit(blocker), daemon=True).start()
        time.sleep(0.3)

        began = time.monotonic()
        with pytest.raises(ServiceError) as exc:
            q.submit(lambda: None)
        elapsed = time.monotonic() - began

        assert exc.value.code == "queue_full"
        assert elapsed < 0.5, f"must reject immediately, took {elapsed:.2f}s"
        release.set()


def test_admitted_but_no_worker_times_out_as_queue_full() -> None:
    release = threading.Event()
    started = threading.Event()

    def blocker() -> None:
        started.set()
        release.wait(timeout=10.0)

    # depth=4 leaves admission slots free, so this exercises the WORKER wait,
    # which is the path the admission semaphore alone would never reach.
    with RenderQueue(workers=1, depth=4, timeout=0.3) as q:
        threading.Thread(target=lambda: q.submit(blocker), daemon=True).start()
        started.wait(timeout=5.0)

        began = time.monotonic()
        with pytest.raises(ServiceError) as exc:
            q.submit(lambda: None)
        elapsed = time.monotonic() - began

        assert exc.value.code == "queue_full"
        assert 0.2 < elapsed < 2.0, f"should time out near 0.3s, took {elapsed:.2f}s"
        release.set()


def test_saturation_marks_start_unsaturated() -> None:
    with RenderQueue(workers=2, depth=4, timeout=1.0) as q:
        assert q.saturated_since is None
        assert q.unsaturated_since is not None


def test_saturation_marks_flip_when_capacity_fills_and_drains() -> None:
    release = threading.Event()

    def blocker() -> None:
        release.wait(timeout=5.0)

    with RenderQueue(workers=1, depth=1, timeout=5.0) as q:
        for _ in range(2):
            threading.Thread(target=lambda: q.submit(blocker), daemon=True).start()
        time.sleep(0.3)
        assert q.saturated_since is not None
        assert q.unsaturated_since is None

        release.set()
        time.sleep(0.5)
        assert q.saturated_since is None
        assert q.unsaturated_since is not None


def test_rejects_invalid_construction() -> None:
    with pytest.raises(ValueError):
        RenderQueue(workers=0, depth=1, timeout=1.0)
    with pytest.raises(ValueError):
        RenderQueue(workers=1, depth=0, timeout=1.0)
    with pytest.raises(ValueError):
        RenderQueue(workers=1, depth=1, timeout=0.0)
