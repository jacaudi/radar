"""Source registry. A new source is a new module plus one entry here."""

from __future__ import annotations

from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.sources.base import Source
from radar_service.sources.level3 import Level3Source

SOURCE_NAMES: tuple[str, ...] = ("l2", "l3")
DEFAULT_SOURCE = "l2"


def build_sources(config: Config) -> dict[str, Source]:
    """Construct every source from configuration.

    Task 6 adds the "l2" entry along with level2.py. Until then this builds
    the sources that exist: a forward import of a module the next task
    creates would make this function raise ImportError on every call, and
    would need a type: ignore that someone has to remember to delete.
    SOURCE_NAMES still advertises both, because it is the wire contract the
    HTTP layer validates against and it does not change between tasks.
    """
    return {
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
