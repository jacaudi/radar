"""NEXRAD Level II source, reading the real-time chunks bucket.

Keyed on the 4-char ICAO. Volumes cycle through slot directories 0-999, and
the freshest volume is the slot whose newest chunk filename carries the
largest YYYYMMDD-HHMMSS prefix. Discovery fans out one LIST per slot, which
is what DRAS's renderer does today.

Chunk keys are {ICAO}/{slot}/{YYYYMMDD-HHMMSS}-{NNN}-{TYPE} with TYPE in
{S, I, E}. An in-progress volume (no E chunk) is still served -- rendering
whatever chunks exist is correct -- but it is marked incomplete, which M2's
archive uses to avoid permanently storing a truncated volume.
"""

from __future__ import annotations

import datetime as dt
import io
from concurrent.futures import ThreadPoolExecutor
from typing import Any

import boto3  # type: ignore[import-untyped]
import numpy as np
import pyart  # type: ignore[import-untyped]
from botocore import UNSIGNED  # type: ignore[import-untyped]
from botocore.config import Config as BotocoreConfig  # type: ignore[import-untyped]
from botocore.exceptions import (  # type: ignore[import-untyped]
    BotoCoreError,
    ClientError,
)

from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, ScanRef
from radar_service.sites import Site

VOLUME_SLOTS = range(1000)
_PRODUCTS = frozenset({"base_reflectivity"})
_DEFAULT_PRODUCT = "base_reflectivity"
_STAMP_LEN = 15  # len("YYYYMMDD-HHMMSS")

# Tolerance when grouping sweeps by "lowest tilt". The fixture's lowest
# elevation is 0.48 degrees, not 0.50, so exact matching fails.
_ELEVATION_TOLERANCE_DEG = 0.15


