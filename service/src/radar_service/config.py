"""Runtime configuration, read from the environment and validated at startup.

Twelve-factor: a misconfigured service must fail to start rather than start
degraded. Every parser below raises ValueError naming the variable, and
from_env() is called during application construction.

One rule for the empty string, applied to every key: UNSET falls back to the
default, SET-BUT-BLANK is an error. A rendered-but-empty Helm value produces
S3_BUCKET_L2="", and accepting it would start a service that passes its
readiness probe and then fails every S3 call -- exactly the degraded start
this module exists to prevent.
"""

from __future__ import annotations

import math
import os
from dataclasses import dataclass
from typing import ClassVar, NoReturn

# The physical bounds of a NEXRAD sweep, declared once in model.py where the
# per-request range_km validation already uses them. Re-spelling 10 and 460
# here would let the two drift into disagreeing about the same radar.
from radar_service.model import DEFAULT_RANGE_MAX_KM, DEFAULT_RANGE_MIN_KM

_VALID_LOG_LEVELS = frozenset({"DEBUG", "INFO", "WARNING", "ERROR", "CRITICAL"})

# Every default lives here once. A dataclass field default and the matching
# from_env() argument would otherwise be the same knowledge in two places, and
# from_env() passes every field explicitly -- so editing only the field default
# changes the documentation and Config() while leaving the running service on
# the old value, with no test to catch it.
_DEFAULT_PORT = 8080
_DEFAULT_LOG_LEVEL = "INFO"
_DEFAULT_BUCKET_L2 = "unidata-nexrad-level2-chunks"
_DEFAULT_BUCKET_L3 = "unidata-nexrad-level3"
_DEFAULT_AWS_REGION = "us-east-1"
_DEFAULT_DISCOVERY_TTL_SECONDS = 30
_DEFAULT_MAX_PAYLOAD_BYTES = 64 * 1024 * 1024
_DEFAULT_CACHE_MAX_BYTES = 256 * 1024 * 1024
_DEFAULT_CACHE_MAX_ENTRIES = 256
_DEFAULT_GEOJSON_DECIMATE = 1
_DEFAULT_GEOJSON_DBZ_LEVELS = (20, 80, 5)
_DEFAULT_RENDER_QUEUE_TIMEOUT = 10.0
# 230 km is the NWS base-reflectivity range. Past it the 0.5-degree beam is
# high enough that returns are mostly AP, clutter and biota; it is also where
# most of a GeoJSON payload's gate count lives.
_DEFAULT_RANGE_LIMIT_KM = 230.0
# The GeoJSON DATA floor, deliberately ABOVE the PNG's clutter_min_dbz (15.0).
# The two are separate knobs because they answer different questions: the
# PNG's is a display decision about what belongs on a map, this one is a data
# decision about what belongs on the wire.
#
# 20, arrived at by looking at rendered maps, twice. A 0 dBZ floor put the 0-5
# and 5-10 bands over more of the viewport than every band above 20 combined;
# raising it to 15 fixed that but left the 15-20 band still smearing at long
# range, where the beam is wide enough to spread the faintest returns across
# whole counties. The asymmetry with the PNG is the point: a raster pixel of
# weak echo costs nothing, whereas every GeoJSON band is polygon geometry a
# client pays to transfer, parse and draw.
_DEFAULT_GEOJSON_MIN_DBZ = 20.0
# NEXRAD encodes reflectivity over roughly -32..+95 dBZ. A floor outside that
# is either a no-op or silently empties every response. Public because the
# route validates ?min_dbz= against the same bounds: two copies would let the
# env knob and the query parameter disagree about the same radar.
MIN_ENCODABLE_DBZ = -32.0
MAX_ENCODABLE_DBZ = 95.0
_MAX_RENDER_WORKERS = 4

