import threading
import time
from collections.abc import Callable

import pytest

from radar_service.errors import ServiceError
from radar_service.renderqueue import RenderQueue


def _until(predicate: Callable[[], bool], *, timeout: float = 5.0) -> None:
    """Wait for an observable state instead of sleeping a guessed interval.

    A fixed sleep is a bet that the threads got there in time. Under load
    the bet loses and the test fails for a reason that has nothing to do
    with the code; when the sleep is generous it is dead wall-clock in
    every run. Polling the thing the test is actually waiting for is both
    faster and deterministic.
    """
    deadline = time.monotonic() + timeout
    while not predicate():
        if time.monotonic() >= deadline:
            raise AssertionError("timed out waiting for the queue to reach the expected state")
        time.sleep(0.005)


def test_runs_work_and_returns_the_result() -> None:
    with RenderQueue(workers=2, depth=4, timeout=5.0) as q:
        assert q.submit(lambda: 21 * 2) == 42


def test_propagates_the_callables_exception() -> None:
    """Also pins that a raising callable gives its capacity slot back.

    A render that throws is routine, not an edge case -- decode_failed is
    one of the six codes -- so this is the leak path most likely to
    regress. A throwaway queue and a single raise cannot see it: the
    permit is only observably lost on the NEXT submission. Submitting
    capacity-plus-one failing callables in sequence forces every one of
    them to reach a worker, and a leak turns the first repeat into a
    ServiceError('queue_full') instead of the RuntimeError.
    """

    def boom() -> None:
        raise RuntimeError("nope")

    with RenderQueue(workers=1, depth=2, timeout=5.0) as q:
        for _ in range(q.capacity + 1):
            with pytest.raises(RuntimeError, match="nope"):
                q.submit(boom)
            assert q.depth == 0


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
        _until(lambda: q.depth == 6)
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
        _until(lambda: q.depth == q.capacity)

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
        _until(lambda: q.depth == q.capacity)
        assert q.saturated_since is not None
        assert q.unsaturated_since is None

        release.set()
        _until(lambda: q.depth == 0)
        assert q.saturated_since is None
        assert q.unsaturated_since is not None


def test_the_timeout_path_returns_its_capacity_slot() -> None:
    """A leaked slot on the timeout branch is silent and permanent.

    submit() takes a semaphore permit at admission and must return it on
    EVERY exit -- success, callable exception, and the worker-wait timeout.
    A leak on the timeout branch is the worst of the three: the queue keeps
    reporting saturated forever while nothing is running, and no error
    anywhere says so.

    The two rejection paths carry different details, and that is what makes
    the leak observable. Rejected at admission says "saturated"; admitted
    then timed out says "worker". Repeat the timeout rejection three times:
    if the first iteration leaks its permit, the second flips from the
    worker message to the saturation message and this fails.

    Measured against a build that releases the permit only on the success
    path: without this test the suite passes 8/8; with it, it fails.
    """
    occupied = threading.Event()
    release = threading.Event()

    def blocked() -> None:
        occupied.set()
        release.wait(timeout=5.0)

    with RenderQueue(workers=1, depth=1, timeout=0.05) as queue:
        blocker = threading.Thread(target=lambda: queue.submit(blocked))
        blocker.start()
        try:
            assert occupied.wait(timeout=5.0), "worker never picked up the blocker"
            for attempt in range(3):
                with pytest.raises(ServiceError) as caught:
                    queue.submit(lambda: None)
                assert caught.value.code == "queue_full"
                assert "worker" in caught.value.detail, (
                    f"attempt {attempt} was rejected at admission "
                    f"({caught.value.detail!r}) -- a previous timeout leaked its slot"
                )
        finally:
            release.set()
            blocker.join(timeout=5.0)

    assert queue.depth == 0
    assert queue.busy == 0


def test_submitting_after_shutdown_raises() -> None:
    """Task 13's route catches this generically and returns a clean 500.

    A raw RuntimeError rather than a ServiceError is the contract -- the
    callable's own exceptions already propagate unwrapped -- but nothing
    asserted it, and the HTTP layer is written against it.
    """
    queue = RenderQueue(workers=1, depth=1, timeout=1.0)
    queue.shutdown()
    with pytest.raises(RuntimeError):
        queue.submit(lambda: None)


def test_shutdown_drains_work_in_flight() -> None:
    finished = threading.Event()
    release = threading.Event()

    def slow() -> None:
        release.wait(timeout=5.0)
        finished.set()

    queue = RenderQueue(workers=1, depth=1, timeout=5.0)
    worker = threading.Thread(target=lambda: queue.submit(slow))
    worker.start()
    _until(lambda: queue.busy == 1)
    release.set()
    queue.shutdown()
    worker.join(timeout=5.0)
    assert finished.is_set()
    assert queue.depth == 0
    assert queue.busy == 0


def test_rejects_invalid_construction() -> None:
    with pytest.raises(ValueError):
        RenderQueue(workers=0, depth=1, timeout=1.0)
    with pytest.raises(ValueError):
        RenderQueue(workers=1, depth=0, timeout=1.0)
    with pytest.raises(ValueError):
        RenderQueue(workers=1, depth=1, timeout=0.0)