class Level2Source:
    """Discovery, download, and decode for Level II volumes."""

    name = "l2"
    products = _PRODUCTS
    default_product = _DEFAULT_PRODUCT

    def __init__(
        self,
        *,
        bucket: str,
        region: str,
        client: Any | None = None,
        list_workers: int = 64,
    ) -> None:
        self.bucket = bucket
        self.region = region
        self.list_workers = list_workers
        self._client = (
            client
            if client is not None
            else boto3.client(
                "s3",
                region_name=region,
                # Derived, not hardcoded: a caller raising list_workers past the
                # pool size gets connection contention and botocore warnings.
                config=BotocoreConfig(
                    signature_version=UNSIGNED, max_pool_connections=list_workers
                ),
            )
        )

    def latest(self, site: Site, product: str) -> ScanRef | None:
        refs = self.history(site, product, 1)
        return refs[-1] if refs else None

    def history(self, site: Site, product: str, limit: int) -> list[ScanRef]:
        """The most recent ``limit`` volumes, OLDEST FIRST.

        The chunk bucket is a ring of numbered slots holding one volume each,
        so "history" is the same fan-out latest() already performs, ranked and
        then sliced instead of reduced to a winner. latest() is the last
        element of this by construction: one ranking rule, one ScanRef shape.
        """
        if product not in self.products:
            raise ServiceError("unsupported", f"product {product!r} is not a Level II product")
        if limit < 1:
            raise ServiceError("unsupported", f"limit must be >= 1, got {limit}")

        def chunks_for(slot: int) -> tuple[int, list[tuple[str, dt.datetime]]]:
            return slot, self._list(f"{site.icao}/{slot}/")

        with ThreadPoolExecutor(max_workers=self.list_workers) as pool:
            results = list(pool.map(chunks_for, VOLUME_SLOTS))

        non_empty = [
            (slot, sorted(entries, key=lambda kv: kv[0])) for slot, entries in results if entries
        ]
        if not non_empty:
            return []

        def stamp_of(entries: list[tuple[str, dt.datetime]]) -> str:
            return entries[-1][0].rsplit("/", 1)[-1][:_STAMP_LEN]

        def has_started_only(entries: list[tuple[str, dt.datetime]]) -> bool:
            """True when a chunk set holds nothing but a volume-header chunk.

            Serving an in-progress volume is deliberate -- the renderer works
            on whatever chunks are present, and a partial render expires with
            the cache. That reasoning assumes there is something to render.
            A chunk set holding only the -S chunk has the volume header and
            the first radials and nothing else, so it decodes to a fraction
            of a sweep or fails outright -- and because it carries the
            newest stamp, it would beat the complete volume next to it for
            the first seconds of every 4-6 minute cycle, at every site.
            """
            suffixes = [key.rsplit("/", 1)[-1][-2:] for key, _ in entries]
            return all(suffix == "-S" for suffix in suffixes)

        # A slot mid-overwrite can hold two volumes' chunks at once. The
        # winning-stamp filter MUST run per slot, before the -S-only test,
        # not after ranking across slots: a slot holding a stale COMPLETE
        # volume plus a fresh header-only -S chunk has a mixed suffix set
        # (S, I, E, S) that reads as "not header-only" if tested unfiltered,
        # and is filtered down to that lone -S chunk only afterwards.
        # Filtering first, per slot, makes the -S-only test see only the
        # chunks that would actually be served.
        candidates: list[tuple[str, list[tuple[str, dt.datetime]]]] = []
        for _slot, entries in non_empty:
            stamp = stamp_of(entries)
            winning = [
                (key, uploaded)
                for key, uploaded in entries
                if key.rsplit("/", 1)[-1].startswith(stamp)
            ]
            candidates.append((stamp, winning))

        usable = [c for c in candidates if not has_started_only(c[1])]
        # Fall back to header-only volumes only when they are all there is:
        # a 502 the caller can retry beats inventing a scan that is not there.
        ranked = sorted(usable or candidates, key=lambda c: c[0])

        return [self._ref_for(site, product, stamp, winning) for stamp, winning in ranked[-limit:]]

    def _ref_for(
        self, site: Site, product: str, stamp: str, winning: list[tuple[str, dt.datetime]]
    ) -> ScanRef:
        try:
            scan_time = dt.datetime.strptime(stamp, "%Y%m%d-%H%M%S").replace(tzinfo=dt.UTC)
        except ValueError as exc:
            raise ServiceError("internal", "unparseable volume timestamp") from exc

        return ScanRef(
            source=self.name,
            site=site,
            product=product,
            requested_product=product,
            identity=stamp,
            scan_time=scan_time,
            uploaded_at=max(uploaded for _k, uploaded in winning),
            complete=any(key.rsplit("/", 1)[-1].endswith("-E") for key, _ in winning),
            locator=tuple(key for key, _ in winning),
        )

    def _list(self, prefix: str) -> list[tuple[str, dt.datetime]]:
        entries: list[tuple[str, dt.datetime]] = []
        try:
            paginator = self._client.get_paginator("list_objects_v2")
            for page in paginator.paginate(Bucket=self.bucket, Prefix=prefix):
                for item in page.get("Contents", []):
                    entries.append((item["Key"], item["LastModified"]))
        # BotoCoreError too, not just ClientError: EndpointConnectionError,
        # ConnectTimeoutError, ReadTimeoutError and friends derive from it,
        # and their str() carries the bucket, region and prefix. Catching
        # only ClientError lets those propagate around every careful detail
        # string in this file.
        except (BotoCoreError, ClientError) as exc:
            raise ServiceError("internal", "object listing failed") from exc
        return entries

    def download(self, ref: ScanRef) -> bytes:
        """Fetch every chunk concurrently and concatenate in chunk-number order.

        ref.locator is already sorted lexically, which equals chunk-number
        order because the chunk-number field is zero-padded to three digits.
        """

        def fetch(key: str) -> bytes:
            try:
                body = self._client.get_object(Bucket=self.bucket, Key=key)["Body"]
                data: bytes = body.read()
                return data
            except (BotoCoreError, ClientError) as exc:
                raise ServiceError("internal", "object download failed") from exc

        with ThreadPoolExecutor(max_workers=self.list_workers) as pool:
            parts = list(pool.map(fetch, ref.locator))
        return b"".join(parts)

    def decode(self, raw: bytes, ref: ScanRef) -> DecodedScan:
        try:
            radar = pyart.io.read_nexrad_archive(io.BytesIO(raw))
        except Exception as exc:
            raise ServiceError("decode_failed", "could not read Level II volume") from exc

        try:
            sweep = select_sweep(radar)
            single = radar.extract_sweeps([sweep])
            elevation = float(np.asarray(single.fixed_angle["data"])[0])
            scan_time = _sweep_time(single, fallback=ref.scan_time)
            vcp = _vcp(single)
        except ServiceError:
            raise
        except Exception as exc:
            raise ServiceError(
                "decode_failed", "Level II volume is missing expected fields"
            ) from exc

        return DecodedScan(
            radar=single,
            site=ref.site,
            source=self.name,
            product=ref.product,
            requested_product=ref.requested_product,
            scan_time=scan_time,
            elevation_deg=elevation,
            vcp=vcp,
            field_name="reflectivity",
            complete=ref.complete,
            uploaded_at=ref.uploaded_at,
        )


