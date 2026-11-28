"""Source.history() — the public way to reach past the freshest scan.

latest() already computes this internally: it gathers every candidate, ranks
them, and keeps the winner. history() is that same work with the discard
step removed, so the two cannot disagree about which scan is newest or how a
ScanRef is built.

It exists because tools/viewer needs several consecutive volumes. Reaching
into Level2Source._list() to get them would freeze a private helper into a
second caller's contract.
"""

from __future__ import annotations

from datetime import UTC, datetime

import boto3
import pytest
from moto import mock_aws

from radar_service.sites import resolve

L2_BUCKET = "unidata-nexrad-level2-chunks"
L3_BUCKET = "unidata-nexrad-level3"
ATX = resolve("ATX")
TLX = resolve("TLX")
assert ATX is not None and TLX is not None


@pytest.fixture
def l3_bucket():
    with mock_aws():
        client = boto3.client("s3", region_name="us-east-1")
        client.create_bucket(Bucket=L3_BUCKET)
        yield client


@pytest.fixture
def l2_bucket():
    with mock_aws():
        client = boto3.client("s3", region_name="us-east-1")
        client.create_bucket(Bucket=L2_BUCKET)
        yield client


def _l3(client):
    from radar_service.sources.level3 import Level3Source

    return Level3Source(bucket=L3_BUCKET, region="us-east-1", client=client)


def _l2(client):
    from radar_service.sources.level2 import Level2Source

    return Level2Source(bucket=L2_BUCKET, region="us-east-1", client=client)


def _put_l3(client, minute: int) -> str:
    now = datetime.now(UTC).replace(hour=3, minute=minute, second=0, microsecond=0)
    key = f"TLX_N0B_{now:%Y_%m_%d_%H_%M_%S}"
    client.put_object(Bucket=L3_BUCKET, Key=key, Body=b"x")
    return key


def _put_l2(client, *, slot: int, stamp: str) -> None:
    for suffix in ("001-S", "002-I", "003-E"):
        client.put_object(Bucket=L2_BUCKET, Key=f"KATX/{slot}/{stamp}-{suffix}", Body=b"x")


def test_l3_history_is_empty_when_nothing_is_stored(l3_bucket) -> None:
    assert _l3(l3_bucket).history(TLX, "N0B", 5) == []


def test_l3_history_returns_oldest_first(l3_bucket) -> None:
    for minute in (10, 20, 30):
        _put_l3(l3_bucket, minute)

    refs = _l3(l3_bucket).history(TLX, "N0B", 5)

    assert [r.scan_time.minute for r in refs] == [10, 20, 30]


def test_l3_history_honours_the_limit_keeping_the_newest(l3_bucket) -> None:
    for minute in (10, 20, 30, 40):
        _put_l3(l3_bucket, minute)

    refs = _l3(l3_bucket).history(TLX, "N0B", 2)

    assert [r.scan_time.minute for r in refs] == [30, 40]


def test_l3_latest_agrees_with_the_last_of_history(l3_bucket) -> None:
    """The two must never disagree about which scan is newest."""
    for minute in (10, 20, 30):
        _put_l3(l3_bucket, minute)

    src = _l3(l3_bucket)
    assert src.latest(TLX, "N0B") == src.history(TLX, "N0B", 3)[-1]


def test_l2_history_returns_one_ref_per_volume_oldest_first(l2_bucket) -> None:
    _put_l2(l2_bucket, slot=1, stamp="20260920-221500")
    _put_l2(l2_bucket, slot=2, stamp="20260920-222000")
    _put_l2(l2_bucket, slot=3, stamp="20260920-222500")

    refs = _l2(l2_bucket).history(ATX, "base_reflectivity", 5)

    assert [r.identity for r in refs] == [
        "20260920-221500",
        "20260920-222000",
        "20260920-222500",
    ]
    assert all(len(r.locator) == 3 for r in refs)


def test_l2_latest_agrees_with_the_last_of_history(l2_bucket) -> None:
    _put_l2(l2_bucket, slot=1, stamp="20260920-221500")
    _put_l2(l2_bucket, slot=2, stamp="20260920-222000")

    src = _l2(l2_bucket)
    assert src.latest(ATX, "base_reflectivity") == src.history(ATX, "base_reflectivity", 2)[-1]


def test_l2_history_skips_header_only_volumes(l2_bucket) -> None:
    """A slot holding only a -S chunk has no sweep to render, in either path."""
    _put_l2(l2_bucket, slot=1, stamp="20260920-221500")
    l2_bucket.put_object(Bucket=L2_BUCKET, Key="KATX/2/20260920-223000-001-S", Body=b"x")

    refs = _l2(l2_bucket).history(ATX, "base_reflectivity", 5)

    assert [r.identity for r in refs] == ["20260920-221500"]
