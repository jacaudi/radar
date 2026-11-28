"""Runtime configuration, read from the environment and validated at startup.

Twelve-factor: a misconfigured service must fail to start rather than start
degraded. Every parser below raises ValueError naming the variable, and
from_env() is called during application construction.
"""

from __future__ import annotations

import os
from dataclasses import dataclass

_VALID_LOG_LEVELS = frozenset({"DEBUG", "INFO", "WARNING", "ERROR", "CRITICAL"})

_DEFAULT_BUCKET_L2 = "unidata-nexrad-level2-chunks"
_DEFAULT_BUCKET_L3 = "unidata-nexrad-level3"


def _cpu_quota() -> int:
    """Usable CPU count, honoring a cgroup v2 CFS quota.

    os.cpu_count() reports the host's cores and ignores the container's quota,
    so on a 64-core node with limits.cpu=2 it would start far too many render
    threads and cause CPU throttling -- the same throttling that adds
    event-loop jitter and trips the liveness probe. os.process_cpu_count()
    would be ideal but is 3.13+, and this service pins 3.12.
    """
    # getattr, not a direct call: typeshed declares os.sched_getaffinity only
    # under sys.platform == "linux", so a direct call is an [attr-defined]
    # error under mypy --strict on macOS even though the runtime guard is
    # correct. The sanctioned dev environment is the host toolchain (Darwin).
    sched_getaffinity = getattr(os, "sched_getaffinity", None)
    if sched_getaffinity is not None:
        affinity = len(sched_getaffinity(0))
    else:
        affinity = os.cpu_count() or 1

    try:
        with open("/sys/fs/cgroup/cpu.max", encoding="utf-8") as fh:
            quota_str, period_str = fh.read().split()
        if quota_str != "max":
            quota = max(1, int(float(quota_str) / float(period_str)))
            return min(affinity, quota)
    except (OSError, ValueError):
        pass
    return max(1, affinity)


def _int_env(key: str, default: int, *, minimum: int) -> int:
    raw = os.environ.get(key)
    if raw is None or raw == "":
        return default
    try:
        value = int(raw)
    except ValueError as exc:
        raise ValueError(f"{key} must be an integer, got {raw!r}") from exc
    if value < minimum:
        raise ValueError(f"{key} must be >= {minimum}, got {value}")
    return value


def _float_env(key: str, default: float, *, minimum: float) -> float:
    raw = os.environ.get(key)
    if raw is None or raw == "":
        return default
    try:
        value = float(raw)
    except ValueError as exc:
        raise ValueError(f"{key} must be a number, got {raw!r}") from exc
    if value < minimum:
        raise ValueError(f"{key} must be >= {minimum}, got {value}")
    return value


def _levels_env(key: str, default: tuple[int, int, int]) -> tuple[int, int, int]:
    raw = os.environ.get(key)
    if raw is None or raw == "":
        return default
    parts = raw.split(":")
    if len(parts) != 3:
        raise ValueError(f"{key} must be start:stop:step, got {raw!r}")
    try:
        start, stop, step = (int(p) for p in parts)
    except ValueError as exc:
        raise ValueError(f"{key} components must be integers, got {raw!r}") from exc
    if step <= 0:
        raise ValueError(f"{key} step must be > 0, got {step}")
    if stop <= start:
        raise ValueError(f"{key} stop must be > start, got {raw!r}")
    return start, stop, step


@dataclass(frozen=True)
class Config:
    """Process configuration. Construct with Config.from_env()."""

    port: int = 8080
    log_level: str = "INFO"
    s3_bucket_l2: str = _DEFAULT_BUCKET_L2
    s3_bucket_l3: str = _DEFAULT_BUCKET_L3
    aws_region: str = "us-east-1"
    discovery_ttl_seconds: int = 30
    max_payload_bytes: int = 64 * 1024 * 1024
    cache_max_bytes: int = 256 * 1024 * 1024
    cache_max_entries: int = 256
    geojson_decimate: int = 1
    # start:stop:step in dBZ. stop is EXCLUSIVE, matching range(), so the
    # default's top band is 75, not 80.
    geojson_dbz_levels: tuple[int, int, int] = (5, 80, 5)
    render_workers: int = 4
    render_queue_depth: int = 8
    render_queue_timeout: float = 10.0

    ENV_KEYS: tuple[str, ...] = (
        "PORT",
        "LOG_LEVEL",
        "S3_BUCKET_L2",
        "S3_BUCKET_L3",
        "AWS_REGION",
        "DISCOVERY_TTL_SECONDS",
        "MAX_PAYLOAD_BYTES",
        "CACHE_MAX_BYTES",
        "CACHE_MAX_ENTRIES",
        "GEOJSON_DECIMATE",
        "GEOJSON_DBZ_LEVELS",
        "RENDER_WORKERS",
        "RENDER_QUEUE_DEPTH",
        "RENDER_QUEUE_TIMEOUT",
    )

    @classmethod
    def from_env(cls) -> Config:
        port = _int_env("PORT", 8080, minimum=1)
        if port > 65535:
            raise ValueError(f"PORT must be <= 65535, got {port}")

        log_level = os.environ.get("LOG_LEVEL", "INFO").upper()
        if log_level not in _VALID_LOG_LEVELS:
            raise ValueError(
                f"LOG_LEVEL must be one of {sorted(_VALID_LOG_LEVELS)}, got {log_level!r}"
            )

        workers = _int_env("RENDER_WORKERS", min(4, _cpu_quota()), minimum=1)
        queue_depth = _int_env("RENDER_QUEUE_DEPTH", 2 * workers, minimum=1)

        return cls(
            port=port,
            log_level=log_level,
            s3_bucket_l2=os.environ.get("S3_BUCKET_L2", _DEFAULT_BUCKET_L2),
            s3_bucket_l3=os.environ.get("S3_BUCKET_L3", _DEFAULT_BUCKET_L3),
            aws_region=os.environ.get("AWS_REGION", "us-east-1"),
            discovery_ttl_seconds=_int_env("DISCOVERY_TTL_SECONDS", 30, minimum=0),
            max_payload_bytes=_int_env("MAX_PAYLOAD_BYTES", 64 * 1024 * 1024, minimum=1),
            cache_max_bytes=_int_env("CACHE_MAX_BYTES", 256 * 1024 * 1024, minimum=1),
            cache_max_entries=_int_env("CACHE_MAX_ENTRIES", 256, minimum=1),
            geojson_decimate=_int_env("GEOJSON_DECIMATE", 1, minimum=1),
            geojson_dbz_levels=_levels_env("GEOJSON_DBZ_LEVELS", (5, 80, 5)),
            render_workers=workers,
            render_queue_depth=queue_depth,
            render_queue_timeout=_float_env("RENDER_QUEUE_TIMEOUT", 10.0, minimum=0.1),
        )

    def dbz_level_values(self) -> list[int]:
        """The contour levels, as a list. stop is exclusive."""
        start, stop, step = self.geojson_dbz_levels
        return list(range(start, stop, step))
