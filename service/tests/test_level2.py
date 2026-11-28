import gzip
from datetime import UTC, datetime
from pathlib import Path

import boto3
import pytest
from moto import mock_aws

from radar_service.errors import ServiceError
from radar_service.sites import resolve

BUCKET = "unidata-nexrad-level2-chunks"
FIXTURE = Path(__file__).parent / "fixtures" / "KATX_test.ar2v.gz"
ATX = resolve("ATX")
assert ATX is not None


@pytest.fixture
def s3_bucket():
    with mock_aws():
        client = boto3.client("s3", region_name="us-east-1")
        client.create_bucket(Bucket=BUCKET)
        yield client


def _source(client):
    from radar_service.sources.level2 import Level2Source

    return Level2Source(bucket=BUCKET, region="us-east-1", client=client)


def _put_volume(client, *, slot: int, stamp: str, chunks: list[tuple[str, bytes]]) -> None:
    """chunks is [(suffix, body)], suffix like '001-S' or '002-E'."""
    for suffix, body in chunks:
        client.put_object(Bucket=BUCKET, Key=f"KATX/{slot}/{stamp}-{suffix}", Body=body)


def test_latest_returns_none_when_empty(s3_bucket) -> None:
    assert _source(s3_bucket).latest(ATX, "base_reflectivity") is None


def test_latest_keys_on_icao_not_the_three_char_code(s3_bucket) -> None:
    _put_volume(s3_bucket, slot=1, stamp="20260918-143000", chunks=[("001-S", b"a")])
    # Same data under the 3-char code must NOT be found.
    s3_bucket.put_object(Bucket=BUCKET, Key="ATX/1/20260918-143000-001-S", Body=b"z")
    ref = _source(s3_bucket).latest(ATX, "base_reflectivity")
    assert ref is not None
    assert all(k.startswith("KATX/") for k in ref.locator)


def test_latest_picks_the_newest_volume_across_slots(s3_bucket) -> None:
    _put_volume(s3_bucket, slot=5, stamp="20260918-140000", chunks=[("001-S", b"a")])
    _put_volume(s3_bucket, slot=2, stamp="20260918-143000", chunks=[("001-S", b"b")])
    ref = _source(s3_bucket).latest(ATX, "base_reflectivity")
    assert ref is not None
    assert ref.identity == "20260918-143000"
    assert ref.scan_time == datetime(2026, 9, 18, 14, 30, 0, tzinfo=UTC)


def test_chunks_are_ordered_and_concatenated(s3_bucket) -> None:
    _put_volume(
        s3_bucket,
        slot=3,
        stamp="20260918-150000",
        chunks=[("002-I", b"second"), ("001-S", b"first"), ("003-E", b"third")],
    )
    src = _source(s3_bucket)
    ref = src.latest(ATX, "base_reflectivity")
    assert ref is not None
    assert src.download(ref) == b"firstsecondthird"


def test_complete_is_true_only_when_an_end_chunk_is_present(s3_bucket) -> None:
    _put_volume(
        s3_bucket, slot=4, stamp="20260918-160000", chunks=[("001-S", b"a"), ("002-I", b"b")]
    )
    ref = _source(s3_bucket).latest(ATX, "base_reflectivity")
    assert ref is not None
    assert ref.complete is False

    _put_volume(s3_bucket, slot=4, stamp="20260918-160000", chunks=[("003-E", b"c")])
    ref2 = _source(s3_bucket).latest(ATX, "base_reflectivity")
    assert ref2 is not None
    assert ref2.complete is True


def test_a_slot_mid_overwrite_keeps_only_the_winning_volume(s3_bucket) -> None:
    # Slots are reused; a slot can briefly hold two volumes' chunks.
    _put_volume(s3_bucket, slot=7, stamp="20260918-120000", chunks=[("001-S", b"old")])
    _put_volume(s3_bucket, slot=7, stamp="20260918-170000", chunks=[("001-S", b"new")])
    src = _source(s3_bucket)
    ref = src.latest(ATX, "base_reflectivity")
    assert ref is not None
    assert src.download(ref) == b"new"


def test_header_only_volume_does_not_beat_a_complete_one(s3_bucket) -> None:
    # A slot mid-fill -- only the volume-header chunk landed -- must not
    # displace a complete volume elsewhere just because its stamp is newer.
    _put_volume(
        s3_bucket,
        slot=1,
        stamp="20260918-140000",
        chunks=[("001-S", b"a"), ("002-I", b"b"), ("003-E", b"c")],
    )
    _put_volume(s3_bucket, slot=2, stamp="20260918-143000", chunks=[("001-S", b"z")])
    ref = _source(s3_bucket).latest(ATX, "base_reflectivity")
    assert ref is not None
    assert ref.identity == "20260918-140000"


