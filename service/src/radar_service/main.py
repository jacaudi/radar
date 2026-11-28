"""Process entry point."""

from __future__ import annotations

import atexit
import logging

import uvicorn

from radar_service.app import build_app
from radar_service.config import Config
from radar_service.metrics import register_observables, shared_metrics
from radar_service.readiness import ReadinessMonitor


def run() -> None:
    config = Config.from_env()
    logging.basicConfig(level=config.log_level)

    # Make the cache/worker/memory pairing visible at startup: raising either
    # without raising the container limit is a configuration error, and this
    # is the only place an operator sees the arithmetic.
    worst_case_mb = (config.cache_max_bytes + config.render_workers * 250 * 1024 * 1024) // (
        1024 * 1024
    )
    logging.getLogger("radar").info(
        "startup footprint: cache_max_bytes=%d render_workers=%d "
        "worst_case_resident_mb=%d (size the container limit above this)",
        config.cache_max_bytes,
        config.render_workers,
        worst_case_mb,
    )

    app = build_app(config)
    # start() spawns a thread and returns: the static and startup checks take
    # tens of seconds, and §7.4 prescribes a startup probe on /ready for
    # exactly that. Blocking here would delay the listener bind, which no
    # probe can observe.
    monitor = ReadinessMonitor(config=config, queue=app.state.service.queue)
    monitor.start()
    app.state.readiness = monitor
    register_observables(shared_metrics()[0], monitor, app.state.service.queue)
    # The one real caller of stop(); the thread is a daemon, so this only
    # shortens shutdown rather than enabling it.
    atexit.register(monitor.stop)

    # Single worker: the cache and the render queue are in-process state.
    uvicorn.run(
        app,
        host="0.0.0.0",  # noqa: S104 - container-facing listener
        port=config.port,
        workers=1,
        limit_concurrency=512,
    )
