import threading
from datetime import UTC, datetime, timedelta

import pytest
from botocore.exceptions import ClientError

from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService, ScanRequest
from radar_service.sites import resolve
from radar_service.sources.level3 import Level3Source

WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)
ATX = resolve("ATX")
assert ATX is not None


class FakeSource:
    name = "l2"
    products = frozenset({"base_reflectivity"})
    default_product = "base_reflectivity"

    def __init__(self) -> None:
        self.latest_calls = 0
        self.download_calls = 0
        self.decode_calls = 0
        self.identity = "vol-1"
        self.ref_or_none: bool = True
        # Mutable so tests can simulate a Level II volume growing mid-cycle:
        # same identity, more chunks landed. Defaults match the literals the
        # plan's fence originally hardcoded here, so every test that doesn't
        # touch these keeps its prior behavior.
        self.locator: tuple[str, ...] = ("k",)
        self.complete: bool = True

    def latest(self, site, product):
        self.latest_calls += 1
        if product not in self.products:
            raise ServiceError("unsupported", "no")
        if not self.ref_or_none:
            return None
        return ScanRef(
            source="l2",
            site=site,
            product=product,
            requested_product=product,
            identity=self.identity,
            scan_time=WHEN,
            uploaded_at=WHEN,
            complete=self.complete,
            locator=self.locator,
        )

    def download(self, ref):
        self.download_calls += 1
        return b"raw"

    def decode(self, raw, ref):
        self.decode_calls += 1
        return DecodedScan(
            radar=object(),
            site=ref.site,
            source="l2",
            product=ref.product,
            requested_product=ref.requested_product,
            scan_time=WHEN,
            elevation_deg=0.48,
            vcp=35,
            field_name="reflectivity",
            complete=True,
            uploaded_at=ref.uploaded_at,
        )


class FakeRenderer:
    name = "png"
    media_type = "image/png"
    accepts_view_options = True

    def __init__(self, payload: bytes = b"PNGDATA") -> None:
        self.payload = payload
        self.calls = 0

    def render(self, scan, opts, config):
        from radar_service.renderers.base import RenderResult

        self.calls += 1
        return RenderResult(payload=self.payload, bbox=[-1.0, -1.0, 1.0, 1.0])


@pytest.fixture
def parts():
    config = Config(discovery_ttl_seconds=0)
    source = FakeSource()
    renderer = FakeRenderer()
    cache = PayloadCache(max_bytes=10_000, max_entries=10)
    queue = RenderQueue(workers=2, depth=4, timeout=2.0)
    svc = RadarService(
        config=config,
        sources={"l2": source},
        cache=cache,
        queue=queue,
        renderer_factory=lambda name: renderer,
    )
    yield svc, source, renderer, cache
    queue.shutdown()


def _req(**kw) -> ScanRequest:
    base = {
        "site": "ATX",
        "source": "l2",
        "product": None,
        "fmt": "png",
        "opts": RenderOptions(),
        "supplied_png_params": frozenset(),
    }
    base.update(kw)
    return ScanRequest(**base)  # type: ignore[arg-type]


def test_serves_a_render(parts) -> None:
    svc, _source, renderer, _cache = parts
    resp = svc.serve(_req())
    assert resp.payload == b"PNGDATA"
    assert resp.media_type == "image/png"
    assert resp.cache_hit is False
    assert resp.metadata.site == "ATX"
    assert renderer.calls == 1


def test_unknown_site_is_rejected_before_any_s3_call(parts) -> None:
    svc, source, _renderer, _cache = parts
    with pytest.raises(ServiceError) as exc:
        svc.serve(_req(site="ZZZ"))
    assert exc.value.code == "unknown_site"
    assert source.latest_calls == 0


def test_icao_form_is_accepted(parts) -> None:
    svc, _source, _renderer, _cache = parts
    assert svc.serve(_req(site="KATX")).metadata.site == "ATX"


def test_unknown_source_is_rejected(parts) -> None:
    svc, _source, _renderer, _cache = parts
    with pytest.raises(ServiceError) as exc:
        svc.serve(_req(source="l9"))
    assert exc.value.code == "unsupported"


def test_no_recent_scan(parts) -> None:
    svc, source, _renderer, _cache = parts
    source.ref_or_none = False
    with pytest.raises(ServiceError) as exc:
        svc.serve(_req())
    assert exc.value.code == "no_recent_scan"


def test_second_identical_request_hits_the_cache(parts) -> None:
    svc, source, renderer, _cache = parts
    svc.serve(_req())
    resp = svc.serve(_req())
    assert resp.cache_hit is True
    assert renderer.calls == 1
    assert source.download_calls == 1