def test_header_only_chunk_in_a_reused_slot_does_not_beat_a_complete_volume_elsewhere(
    s3_bucket,
) -> None:
    """S1: a slot mid-overwrite can hold a stale COMPLETE volume's chunks
    plus the new volume's lone -S chunk. Unfiltered, that mixed suffix set
    (S, I, E, S) reads as "not header-only" and the slot wins on its newest
    (header-only) stamp -- exactly the case has_started_only exists to
    catch, defeated by testing it before the winning-stamp filter runs.
    """
    _put_volume(
        s3_bucket,
        slot=1,
        stamp="20260918-165500",
        chunks=[("001-S", b"a"), ("002-I", b"b"), ("003-E", b"c")],
    )
    _put_volume(
        s3_bucket,
        slot=7,
        stamp="20260918-160000",
        chunks=[("001-S", b"x"), ("002-I", b"y"), ("003-E", b"z")],
    )
    _put_volume(s3_bucket, slot=7, stamp="20260918-170000", chunks=[("001-S", b"new")])

    ref = _source(s3_bucket).latest(ATX, "base_reflectivity")
    assert ref is not None
    assert ref.identity == "20260918-165500"
    assert ref.complete is True


def test_header_only_volume_is_returned_when_it_is_the_only_candidate(s3_bucket) -> None:
    # The guard must not turn "a fresh scan just started arriving" into "no
    # scan at all" -- a 502 the caller can retry beats inventing an absence.
    _put_volume(s3_bucket, slot=9, stamp="20260918-150000", chunks=[("001-S", b"z")])
    ref = _source(s3_bucket).latest(ATX, "base_reflectivity")
    assert ref is not None
    assert ref.identity == "20260918-150000"


def test_unsupported_product_raises(s3_bucket) -> None:
    with pytest.raises(ServiceError) as exc:
        _source(s3_bucket).latest(ATX, "N0B")
    assert exc.value.code == "unsupported"


def test_decode_the_committed_fixture(s3_bucket) -> None:
    from radar_service.model import ScanRef

    raw = gzip.decompress(FIXTURE.read_bytes())
    ref = ScanRef(
        source="l2",
        site=ATX,
        product="base_reflectivity",
        requested_product="base_reflectivity",
        identity="20260918-143000",
        scan_time=datetime(2026, 9, 18, 14, 30, tzinfo=UTC),
        uploaded_at=datetime(2026, 9, 18, 14, 31, tzinfo=UTC),
        complete=True,
        locator=("KATX/1/20260918-143000-001-S",),
    )
    scan = _source(s3_bucket).decode(raw, ref)

    assert scan.site.code == "ATX"
    assert scan.source == "l2"
    assert scan.field_name == "reflectivity"
    assert scan.vcp == 35
    assert scan.scan_time.tzinfo is not None
    # The fixture's lowest tilt is 0.48 degrees, not 0.50.
    assert 0.4 <= scan.elevation_deg <= 0.6
    assert scan.radar.nsweeps == 1, "decode must reduce to a single sweep"
    # scan_time is the SELECTED SWEEP's own time, not the volume start.
    # Measured on this fixture: time["units"] is
    #     "seconds since 2026-05-01T18:09:41Z"
    # and time["data"][0] for sweep 6 is 288.643 s, so the sweep was taken at
    # 2026-05-01T18:14:29.643Z, 4m49s into the volume.
    #
    # The ScanRef above carries a SYNTHETIC scan_time (this test builds it by
    # hand), so comparing against it proves nothing. Assert the real value.
    assert scan.scan_time == datetime(2026, 5, 1, 18, 14, 29, 643000, tzinfo=UTC)

    volume_start = datetime(2026, 5, 1, 18, 9, 41, tzinfo=UTC)
    assert scan.scan_time > volume_start
    assert (scan.scan_time - volume_start).total_seconds() > 60


