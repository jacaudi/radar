"""Source-agnostic domain types.

DecodedScan is the hinge of the 2x2 matrix: both sources produce it and both
renderers consume it, so neither renderer needs to know which source it came
from. Anything genuinely source-specific stays inside the source module.
"""

from __future__ import annotations

import json
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Any

from radar_service.sites import Site

# Render defaults, carried over from DRAS's renderer so PNG output is
# unchanged for existing callers.
DEFAULT_WIDTH = 1000
DEFAULT_HEIGHT = 1100
DEFAULT_RANGE_KM = 150.0
DEFAULT_RANGE_MIN_KM = 10.0
DEFAULT_RANGE_MAX_KM = 460.0


@dataclass(frozen=True)
class ScanRef:
    """A pointer to one scan in object storage, before it is downloaded.

    ``identity`` uniquely names the scan snapshot and is what the cache key
    folds in: the volume start timestamp for Level II, the object key for
    Level III. ``locator`` is what the source needs to fetch the bytes --
    one key for Level III, every chunk key for Level II.

    ``scan_time`` here is the VOLUME START -- the volume's identity, and the
    cache key. This is deliberately a different value from
    ``DecodedScan.scan_time``, which is the selected sweep's time.
    """

    source: str
    site: Site
    product: str  # what will actually be served (post-fallback)
    requested_product: str  # what the caller asked for
    identity: str
    scan_time: datetime
    uploaded_at: datetime
    complete: bool
    locator: tuple[str, ...]


@dataclass(frozen=True)
class DecodedScan:
    """A decoded scan plus the metadata the response envelope needs.

    ``radar`` is a pyart.core.Radar, typed Any so callers do not pay the
    heavy import. It is always reduced to a single sweep before it gets here.

    ``scan_time`` here is the SELECTED SWEEP's time -- what freshness reports
    to a caller. This is deliberately a different value from
    ``ScanRef.scan_time``, which is the volume start.
    """

    radar: Any
    site: Site
    source: str
    product: str
    requested_product: str
    scan_time: datetime
    elevation_deg: float
    vcp: int
    field_name: str
    complete: bool
    uploaded_at: datetime


@dataclass(frozen=True)
class RenderOptions:
    """Per-request render options. PNG-only; GeoJSON rejects all of these."""

    width: int = DEFAULT_WIDTH
    height: int = DEFAULT_HEIGHT
    range_km: float = DEFAULT_RANGE_KM
    center_lat: float | None = None
    center_lon: float | None = None
    # Named preset, e.g. view=metro. When set it overrides center and range;
    # resolution happens in service.py so the cache key sees resolved values.
    view: str | None = None


def _iso_z(value: datetime) -> str:
    """RFC3339 with a Z suffix rather than +00:00.

    The Z is an ASSERTION that the value is UTC, so this is the one place
    that checks it. strftime formats wall-clock fields and ignores tzinfo
    entirely, so stamping Z unconditionally turns a naive datetime into an
    ambiguous timestamp and a non-UTC aware one into a timestamp wrong by
    its offset -- emitted as an authoritative observation time with no
    error anywhere downstream. Both decoders (pyart's volume start,
    NEXRADLevel3File's product times) are exactly the kind of library
    surface that can hand back a naive datetime, and this is the single
    funnel every datetime in the envelope passes through.
    """
    if value.tzinfo is None or value.utcoffset() is None:
        raise ValueError(f"naive datetime reached Metadata serialization: {value!r}")
    return value.astimezone(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


@dataclass(frozen=True)
class Metadata:
    """The X-Radar-Metadata envelope, shared by both formats."""

    site: str
    icao: str
    source: str
    product: str
    requested_product: str
    fmt: str
    scan_time: datetime
    elevation_deg: float
    vcp: int
    bbox: list[float] | None
    data_age_seconds: float
    complete: bool
    service_version: str

    @classmethod
    def from_scan(
        cls,
        scan: DecodedScan,
        *,
        fmt: str,
        bbox: list[float] | None,
        data_age_seconds: float,
        service_version: str,
    ) -> Metadata:
        return cls(
            site=scan.site.code,
            icao=scan.site.icao,
            source=scan.source,
            product=scan.product,
            requested_product=scan.requested_product,
            fmt=fmt,
            scan_time=scan.scan_time,
            elevation_deg=scan.elevation_deg,
            vcp=scan.vcp,
            bbox=bbox,
            data_age_seconds=data_age_seconds,
            complete=scan.complete,
            service_version=service_version,
        )

    def to_dict(self) -> dict[str, Any]:
        return {
            "site": self.site,
            "icao": self.icao,
            "source": self.source,
            "product": self.product,
            "requested_product": self.requested_product,
            "format": self.fmt,
            "scan_time": _iso_z(self.scan_time),
            "elevation_deg": self.elevation_deg,
            "vcp": self.vcp,
            # A copy: bbox is the one mutable field on a frozen dataclass,
            # and returning it by reference would let a caller mutate a
            # "frozen" Metadata after the fact.
            "bbox": None if self.bbox is None else list(self.bbox),
            "data_age_seconds": self.data_age_seconds,
            "complete": self.complete,
            "service_version": self.service_version,
        }

    def to_header(self) -> str:
        """Compact single-line JSON for the X-Radar-Metadata header."""
        return json.dumps(self.to_dict(), separators=(",", ":"))