def test_discovery_still_runs_on_a_cache_hit(parts) -> None:
    """Scan identity is part of the key, so latest() must run every time."""
    svc, source, _renderer, _cache = parts
    svc.serve(_req())
    svc.serve(_req())
    assert source.latest_calls == 2


def test_a_new_scan_identity_invalidates_the_cache(parts) -> None:
    svc, source, renderer, _cache = parts
    svc.serve(_req())
    source.identity = "vol-2"
    resp = svc.serve(_req())
    assert resp.cache_hit is False
    assert renderer.calls == 2


def test_render_options_are_part_of_the_cache_key(parts) -> None:
    svc, _source, renderer, _cache = parts
    svc.serve(_req(opts=RenderOptions(width=600)))
    svc.serve(_req(opts=RenderOptions(width=900)))
    assert renderer.calls == 2


def test_data_age_is_recomputed_on_a_cache_hit(parts) -> None:
    svc, _source, _renderer, _cache = parts
    first = svc.serve(_req())
    second = svc.serve(_req())
    assert second.cache_hit is True
    assert second.metadata.data_age_seconds >= first.metadata.data_age_seconds


def test_data_age_is_clamped_at_zero(parts) -> None:
    svc, _source, _renderer, _cache = parts
    # Uploaded "in the future" relative to the clock: NTP skew, not an error.
    svc._clock = lambda: WHEN - timedelta(seconds=5)  # type: ignore[attr-defined]
    assert svc.serve(_req()).metadata.data_age_seconds == 0.0


def test_oversized_payload_is_rejected_and_not_cached(parts) -> None:
    svc, _source, renderer, cache = parts
    renderer.payload = b"x" * 200
    svc._config = Config(discovery_ttl_seconds=0, max_payload_bytes=100)  # type: ignore[attr-defined]
    with pytest.raises(ServiceError) as exc:
        svc.serve(_req())
    assert exc.value.code == "internal"
    assert cache.entry_count == 0


def _geojson_factory(_name):
    from radar_service.renderers.base import RenderResult

    return type(
        "R",
        (),
        {
            "name": "geojson",
            "media_type": "application/geo+json",
            "accepts_view_options": False,
            "render": lambda self, s, o, c: RenderResult(payload=b"{}", bbox=None),
        },
    )()


@pytest.mark.parametrize(
    "first,second",
    [
        ({"width": 400}, {"width": 401}),
        ({"height": 400}, {"height": 401}),
        ({"range_km": 100.0}, {"range_km": 200.0}),
        ({"center_lat": 35.0, "center_lon": -97.0}, {"center_lat": 36.0, "center_lon": -97.0}),
        ({"center_lat": 35.0, "center_lon": -97.0}, {"center_lat": 35.0, "center_lon": -98.0}),
    ],
    ids=["width", "height", "range_km", "center_lat", "center_lon"],
)
def test_every_render_option_is_part_of_the_cache_key(parts, first, second) -> None:
    """One case per dimension.

    A test that varies only width lets height, range_km and both centers be
    deleted from the key with the suite still green -- measured: four
    separate deletions each survived the whole file.
    """
    svc, _source, renderer, _cache = parts
    svc.serve(_req(opts=RenderOptions(**first)))
    svc.serve(_req(opts=RenderOptions(**second)))
    assert renderer.calls == 2


def test_format_is_part_of_the_cache_key(parts) -> None:
    """The worst single omission: a PNG and a GeoJSON request for the same
    scan and options would share one entry, and the second caller would
    receive PNG bytes under Content-Type: application/geo+json.
    """
    svc, _source, _renderer, _cache = parts
    png = svc.serve(_req(fmt="png"))
    svc._renderer_factory = _geojson_factory  # type: ignore[attr-defined]
    geojson = svc.serve(_req(fmt="geojson"))
    assert png.media_type != geojson.media_type
    assert geojson.cache_hit is False


def test_a_growing_level2_volume_is_not_served_from_cache(parts) -> None:
    """Same identity, more chunks: different bytes, so a different key.

    A Level II identity is the volume-start stamp, constant for the whole
    4-6 minute volume, while the chunk set grows throughout it.
    """
    svc, source, renderer, _cache = parts
    source.complete = False
    svc.serve(_req())
    # Same identity; more chunks have landed.
    source.locator = ("k", "k2")
    source.complete = True
    second = svc.serve(_req())
    assert renderer.calls == 2
    assert second.cache_hit is False