def test_decode_rejects_garbage(s3_bucket) -> None:
    from radar_service.model import ScanRef

    ref = ScanRef(
        source="l2",
        site=ATX,
        product="base_reflectivity",
        requested_product="base_reflectivity",
        identity="x",
        scan_time=datetime(2026, 9, 18, tzinfo=UTC),
        uploaded_at=datetime(2026, 9, 18, tzinfo=UTC),
        complete=True,
        locator=("KATX/1/x",),
    )
    with pytest.raises(ServiceError) as exc:
        _source(s3_bucket).decode(b"not a volume", ref)
    assert exc.value.code == "decode_failed"


def test_select_sweep_takes_the_last_lowest_tilt_surveillance_cut() -> None:
    import numpy as np
    import pyart

    from radar_service.sources.level2 import select_sweep

    raw = gzip.decompress(FIXTURE.read_bytes())
    import io

    radar = pyart.io.read_nexrad_archive(io.BytesIO(raw))
    angles = np.asarray(radar.fixed_angle["data"])

    chosen = select_sweep(radar)

    # Asserted DIRECTLY, not re-derived with the implementation's own
    # expression -- a re-derivation would pass no matter what the rule is.
    # Measured on this fixture (VCP 35, 14 sweeps):
    #   sweep 0  el=0.483  refl=220,484  vel=0        surveillance
    #   sweep 1  el=0.483  refl=192,812  vel=145,436  Doppler
    #   sweep 6  el=0.483  refl=223,476  vel=0        surveillance (SAILS)
    #   sweep 7  el=0.483  refl=196,163  vel=150,921  Doppler
    assert chosen == 6, "must be the last SURVEILLANCE cut, not the Doppler cut"
    assert int(np.ma.count(radar.get_field(chosen, "velocity"))) == 0
    lowest = float(angles.min())
    assert abs(float(angles[chosen]) - lowest) <= 0.15


def test_pyart_does_not_sort_sweeps_by_elevation() -> None:
    """Guard against re-inheriting DRAS's incorrect assumption."""
    import io

    import numpy as np
    import pyart

    raw = gzip.decompress(FIXTURE.read_bytes())
    radar = pyart.io.read_nexrad_archive(io.BytesIO(raw))
    angles = [float(a) for a in np.asarray(radar.fixed_angle["data"])]
    assert angles != sorted(angles), "fixture must exercise the unsorted case"


def test_vcp_raises_decode_failed_when_header_carries_no_vcp() -> None:
    """0 is not a valid VCP, so a missing header must raise, not fabricate one."""
    from radar_service.sources.level2 import _vcp

    class _StubRadar:
        def __init__(self) -> None:
            self.metadata: dict[str, object] = {}

    with pytest.raises(ServiceError) as exc:
        _vcp(_StubRadar())
    assert exc.value.code == "decode_failed"


def test_uploaded_at_is_the_newest_chunk_not_the_oldest() -> None:
    """S4(e): a volume's uploaded_at must be the NEWEST chunk's
    LastModified. Chunks land minutes apart across a 4-6 minute volume, so
    reporting the oldest chunk's timestamp overstates data_age_seconds by
    up to a volume duration -- wire-visible in the response metadata.

    Distinct, deterministic LastModified values require a fake client
    rather than moto (consecutive put_object calls can land in the same
    second) or a real sleep (banned -- Events/fakes only).
    """
    from radar_service.sources.level2 import Level2Source

    older = datetime(2026, 9, 18, 15, 0, 0, tzinfo=UTC)
    newer = datetime(2026, 9, 18, 15, 4, 30, tzinfo=UTC)
    prefix = "KATX/6/"

    class _Paginator:
        def paginate(self, Bucket, Prefix):
            if Prefix != prefix:
                return []
            return [
                {
                    "Contents": [
                        {"Key": f"{prefix}20260918-150000-001-S", "LastModified": older},
                        {"Key": f"{prefix}20260918-150000-002-E", "LastModified": newer},
                    ]
                }
            ]

    class _Client:
        def get_paginator(self, _name):
            return _Paginator()

    source = Level2Source(bucket=BUCKET, region="us-east-1", client=_Client())
    ref = source.latest(ATX, "base_reflectivity")
    assert ref is not None
    assert ref.uploaded_at == newer


def test_default_client_is_anonymous() -> None:
    """Constraint 4 is otherwise verified by reading only.

    Every other test injects a moto client, so dropping the UNSIGNED config
    from the default path would pass the whole suite. boto3.client() makes
    no network call, so constructing one here is safe.
    """
    from botocore import UNSIGNED

    from radar_service.sources.level2 import Level2Source

    source = Level2Source(bucket=BUCKET, region="us-east-1")
    assert source._client.meta.config.signature_version is UNSIGNED
