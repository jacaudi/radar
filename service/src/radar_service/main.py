"""Process entry point."""

from __future__ import annotations

import logging

import uvicorn

from radar_service.app import build_app
from radar_service.config import Config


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
    # Single worker: the cache and the render queue are in-process state.
    uvicorn.run(
        build_app(config),
        host="0.0.0.0",  # noqa: S104 - container-facing listener
        port=config.port,
        workers=1,
        limit_concurrency=512,
    )
