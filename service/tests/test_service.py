import threading
from datetime import UTC, datetime, timedelta
from types import SimpleNamespace

import pytest
from botocore.exceptions import ClientError

from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService, ScanRequest, build_service
from radar_service.sites import resolve
from radar_service.sources.level3 import Level3Source

WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)
ATX = resolve("ATX")
assert ATX is not None


def fake_radar(range_km=(50.0, 150.0, 250.0), value=40.0):
    """The smallest thing rangeclip.clip_to_range can operate on.

    One ray, one gate per listed range, every gate carrying a finite dBZ.
    """
    import numpy as np

    return SimpleNamespace(
        fields={"reflectivity": {"data": np.ma.array([[value] * len(range_km)])}},
        range={"data": np.array([r * 1000.0 for r in range_km])},
    )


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
        # None means "same as product" (the ordinary case). Set to simulate
        # a fallback response -- e.g. Level III serving N0B in place of a
        # requested N0Q -- where the bytes served differ from what was asked.
        self.requested_product_override: str | None = None

    def latest(self, site, product):
        self.latest_calls += 1
        if product not in self.products:
            raise ServiceError("unsupported", "no")
        if not self.ref_or_none:
            return None
        requested = (
            product if self.requested_product_override is None else self.requested_product_override
        )
        return ScanRef(
            source="l2",
            site=site,
            product=product,
            requested_product=requested,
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
            radar=fake_radar(),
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


class RecordingRenderer:
    """Keeps the scan it was handed, so a test can inspect what reached it."""

    name = "png"
    media_type = "image/png"
    accepts_view_options = True
    accepts_min_dbz = True

    def __init__(self) -> None:
        self.scan = None

    def render(self, scan, opts, config):
        from radar_service.renderers.base import RenderResult

        self.scan = scan
        return RenderResult(payload=b"PNGDATA", bbox=None)


class FakeRenderer:
    name = "png"
    media_type = "image/png"
    accepts_view_options = True
    accepts_min_dbz = False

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
    """S4(b): >= is satisfied by a metadata object that is never recomputed
    at all -- the cached value compared against itself. Advance the injected
    clock between calls and require STRICTLY greater, which only holds if
    _with_age actually recomputes."""
    svc, _source, _renderer, _cache = parts
    ticks = [WHEN + timedelta(seconds=10)]
    svc._clock = lambda: ticks[0]  # type: ignore[attr-defined]
    first = svc.serve(_req())
    ticks[0] = ticks[0] + timedelta(seconds=5)
    second = svc.serve(_req())
    assert second.cache_hit is True
    assert second.metadata.data_age_seconds > first.metadata.data_age_seconds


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
    svc._renderers["geojson"] = _geojson_factory("geojson")  # type: ignore[attr-defined]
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


def test_a_rejected_product_never_creates_a_per_key_lock(parts) -> None:
    """The per-key discovery lock must not be keyed on unvalidated input.

    `product` reaches serve() from the query string with only a length bound,
    and rejection happens before queue admission, so nothing rate-limits it.
    Creating the lock ahead of validation retained one Lock per distinct
    bogus string -- measured at 5000 entries from 5000 rejected requests.
    """
    svc, _source, _renderer, _cache = parts
    for i in range(50):
        with pytest.raises(ServiceError) as caught:
            svc.serve(_req(product=f"bogus-{i}"))
        assert caught.value.code == "unsupported"

    assert svc._discovery_key_locks == {}
    assert svc._discovery == {}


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
    svc._renderers["geojson"] = _geojson_factory("geojson")  # type: ignore[attr-defined]
    with pytest.raises(ServiceError) as exc:
        svc.serve(_req(fmt="geojson", supplied_png_params=frozenset({"width"})))
    assert exc.value.code == "unsupported"


def test_geojson_with_no_supplied_png_options_is_fine(parts) -> None:
    """A default-valued option the caller never named must not be rejected."""
    svc, _source, _renderer, _cache = parts
    svc._renderers["geojson"] = _geojson_factory("geojson")  # type: ignore[attr-defined]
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


# --- B1: renderers are built once, at construction, not per request -------


def test_build_service_validates_render_style_before_uvicorn_binds(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """A misconfigured RENDER_* key must fail STARTUP, not the first PNG
    request. build_service() constructs RadarService, which -- since B1 --
    builds every renderer eagerly, so a bad RENDER_DPI surfaces here.

    build_service() had no test at all before this fix.
    """
    monkeypatch.setenv("RENDER_DPI", "")
    with pytest.raises(ValueError, match="RENDER_DPI"):
        build_service(Config())


def test_the_same_renderer_instance_serves_every_request() -> None:
    """Proves renderers are not rebuilt per request: resolving the same
    format twice, as `serve()` does on every call via `_resolve_renderer`,
    must return the identical object both times -- built once at
    construction (using the real default factory, not a test double), not
    reconstructed per call.
    """
    config = Config(discovery_ttl_seconds=0)
    source = FakeSource()
    cache = PayloadCache(max_bytes=10_000, max_entries=10)
    queue = RenderQueue(workers=2, depth=4, timeout=2.0)
    svc = RadarService(config=config, sources={"l2": source}, cache=cache, queue=queue)
    try:
        first = svc._resolve_renderer("png")  # type: ignore[attr-defined]
        second = svc._resolve_renderer("png")  # type: ignore[attr-defined]
        assert first is second
    finally:
        queue.shutdown()


# --- S4: mutants that survived the suite before this fix wave -------------


def test_two_sites_with_the_same_identity_are_not_conflated(parts) -> None:
    """S4(a). Level II identity is a second-resolution timestamp shared
    across 160 sites -- two sites starting a volume in the same second
    must not serve each other's render."""
    svc, _source, renderer, _cache = parts
    svc.serve(_req(site="ATX"))
    svc.serve(_req(site="TLX"))
    assert renderer.calls == 2


def test_view_preset_resolves_to_concrete_center_and_range(parts) -> None:
    """S4(c). ?view=metro had no behavioural test. For ATX, the preset is
    center 47.61/-122.33, range_km 70 -- the renderer must actually see
    those resolved values, not the raw (unresolved) request options."""
    svc, _source, renderer, _cache = parts
    seen: dict[str, object] = {}
    original_render = renderer.render

    def capturing_render(scan, opts, config):
        seen["opts"] = opts
        return original_render(scan, opts, config)

    renderer.render = capturing_render  # type: ignore[method-assign]

    svc.serve(_req(opts=RenderOptions(view="metro")))

    opts = seen["opts"]
    assert (opts.center_lat, opts.center_lon, opts.range_km) == (47.61, -122.33, 70.0)


def test_requested_product_is_part_of_the_cache_key(parts) -> None:
    """S4(d). A direct request and a fallback-served request (e.g. Level
    III's N0B-served-as-N0Q) can produce identical bytes under the same
    `product` but a different `requested_product` -- a shared cache entry
    would report the wrong one to the second caller."""
    svc, source, renderer, _cache = parts
    svc.serve(_req())
    source.requested_product_override = "other-requested-product"
    second = svc.serve(_req())
    assert renderer.calls == 2
    assert second.cache_hit is False


def test_source_valid_by_name_but_not_configured_is_unsupported_not_a_crash(parts) -> None:
    """S4(f). "l3" is a globally valid source name (SOURCE_NAMES) but this
    service was only wired with "l2" (see the `parts` fixture). Indexing
    the sources dict instead of using .get() would raise a bare KeyError
    here -- which the HTTP layer's `except Exception` turns into a generic
    500, not the unsupported/400 this ought to be."""
    svc, _source, _renderer, _cache = parts
    with pytest.raises(ServiceError) as exc:
        svc.serve(_req(source="l3"))
    assert exc.value.code == "unsupported"


def test_concurrent_discovery_misses_for_one_key_coalesce_to_a_single_latest_call(
    parts,
) -> None:
    """S2. N concurrent TTL-misses for the same key must not each run a full
    discovery fan-out -- the first caller's in-flight discovery result must
    be shared with everyone waiting on the same key, not re-run per caller.

    Synchronised with Events, not sleep: the first thread into latest()
    blocks there until every thread has been started and joined against
    that block; the assertion holds regardless of exact scheduling, because
    with a positive TTL any caller who arrives after the first completes
    finds the cache already populated and never calls latest() at all.
    """
    svc, source, _renderer, _cache = parts
    svc._config = Config(discovery_ttl_seconds=30)  # type: ignore[attr-defined]

    entered = threading.Event()
    release = threading.Event()
    count_lock = threading.Lock()
    calls = {"n": 0}
    real_latest = source.latest

    def blocking_latest(site, product):
        with count_lock:
            calls["n"] += 1
        entered.set()
        assert release.wait(timeout=5), "test deadlocked waiting to be released"
        return real_latest(site, product)

    source.latest = blocking_latest  # type: ignore[method-assign]

    threads = [threading.Thread(target=lambda: svc.serve(_req())) for _ in range(8)]
    for t in threads:
        t.start()
    assert entered.wait(timeout=5), "no thread reached latest() within the timeout"
    release.set()
    for t in threads:
        t.join(timeout=5)
        assert not t.is_alive()

    assert calls["n"] == 1, f"expected a single latest() call, got {calls['n']}"


def test_gates_beyond_the_range_limit_never_reach_the_renderer() -> None:
    """RANGE_LIMIT_KM is applied between decode and render, for every format."""
    import numpy as np

    renderer = RecordingRenderer()
    svc = RadarService(
        config=Config(discovery_ttl_seconds=0, range_limit_km=200.0),
        sources={"l2": FakeSource()},
        cache=PayloadCache(max_bytes=10_000, max_entries=10),
        queue=RenderQueue(workers=2, depth=4, timeout=2.0),
        renderer_factory=lambda name: renderer,
    )

    svc.serve(
        ScanRequest(
            site="ATX",
            source="l2",
            product=None,
            fmt="png",
            opts=RenderOptions(),
            supplied_png_params=frozenset(),
        )
    )

    seen = renderer.scan.radar.fields["reflectivity"]["data"]
    # Gates sit at 50, 150 and 250 km; only the last is past the 200 km limit.
    assert list(np.ma.getmaskarray(seen)[0]) == [False, False, True]
