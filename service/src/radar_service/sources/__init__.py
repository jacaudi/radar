"""Source registry. A new source is a new module plus one entry here."""

from __future__ import annotations

from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.sources.base import Source
from radar_service.sources.level3 import Level3Source

SOURCE_NAMES: tuple[str, ...] = ("l2", "l3")
DEFAULT_SOURCE = "l2"


def build_sources(config: Config) -> dict[str, Source]:
    """Construct every source from configuration."""
    # Task 6 creates level2.py. Until then this module does not exist, and
    # mypy --strict, which resolves radar_service as an installed package via
    # the editable .pth rather than through mypy_path, reports the missing
    # submodule as import-untyped rather than import-not-found. Task 6 must
    # delete this ignore -- mypy reports it unused once level2.py exists.
    from radar_service.sources.level2 import Level2Source  # type: ignore[import-untyped]

    return {
        "l2": Level2Source(bucket=config.s3_bucket_l2, region=config.aws_region),
        "l3": Level3Source(bucket=config.s3_bucket_l3, region=config.aws_region),
    }


def validate_source_name(name: str) -> str:
    if name not in SOURCE_NAMES:
        raise ServiceError("unsupported", f"source must be one of {list(SOURCE_NAMES)}")
    return name


__all__ = [
    "DEFAULT_SOURCE",
    "SOURCE_NAMES",
    "Source",
    "build_sources",
    "validate_source_name",
]