def test_download_and_decode_run_inside_the_queue(parts) -> None:
    """The bound only bounds if the expensive work is inside it.

    Hoisting download and decode above submit() leaves the queue bounding
    the render alone while an 8.5 MB fetch and a pyart decode run
    unbounded -- measured: that inversion survived the whole file.
    RenderQueue names its workers, so the thread name is the evidence.
    """
    svc, source, _renderer, _cache = parts
    seen: dict[str, str] = {}

    real_download = source.download
    real_decode = source.decode

    def download(ref):  # type: ignore[no-untyped-def]
        seen["download"] = threading.current_thread().name
        return real_download(ref)

    def decode(raw, ref):  # type: ignore[no-untyped-def]
        seen["decode"] = threading.current_thread().name
        return real_decode(raw, ref)

    source.download = download  # type: ignore[method-assign]
    source.decode = decode  # type: ignore[method-assign]
    svc.serve(_req())

    assert seen["download"].startswith("radar-render")
    assert seen["decode"].startswith("radar-render")


def test_discovery_cache_expires(parts) -> None:
    """Without a monotonic seam this cannot be written at all.

    Measured: removing the TTL comparison entirely -- so a discovery
    result is cached forever -- survived the whole file.

    The `parts` fixture builds its Config with discovery_ttl_seconds=0
    (every other test in this file relies on that to make repeated serve()
    calls re-discover), so this test overrides it to a positive TTL --
    without that override, TTL caching is off entirely and every assertion
    below is false by construction.
    """
    svc, source, _renderer, _cache = parts
    svc._config = Config(discovery_ttl_seconds=30)  # type: ignore[attr-defined]
    ticks = [1000.0]
    svc._monotonic = lambda: ticks[0]  # type: ignore[attr-defined]

    svc.serve(_req())
    assert source.latest_calls == 1

    ticks[0] += svc._config.discovery_ttl_seconds - 1
    svc.serve(_req())
    assert source.latest_calls == 1, "still inside the TTL"

    ticks[0] += 2
    svc.serve(_req())
    assert source.latest_calls == 2, "TTL expired, discovery must re-run"


def test_png_only_options_are_rejected_for_geojson(parts) -> None:
    svc, _source, _renderer, _cache = parts
    svc._renderer_factory = _geojson_factory  # type: ignore[attr-defined]
    with pytest.raises(ServiceError) as exc:
        svc.serve(_req(fmt="geojson", supplied_png_params=frozenset({"width"})))
    assert exc.value.code == "unsupported"


def test_geojson_with_no_supplied_png_options_is_fine(parts) -> None:
    """A default-valued option the caller never named must not be rejected."""
    svc, _source, _renderer, _cache = parts
    svc._renderer_factory = _geojson_factory  # type: ignore[attr-defined]
    assert svc.serve(_req(fmt="geojson")).payload == b"{}"


def test_default_product_is_used_when_none_is_given(parts) -> None:
    svc, _source, _renderer, _cache = parts
    assert svc.serve(_req(product=None)).metadata.product == "base_reflectivity"


def test_discovery_is_ttl_cached(parts) -> None:
    svc, source, _renderer, _cache = parts
    svc._config = Config(discovery_ttl_seconds=60)  # type: ignore[attr-defined]
    svc.serve(_req())
    svc.serve(_req())
    assert source.latest_calls == 1


def test_s3_client_error_detail_never_leaks_bucket_or_key(parts) -> None:
    """Constraint 5, exercised end to end.

    Task 5 could not test the no-leak property in errors.py -- ServiceError's
    `detail` is an opaque str there, with no notion of "S3-shaped" content to
    check. The property is only checkable where a detail gets CONSTRUCTED
    from an S3-facing failure, which is inside a Source implementation
    (level3.py's `except (BotoCoreError, ClientError)` clauses). This test
    drives a real Level3Source, wired into a real RadarService, through a
    stub boto3 client whose ClientError message embeds both a real bucket
    name and a real object key -- and confirms neither survives the full
    discover -> cache-miss -> queue -> download path to the caller.
    """
    svc, _fake_source, _renderer, _cache = parts
    bucket = "unidata-nexrad-level3"
    key = "TLX_N0B_2026_09_18_14_30_00"

    class _StubPaginator:
        def paginate(self, **_kw):
            return [{"Contents": [{"Key": key, "LastModified": WHEN}]}]

    class _StubClient:
        def get_paginator(self, _name):
            return _StubPaginator()

        def get_object(self, **_kw):
            raise ClientError(
                {
                    "Error": {
                        "Code": "AccessDenied",
                        "Message": f"Access Denied for bucket {bucket} key {key}",
                    }
                },
                "GetObject",
            )

    real_source = Level3Source(bucket=bucket, region="us-east-1", client=_StubClient())
    svc._sources = {"l3": real_source}  # type: ignore[attr-defined]

    with pytest.raises(ServiceError) as exc:
        svc.serve(_req(source="l3", product="N0B"))

    assert exc.value.code == "internal"
    assert bucket not in exc.value.detail
    assert key not in exc.value.detail