def select_sweep(radar: Any) -> int:
    """Index of the sweep to render.

    "The lowest elevation sweep" is ambiguous on a real volume: VCP 35 has
    four sweeps at 0.48 degrees -- a surveillance cut, a Doppler cut, and
    SAILS/MRLE repeats several minutes later. The rule is the LAST
    SURVEILLANCE cut within tolerance of the minimum elevation: last because
    fresher, surveillance because a Doppler cut's reflectivity is
    range-folded.

    Py-ART returns sweeps in VCP order, NOT sorted by elevation, so index 0
    is not reliably the lowest tilt. DRAS's renderer assumes it is and gets
    away with it only because VCP order happens to start low.
    """
    angles = np.asarray(radar.fixed_angle["data"], dtype=float)
    if angles.size == 0:
        raise ServiceError("decode_failed", "volume has no sweeps")

    lowest = float(angles.min())
    candidates = [
        i
        for i in range(int(angles.size))
        if abs(float(angles[i]) - lowest) <= _ELEVATION_TOLERANCE_DEG
    ]
    # Surveillance cuts carry no velocity; Doppler cuts do. This -- not a
    # reflectivity valid-count -- is what separates them. On the KATX fixture
    # all four lowest-tilt sweeps carry reflectivity (220,484 / 192,812 /
    # 223,476 / 196,163), so a reflectivity condition excludes nothing and
    # would select sweep 7, a Doppler cut with range-folded reflectivity,
    # instead of sweep 6, the fresh surveillance cut.
    surveillance = [
        i
        for i in candidates
        if _field_count(radar, i, "velocity") == 0 and _field_count(radar, i, "reflectivity") > 0
    ]
    if surveillance:
        return max(surveillance)
    with_data = [i for i in candidates if _field_count(radar, i, "reflectivity") > 0]
    if with_data:
        return max(with_data)
    # No further fallback: candidates always contains argmin(angles), because
    # argmin is by definition within tolerance of the minimum, so a
    # `if candidates` branch here would be unreachable and would read as
    # though the tolerance band might miss.
    return max(candidates)


def _field_count(radar: Any, sweep: int, field: str) -> int:
    """Valid (unmasked) sample count for one field in one sweep.

    Returns -1 for a field the volume does not carry at all, which is a
    different thing from a field that is present with no valid gates.
    select_sweep tests velocity == 0 to identify a surveillance cut, so an
    absent velocity field returning 0 would mark EVERY sweep surveillance and
    silently hand back the Doppler cut -- the exact defect the velocity rule
    exists to prevent.
    """
    if field not in radar.fields:
        return -1
    try:
        data = radar.get_field(sweep, field)
    except (KeyError, IndexError):
        return 0
    return int(np.ma.count(data))


def _sweep_time(radar: Any, *, fallback: dt.datetime) -> dt.datetime:
    """The SELECTED SWEEP's time, not the volume start.

    extract_sweeps leaves time["units"] as the volume start, and time["data"]
    as offsets in seconds from it. A SAILS repeat can be five minutes into the
    volume, so reporting the volume start would misstate freshness by that
    much -- and would nullify the reason for selecting the last surveillance
    cut at all. ScanRef.scan_time keeps the volume start, which is the
    volume's identity.
    """
    units = str(radar.time["units"])
    prefix = "seconds since "
    if not units.startswith(prefix):
        return fallback
    iso = units[len(prefix) :].removesuffix("Z")
    try:
        base = dt.datetime.fromisoformat(iso).replace(tzinfo=dt.UTC)
    except ValueError:
        return fallback
    try:
        offset = float(np.asarray(radar.time["data"]).ravel()[0])
    except (KeyError, IndexError, TypeError, ValueError):
        offset = 0.0
    return base + dt.timedelta(seconds=offset)


def _vcp(radar: Any) -> int:
    """VCP number from the volume header.

    Uses `is not None` rather than a truthy check so a present-but-zero value
    is not silently treated as missing.

    Raises rather than returning 0 when the header carries no VCP: 0 is not a
    valid VCP, so returning it satisfies the non-null-int constraint by
    fabricating a value, and ships a scan whose header says something untrue.
    """
    raw = radar.metadata.get("vcp_pattern")
    if raw is None:
        raw = radar.metadata.get("vcp")
    if raw is None:
        raise ServiceError("decode_failed", "volume header carries no VCP")
    try:
        return int(raw)
    except (TypeError, ValueError) as exc:
        raise ServiceError("decode_failed", "volume header carries no VCP") from exc