# Kept as a literal rather than imported from radar_service.sources. Two
# reasons, and the first is decisive: sources/__init__.py:5 does
# `from radar_service.config import Config`, so importing the registry here is
# a CIRCULAR import, not merely an expensive one. Second, config.py is
# imported by renderers/style.py and by main.py before anything touches a
# source, and the registry pulls pyart, cartopy and matplotlib into that path.
# The duplication is guarded by test_valid_sources_matches_the_source_registry,
# which imports both from the test module, where no cycle applies.
_VALID_SOURCES = frozenset({"l2", "l3"})
# The same set: requiring every configured source is the safe default, and
# writing the literal twice would let the two drift.
_DEFAULT_READY_REQUIRE_SOURCES = _VALID_SOURCES
_DEFAULT_READY_CACHE_SECONDS = 30
_DEFAULT_READY_FAIL_ON_QUEUE_FULL = True
# Hysteresis window, in BOTH directions: the queue must be continuously full
# for this long to flip /ready, and continuously below full for the same
# duration to recover. Without symmetry the probe oscillates with a period of
# seconds. 0 is legal and means "flip immediately".
_DEFAULT_READY_QUEUE_SATURATED_SECONDS = 15.0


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
    except (OSError, ValueError, ZeroDivisionError):
        # ZeroDivisionError: a cpu.max period of 0 is not something the kernel
        # writes, but an unhandled one here would crash startup instead of
        # falling back to affinity.
        pass
    return max(1, affinity)


# Public: renderers/style.py is a second module of env-configured settings
# and reuses these rather than keeping its own copy. One rule for the empty
# string, applied everywhere: UNSET falls back to the default, SET-BUT-BLANK
# is an error -- see the module docstring.
def blank(key: str) -> NoReturn:
    """Reject a variable that is set to a blank string.

    NoReturn, not None: every caller writes this as a bare statement with
    fall-through code after it, and NoReturn is what makes mypy agree the
    fall-through is unreachable rather than a path that returns a blank.
    """
    raise ValueError(f"{key} is set but empty; unset it to use the default")


def str_env(key: str, default: str) -> str:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        blank(key)
    return raw


def int_env(key: str, default: int, *, minimum: int) -> int:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        blank(key)
    try:
        value = int(raw)
    except ValueError as exc:
        raise ValueError(f"{key} must be an integer, got {raw!r}") from exc
    if value < minimum:
        raise ValueError(f"{key} must be >= {minimum}, got {value}")
    return value


def float_env(key: str, default: float, *, minimum: float = -math.inf) -> float:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        blank(key)
    try:
        value = float(raw)
    except ValueError as exc:
        raise ValueError(f"{key} must be a number, got {raw!r}") from exc
    # float() parses "nan" and "inf", and nan compares False against every
    # bound below, so an unguarded NaN would land in the render queue timeout.
    if not math.isfinite(value):
        raise ValueError(f"{key} must be finite, got {raw!r}")
    if value < minimum:
        raise ValueError(f"{key} must be >= {minimum}, got {value}")
    return value


_TRUTHY = frozenset({"1", "true", "yes", "on"})
_FALSY = frozenset({"0", "false", "no", "off"})


def bool_env(key: str, default: bool) -> bool:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        blank(key)
    normalized = raw.strip().lower()
    if normalized in _TRUTHY:
        return True
    if normalized in _FALSY:
        return False
    # Reject rather than silently defaulting to False: RENDER_SHOW_ROADS=flase
    # (typo for "false") must not be read as an unrecognized-therefore-off
    # value -- that is the same silent-degraded-start failure mode Global
    # Constraint 9 exists to prevent, just spelled with a boolean instead of
    # a number.
    raise ValueError(f"{key} must be one of {sorted(_TRUTHY | _FALSY)}, got {raw!r}")


def _levels_env(key: str, default: tuple[int, int, int]) -> tuple[int, int, int]:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        blank(key)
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


