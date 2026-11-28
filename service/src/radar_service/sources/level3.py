"""NEXRAD Level III (NIDS) source.

Keys are flat and real-time only -- ``SSS_PPP_YYYY_MM_DD_HH_MM_SS`` with no
reverse-listing API -- so discovery scans today's UTC date prefix and falls
back to yesterday's rather than paginating the bucket's whole history.

N0B -> N0Q fallback lives here, not in a client: it is a Level III
product-selection rule. When it fires, the ScanRef reports N0Q as the served
product and N0B as the requested one, so no caller is ever told it received
N0B data that it did not.
"""

from __future__ import annotations

import datetime as dt
import tempfile
from typing import Any

import boto3  # type: ignore[import-untyped]
import pyart  # type: ignore[import-untyped]
from botocore import UNSIGNED  # type: ignore[import-untyped]
from botocore.config import Config as BotocoreConfig  # type: ignore[import-untyped]
from botocore.exceptions import (  # type: ignore[import-untyped]
    BotoCoreError,
    ClientError,
)
from pyart.io.nexrad_level3 import NEXRADLevel3File  # type: ignore[import-untyped]

from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, ScanRef
from radar_service.sites import Site

_PRODUCTS = frozenset({"N0B", "N0Q"})
_DEFAULT_PRODUCT = "N0B"
_FALLBACK_FROM = "N0B"
_FALLBACK_TO = "N0Q"


class Level3Source:
    """Discovery, download, and decode for Level III NIDS products."""

    name = "l3"
    products = _PRODUCTS
    default_product = _DEFAULT_PRODUCT

    def __init__(self, *, bucket: str, region: str, client: Any | None = None) -> None:
        self.bucket = bucket
        self.region = region
        self._client = (
            client
            if client is not None
            else boto3.client(
                "s3", region_name=region, config=BotocoreConfig(signature_version=UNSIGNED)
            )
        )

    def latest(self, site: Site, product: str) -> ScanRef | None:
        refs = self.history(site, product, 1)
        return refs[-1] if refs else None

    def history(self, site: Site, product: str, limit: int) -> list[ScanRef]:
        """The most recent ``limit`` scans, OLDEST FIRST.

        latest() is the last element of this, by construction: one ranking
        rule and one ScanRef shape, so the two cannot disagree about which
        scan is newest.
        """
        if product not in self.products:
            raise ServiceError("unsupported", f"product {product!r} is not a Level III product")
        if limit < 1:
            raise ServiceError("unsupported", f"limit must be >= 1, got {limit}")

        refs = self._history_for(site, product, requested=product, limit=limit)
        if not refs and product == _FALLBACK_FROM:
            # Level III product-selection rule, not a client concern.
            refs = self._history_for(site, _FALLBACK_TO, requested=_FALLBACK_FROM, limit=limit)
        return refs

    def _history_for(
        self, site: Site, product: str, *, requested: str, limit: int
    ) -> list[ScanRef]:
        now = dt.datetime.now(dt.UTC)
        entries: list[tuple[str, dt.datetime]] = []
        # Yesterday first: a request spanning local midnight needs both day
        # prefixes, and keys sort chronologically across them.
        for day in (now - dt.timedelta(days=1), now):
            entries += self._list(f"{site.code}_{product}_{day:%Y_%m_%d}")
        if not entries:
            return []
        # Keys embed the scan timestamp, zero-padded, so lexical order is
        # chronological order.
        entries.sort(key=lambda kv: kv[0])
        return [
            ScanRef(
                source=self.name,
                site=site,
                product=product,
                requested_product=requested,
                identity=key,
                scan_time=_scan_time_from_key(key, fallback=uploaded_at),
                uploaded_at=uploaded_at,
                complete=True,  # a NIDS object is whole or absent
                locator=(key,),
            )
            for key, uploaded_at in entries[-limit:]
        ]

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
        try:
            body = self._client.get_object(Bucket=self.bucket, Key=ref.locator[0])["Body"]
            data: bytes = body.read()
            return data
        except (BotoCoreError, ClientError) as exc:
            raise ServiceError("internal", "object download failed") from exc

    def decode(self, raw: bytes, ref: ScanRef) -> DecodedScan:
        with tempfile.NamedTemporaryFile(suffix=".nids") as tmp:
            tmp.write(raw)
            tmp.flush()
            try:
                radar = pyart.io.read_nexrad_level3(tmp.name)
            except Exception as exc:
                raise ServiceError("decode_failed", "could not read NIDS bytes") from exc
            try:
                vcp = _read_vcp(tmp.name)
            except Exception as exc:
                raise ServiceError("decode_failed", "could not read NIDS header") from exc

        try:
            field_name = _reflectivity_field(radar)
            scan_time = _as_datetime(pyart.util.datetime_from_radar(radar))
            elevation = float(radar.fixed_angle["data"][0])
        except Exception as exc:
            raise ServiceError("decode_failed", "NIDS scan is missing expected fields") from exc

        return DecodedScan(
            radar=radar,
            site=ref.site,
            source=self.name,
            product=ref.product,
            requested_product=ref.requested_product,
            scan_time=scan_time,
            elevation_deg=elevation,
            vcp=vcp,
            field_name=field_name,
            complete=True,
            uploaded_at=ref.uploaded_at,
        )


def _as_datetime(value: Any) -> dt.datetime:
    """Coerce Py-ART's scan time to a tz-aware stdlib datetime.

    Py-ART 2.2.5's datetime_from_radar returns a cftime.DatetimeGregorian,
    NOT a datetime: isinstance(value, datetime) is False and .replace(tzinfo=)
    raises TypeError. Calling .replace(tzinfo=...) on it -- as an earlier draft
    did -- makes every Level III decode fail with decode_failed.
    """
    if isinstance(value, dt.datetime):
        return value if value.tzinfo is not None else value.replace(tzinfo=dt.UTC)
    # Index the tuple rather than star-unpacking it: mypy cannot prove a
    # star-unpack yields exactly six positional arguments and reports
    # 'datetime gets multiple values for keyword argument "tzinfo"'.
    t = value.timetuple()
    return dt.datetime(t.tm_year, t.tm_mon, t.tm_mday, t.tm_hour, t.tm_min, t.tm_sec, tzinfo=dt.UTC)


def _read_vcp(path: str) -> int:
    """Read the VCP from the NIDS Product Description Block.

    read_nexrad_level3 does not copy vcp into radar.metadata, but the value is
    right there in prod_descr -- pyart/io/nexrad_level3.py declares
    ("vcp", INT2) in the PDB layout. Opening the file directly is cheap and is
    what the Level III path already did to read the site code.
    """
    nfile = NEXRADLevel3File(path)
    try:
        return int(nfile.prod_descr["vcp"])
    finally:
        nfile.close()


def _reflectivity_field(radar: Any) -> str:
    """The field both renderers read.

    N0B (code 153) and N0Q (code 94) both map to "reflectivity" in Py-ART's
    default config, the same name Level II uses, which is what lets one
    renderer consume either source.
    """
    if "reflectivity" in radar.fields:
        return "reflectivity"
    return str(next(iter(radar.fields)))


def _scan_time_from_key(key: str, *, fallback: dt.datetime) -> dt.datetime:
    """Parse SSS_PPP_YYYY_MM_DD_HH_MM_SS; fall back to S3 LastModified."""
    parts = key.rsplit("_", 6)
    if len(parts) == 7:
        try:
            return dt.datetime.strptime("_".join(parts[1:]), "%Y_%m_%d_%H_%M_%S").replace(
                tzinfo=dt.UTC
            )
        except ValueError:
            pass
    return fallback
