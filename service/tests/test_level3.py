from datetime import UTC, datetime, timedelta
from pathlib import Path

import boto3
import pytest
from botocore.exceptions import ClientError, EndpointConnectionError
from moto import mock_aws

from radar_service.errors import ServiceError
from radar_service.sites import resolve

BUCKET = "unidata-nexrad-level3"
FIXTURE = Path(__file__).parent / "fixtures" / "TLX_N0B.nids"
TLX = resolve("TLX")
assert TLX is not None


def _key_for(product: str, when: datetime) -> str:
    return f"TLX_{product}_{when:%Y_%m_%d_%H_%M_%S}"


@pytest.fixture
def s3_bucket():
    with mock_aws():
        client = boto3.client("s3", region_name="us-east-1")
        client.create_bucket(Bucket=BUCKET)
        yield client


def _source(client):
    from radar_service.sources.level3 import Level3Source

    return Level3Source(bucket=BUCKET, region="us-east-1", client=client)


def test_latest_returns_none_when_bucket_is_empty(s3_bucket) -> None:
    assert _source(s3_bucket).latest(TLX, "N0B") is None


def test_latest_picks_the_newest_key_for_today(s3_bucket) -> None:
    now = datetime.now(UTC)
    older = _key_for("N0B", now.replace(hour=1, minute=0, second=0))
    newer = _key_for("N0B", now.replace(hour=1, minute=6, second=0))
    for key in (older, newer):
        s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=b"x")
    ref = _source(s3_bucket).latest(TLX, "N0B")
    assert ref is not None
    assert ref.locator == (newer,)
    assert ref.identity == newer
    assert ref.complete is True
    assert ref.product == "N0B"


def test_latest_falls_back_to_yesterday_across_the_utc_boundary(s3_bucket) -> None:
    yesterday = datetime.now(UTC) - timedelta(days=1)
    key = _key_for("N0B", yesterday.replace(hour=23, minute=58, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=b"x")
    ref = _source(s3_bucket).latest(TLX, "N0B")
    assert ref is not None
    assert ref.locator == (key,)


def test_n0b_falls_back_to_n0q_and_reports_what_it_served(s3_bucket) -> None:
    now = datetime.now(UTC)
    key = _key_for("N0Q", now.replace(hour=2, minute=0, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=b"x")
    ref = _source(s3_bucket).latest(TLX, "N0B")
    assert ref is not None
    assert ref.product == "N0Q"
    assert ref.requested_product == "N0B"
    assert ref.locator == (key,)


def test_n0q_never_falls_back_further(s3_bucket) -> None:
    # An N0B object MUST be present, or this asserts nothing: against an
    # empty bucket the result is None whether or not the no-further-fallback
    # guard exists, which is the same scenario as the empty-bucket test.
    now = datetime.now(UTC)
    s3_bucket.put_object(
        Bucket=BUCKET,
        Key=_key_for("N0B", now.replace(hour=2, minute=0, second=0)),
        Body=b"x",
    )
    assert _source(s3_bucket).latest(TLX, "N0Q") is None


def test_unsupported_product_raises(s3_bucket) -> None:
    with pytest.raises(ServiceError) as exc:
        _source(s3_bucket).latest(TLX, "NOPE")
    assert exc.value.code == "unsupported"


def test_download_returns_the_object_bytes(s3_bucket) -> None:
    now = datetime.now(UTC)
    key = _key_for("N0B", now.replace(hour=3, minute=0, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=FIXTURE.read_bytes())
    src = _source(s3_bucket)
    ref = src.latest(TLX, "N0B")
    assert ref is not None
    assert src.download(ref) == FIXTURE.read_bytes()


def test_decode_the_committed_fixture(s3_bucket) -> None:
    now = datetime.now(UTC)
    key = _key_for("N0B", now.replace(hour=4, minute=0, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=FIXTURE.read_bytes())
    src = _source(s3_bucket)
    ref = src.latest(TLX, "N0B")
    assert ref is not None
    scan = src.decode(FIXTURE.read_bytes(), ref)

    assert scan.site.code == "TLX"
    assert scan.source == "l3"
    assert scan.product == "N0B"
    assert scan.field_name == "reflectivity"
    assert scan.complete is True
    # VCP is exposed on the Level III path via the Product Description Block.
    assert scan.vcp == 35
    assert isinstance(scan.scan_time, datetime)
    assert scan.scan_time.tzinfo is not None
    assert scan.elevation_deg >= 0.0
    assert "reflectivity" in scan.radar.fields


def test_decode_rejects_garbage(s3_bucket) -> None:
    now = datetime.now(UTC)
    key = _key_for("N0B", now.replace(hour=5, minute=0, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=b"not a nids file")
    src = _source(s3_bucket)
    ref = src.latest(TLX, "N0B")
    assert ref is not None
    with pytest.raises(ServiceError) as exc:
        src.decode(b"not a nids file", ref)
    assert exc.value.code == "decode_failed"


def test_registry_exposes_both_names() -> None:
    from radar_service import sources

    # The wire contract Task 13 validates against. It does not change when
    # Task 6 adds the "l2" builder, so assert it exactly.
    assert sources.SOURCE_NAMES == ("l2", "l3")
    assert sources.DEFAULT_SOURCE == "l2"


def test_build_sources_builds_only_what_exists() -> None:
    from radar_service import sources
    from radar_service.config import Config

    # Task 6 adds "l2" here once level2.py exists -- this assertion is meant
    # to fail then, prompting that builder to update it.
    assert sorted(sources.build_sources(Config())) == ["l3"]


def test_default_client_is_anonymous() -> None:
    """Constraint 4 is otherwise verified by reading only.

    Every other test injects a moto client, so dropping the UNSIGNED config
    from the default path would pass the whole suite. boto3.client() makes
    no network call, so constructing one here is safe.
    """
    from botocore import UNSIGNED

    from radar_service.sources.level3 import Level3Source

    source = Level3Source(bucket=BUCKET, region="us-east-1")
    assert source._client.meta.config.signature_version is UNSIGNED


@pytest.mark.parametrize(
    "exc",
    [
        EndpointConnectionError(endpoint_url=f"https://{BUCKET}.s3.amazonaws.com/"),
        ClientError(
            {"Error": {"Code": "AccessDenied", "Message": "Access Denied"}},
            "ListObjectsV2",
        ),
    ],
    ids=["botocore", "client"],
)
def test_s3_failure_becomes_internal_without_leaking_the_bucket(exc) -> None:
    """An S3 failure must not be swallowed into None, and must not leak.

    EndpointConnectionError is the case that matters: it derives from
    BotoCoreError rather than ClientError, and its str() carries the bucket,
    the region and the prefix.
    """

    class _Failing:
        def get_paginator(self, _name: str) -> object:
            raise exc

    from radar_service.sources.level3 import Level3Source

    source = Level3Source(bucket=BUCKET, region="us-east-1", client=_Failing())
    with pytest.raises(ServiceError) as caught:
        source.latest(TLX, "N0B")
    assert caught.value.code == "internal"
    assert BUCKET not in caught.value.detail
    assert "TLX" not in caught.value.detail