def _sources_env(key: str, default: frozenset[str]) -> frozenset[str]:
    """Parse a comma-separated source list, e.g. "l2,l3".

    Rejects an empty selection as well as an unknown name: an empty required
    set would let /ready report ready with every bucket unreachable, which is
    the opposite of what READY_REQUIRE_SOURCES exists to express.
    """
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        blank(key)
    names = frozenset(part.strip().lower() for part in raw.split(",") if part.strip())
    if not names:
        raise ValueError(f"{key} must name at least one source, got {raw!r}")
    unknown = sorted(names - _VALID_SOURCES)
    if unknown:
        raise ValueError(f"{key} has unknown source(s) {unknown}, valid: {sorted(_VALID_SOURCES)}")
    return names


@dataclass(frozen=True)
class Config:
    """Process configuration. Construct with Config.from_env()."""

    port: int = _DEFAULT_PORT
    log_level: str = _DEFAULT_LOG_LEVEL
    s3_bucket_l2: str = _DEFAULT_BUCKET_L2
    s3_bucket_l3: str = _DEFAULT_BUCKET_L3
    aws_region: str = _DEFAULT_AWS_REGION
    discovery_ttl_seconds: int = _DEFAULT_DISCOVERY_TTL_SECONDS
    max_payload_bytes: int = _DEFAULT_MAX_PAYLOAD_BYTES
    cache_max_bytes: int = _DEFAULT_CACHE_MAX_BYTES
    cache_max_entries: int = _DEFAULT_CACHE_MAX_ENTRIES
    geojson_decimate: int = _DEFAULT_GEOJSON_DECIMATE
    # start:stop:step in dBZ. stop is EXCLUSIVE, matching range(), so the
    # default's top band is 75, not 80.
    geojson_dbz_levels: tuple[int, int, int] = _DEFAULT_GEOJSON_DBZ_LEVELS
    # These two are COMPUTED in from_env() -- min(4, cpu quota) and twice the
    # worker count. The values here are only what a bare Config() would get.
    render_workers: int = _MAX_RENDER_WORKERS
    render_queue_depth: int = 2 * _MAX_RENDER_WORKERS
    render_queue_timeout: float = _DEFAULT_RENDER_QUEUE_TIMEOUT
    # Applied between decode and render, to every format -- see rangeclip.
    range_limit_km: float = _DEFAULT_RANGE_LIMIT_KM
    geojson_min_dbz: float = _DEFAULT_GEOJSON_MIN_DBZ
    ready_require_sources: frozenset[str] = _DEFAULT_READY_REQUIRE_SOURCES
    ready_cache_seconds: int = _DEFAULT_READY_CACHE_SECONDS
    ready_fail_on_queue_full: bool = _DEFAULT_READY_FAIL_ON_QUEUE_FULL
    ready_queue_saturated_seconds: float = _DEFAULT_READY_QUEUE_SATURATED_SECONDS

    # ClassVar: this is the key registry, not a field. As a plain field it
    # would be the 15th __init__ parameter, would appear in __eq__ and
    # __repr__, and Config(..., ENV_KEYS=()) would construct an instance
    # carrying a different key set.
    ENV_KEYS: ClassVar[tuple[str, ...]] = (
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
        "RANGE_LIMIT_KM",
        "GEOJSON_MIN_DBZ",
        "READY_REQUIRE_SOURCES",
        "READY_CACHE_SECONDS",
        "READY_FAIL_ON_QUEUE_FULL",
        "READY_QUEUE_SATURATED_SECONDS",
    )

    @classmethod
    def from_env(cls) -> Config:
        port = int_env("PORT", _DEFAULT_PORT, minimum=1)
        if port > 65535:
            raise ValueError(f"PORT must be <= 65535, got {port}")

        log_level = str_env("LOG_LEVEL", _DEFAULT_LOG_LEVEL).upper()
        if log_level not in _VALID_LOG_LEVELS:
            raise ValueError(
                f"LOG_LEVEL must be one of {sorted(_VALID_LOG_LEVELS)}, got {log_level!r}"
            )

        workers = int_env("RENDER_WORKERS", min(_MAX_RENDER_WORKERS, _cpu_quota()), minimum=1)
        queue_depth = int_env("RENDER_QUEUE_DEPTH", 2 * workers, minimum=1)

        range_limit_km = float_env(
            "RANGE_LIMIT_KM", _DEFAULT_RANGE_LIMIT_KM, minimum=DEFAULT_RANGE_MIN_KM
        )
        if range_limit_km > DEFAULT_RANGE_MAX_KM:
            raise ValueError(
                f"RANGE_LIMIT_KM must be <= {DEFAULT_RANGE_MAX_KM:.0f}, got {range_limit_km}"
            )

        geojson_min_dbz = float_env(
            "GEOJSON_MIN_DBZ", _DEFAULT_GEOJSON_MIN_DBZ, minimum=MIN_ENCODABLE_DBZ
        )
        if geojson_min_dbz > MAX_ENCODABLE_DBZ:
            raise ValueError(
                f"GEOJSON_MIN_DBZ must be <= {MAX_ENCODABLE_DBZ:.0f}, got {geojson_min_dbz}"
            )

        return cls(
            port=port,
            log_level=log_level,
            s3_bucket_l2=str_env("S3_BUCKET_L2", _DEFAULT_BUCKET_L2),
            s3_bucket_l3=str_env("S3_BUCKET_L3", _DEFAULT_BUCKET_L3),
            aws_region=str_env("AWS_REGION", _DEFAULT_AWS_REGION),
            discovery_ttl_seconds=int_env(
                "DISCOVERY_TTL_SECONDS", _DEFAULT_DISCOVERY_TTL_SECONDS, minimum=0
            ),
            max_payload_bytes=int_env("MAX_PAYLOAD_BYTES", _DEFAULT_MAX_PAYLOAD_BYTES, minimum=1),
            cache_max_bytes=int_env("CACHE_MAX_BYTES", _DEFAULT_CACHE_MAX_BYTES, minimum=1),
            cache_max_entries=int_env("CACHE_MAX_ENTRIES", _DEFAULT_CACHE_MAX_ENTRIES, minimum=1),
            geojson_decimate=int_env("GEOJSON_DECIMATE", _DEFAULT_GEOJSON_DECIMATE, minimum=1),
            geojson_dbz_levels=_levels_env("GEOJSON_DBZ_LEVELS", _DEFAULT_GEOJSON_DBZ_LEVELS),
            render_workers=workers,
            render_queue_depth=queue_depth,
            render_queue_timeout=float_env(
                "RENDER_QUEUE_TIMEOUT", _DEFAULT_RENDER_QUEUE_TIMEOUT, minimum=0.1
            ),
            range_limit_km=range_limit_km,
            geojson_min_dbz=geojson_min_dbz,
            ready_require_sources=_sources_env(
                "READY_REQUIRE_SOURCES", _DEFAULT_READY_REQUIRE_SOURCES
            ),
            ready_cache_seconds=int_env(
                "READY_CACHE_SECONDS", _DEFAULT_READY_CACHE_SECONDS, minimum=1
            ),
            ready_fail_on_queue_full=bool_env(
                "READY_FAIL_ON_QUEUE_FULL", _DEFAULT_READY_FAIL_ON_QUEUE_FULL
            ),
            ready_queue_saturated_seconds=float_env(
                "READY_QUEUE_SATURATED_SECONDS",
                _DEFAULT_READY_QUEUE_SATURATED_SECONDS,
                minimum=0.0,
            ),
        )

    def dbz_level_values(self) -> list[int]:
        """The contour levels, as a list. stop is exclusive."""
        start, stop, step = self.geojson_dbz_levels
        return list(range(start, stop, step))
