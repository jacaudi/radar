"""Request orchestration: validate, discover, cache, queue, render.

Ordering matters and is not arbitrary. Scan identity is part of the cache key,
so source.latest() must run BEFORE the cache lookup -- the lookup is
impossible without it. Discovery is therefore TTL-cached in its own right, so
a repeated request does not pay a full listing every time.

Cache hits bypass the render queue entirely: they are cheap, and that keeps a
hot site being served at full speed while the miss path is saturated.
"""

from __future__ import annotations

import threading
import time
from collections.abc import Callable
from dataclasses import dataclass, replace
from datetime import UTC, datetime

from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, Metadata, RenderOptions, ScanRef
from radar_service.rangeclip import clip_to_range
from radar_service.renderers import DEFAULT_RENDERER, RENDERER_NAMES, Renderer, get_renderer
from radar_service.renderqueue import RenderQueue
from radar_service.sites import Site, resolve
from radar_service.sources import DEFAULT_SOURCE, SOURCE_NAMES, Source
from radar_service.version import VERSION


@dataclass(frozen=True)
class ScanRequest:
    site: str
    source: str
    product: str | None
    fmt: str
    opts: RenderOptions
    # Which PNG-only parameters the caller actually named in the query string.
    # Values cannot tell us: FastAPI fills unsupplied Query params with their
    # defaults, so opts == RenderOptions() is true for both "omitted" and
    # "explicitly set to the default".
    supplied_png_params: frozenset[str] = frozenset()
    # None means "caller did not ask", NOT the configured default: baking the
    # current config in here would key a cached payload on a floor nobody
    # requested, and change that key every time an operator edits the env.
    min_dbz: float | None = None


@dataclass(frozen=True)
class ScanResponse:
    payload: bytes
    metadata: Metadata
    media_type: str
    cache_hit: bool


@dataclass
class _Discovered:
    ref: ScanRef | None
    at: float


class RadarService:
    """One request in, one rendered payload out."""

    def __init__(
        self,
        *,
        config: Config,
        sources: dict[str, Source],
        cache: PayloadCache,
        queue: RenderQueue,
        renderer_factory: Callable[[str], Renderer] = get_renderer,
        clock: Callable[[], datetime] = lambda: datetime.now(UTC),
        # A SECOND clock, deliberately. `clock` is a wall clock and answers
        # "how old is this scan"; a wall clock must never drive a TTL,
        # because an NTP step backwards would extend every entry. They are
        # separate seams because they measure different things -- and
        # without this one, no test can observe discovery expiring.
        monotonic: Callable[[], float] = time.monotonic,
    ) -> None:
        self._config = config
        self._sources = sources
        self._cache = cache
        self._queue = queue
        # Built ONCE, here, rather than per request: PngRenderer.__init__
        # calls RenderStyle.from_env(), which validates every RENDER_* key.
        # Building eagerly at construction time -- reached from build_service()
        # before uvicorn binds -- is what makes a bad RENDER_DPI a startup
        # failure instead of a 500 on the first PNG request. Constructing a
        # new renderer per request would also mean re-reading (and
        # re-validating) the environment on every single call.
        self._renderers: dict[str, Renderer] = {
            name: renderer_factory(name) for name in RENDERER_NAMES
        }
        self._clock = clock
        self._monotonic = monotonic
        self._discovery: dict[tuple[str, str, str], _Discovered] = {}
        self._discovery_lock = threading.Lock()
        # Per-key locks for single-flight discovery, guarded by
        # _discovery_lock for creation. See _discover().
        self._discovery_key_locks: dict[tuple[str, str, str], threading.Lock] = {}

    @property
    def queue(self) -> RenderQueue:
        """The live render queue.

        Public because the readiness monitor evaluates saturation from THIS
        queue's monotonic marks; a second queue would report one nothing
        runs on.
        """
        return self._queue

    def serve(self, request: ScanRequest) -> ScanResponse:
        site = self._resolve_site(request.site)
        source = self._resolve_source(request.source)
        renderer = self._resolve_renderer(request.fmt)
        product = request.product or source.default_product
        self._reject_unsupported_options(renderer, request.supplied_png_params)
        self._reject_unsupported_min_dbz(renderer, request.min_dbz)
        opts = _apply_view(site, request.opts)

        ref = self._discover(source, site, product)
        if ref is None:
            raise ServiceError("no_recent_scan", f"no recent {source.name} scan for {site.code}")

        # dataclasses.replace, not a renderer signature change: the floor is
        # configuration that happens to be overridable per request, and
        # Config is already what a renderer reads it from.
        cfg = (
            self._config
            if request.min_dbz is None
            else replace(self._config, geojson_min_dbz=request.min_dbz)
        )

        key = _cache_key(ref, request.fmt, opts, cfg.geojson_min_dbz)
        cached = self._cache.get(key)
        if cached is not None:
            payload, metadata = cached
            return ScanResponse(
                payload=payload,
                # Recompute age so a cached response reports current freshness,
                # not the freshness at the time of the original render.
                metadata=_with_age(metadata, self._data_age(ref)),
                media_type=renderer.media_type,
                cache_hit=True,
            )

        def work() -> tuple[bytes, list[float] | None, DecodedScan]:
            raw = source.download(ref)
            scan = source.decode(raw, ref)
            # Between decode and render, so every format sees the same gates
            # and `bbox` keeps describing one data extent per scan.
            clip_to_range(scan, cfg.range_limit_km)
            result = renderer.render(scan, opts, cfg)
            return result.payload, result.bbox, scan

        payload, bbox, scan = self._queue.submit(work)

        if len(payload) > self._config.max_payload_bytes:
            # Reject rather than truncate, and never cache it.
            raise ServiceError("internal", "rendered payload exceeds the configured limit")

        metadata = Metadata.from_scan(
            scan,
            fmt=renderer.name,
            bbox=bbox,
            data_age_seconds=self._data_age(ref),
            service_version=VERSION,
        )
        self._cache.set(key, payload, metadata)
        return ScanResponse(
            payload=payload,
            metadata=metadata,
            media_type=renderer.media_type,
            cache_hit=False,
        )

    def _resolve_site(self, value: str) -> Site:
        site = resolve(value)
        if site is None:
            raise ServiceError("unknown_site", "unknown radar site")
        return site

    def _resolve_source(self, name: str) -> Source:
        if name not in SOURCE_NAMES:
            raise ServiceError("unsupported", f"source must be one of {list(SOURCE_NAMES)}")
        source = self._sources.get(name)
        if source is None:
            raise ServiceError("unsupported", f"source {name!r} is not configured")
        return source

    def _resolve_renderer(self, name: str) -> Renderer:
        renderer = self._renderers.get(name)
        if renderer is None:
            raise ServiceError("unsupported", f"format must be one of {list(RENDERER_NAMES)}")
        return renderer

    @staticmethod
    def _reject_unsupported_min_dbz(renderer: Renderer, min_dbz: float | None) -> None:
        """The mirror of _reject_unsupported_options, for the other direction."""
        if min_dbz is None or renderer.accepts_min_dbz:
            return
        raise ServiceError(
            "unsupported",
            f"['min_dbz'] is not supported for format {renderer.name!r}",
        )

    @staticmethod
    def _reject_unsupported_options(renderer: Renderer, supplied: frozenset[str]) -> None:
        """Fail loud rather than silently ignoring a caller's options."""
        if renderer.accepts_view_options or not supplied:
            return
        raise ServiceError(
            "unsupported",
            f"{sorted(supplied)} are not supported for format {renderer.name!r}",
        )

    def _discover(self, source: Source, site: Site, product: str) -> ScanRef | None:
        """TTL-cached discovery, single-flight per key.

        Without the per-key lock, N concurrent TTL-misses for the same key
        each run a full discovery fan-out -- for Level II, a 1000-call
        list_objects_v2 sweep, per miss. The lock does not bound how MANY
        keys discover concurrently (that bound belongs to the render queue,
        one layer down); it only coalesces duplicate work for one key.
        """
        ttl = self._config.discovery_ttl_seconds

        # Validate the product BEFORE anything is keyed on it. `product`
        # arrives from the query string with only a length bound, so a
        # per-key lock created ahead of validation lets any caller grow
        # _discovery_key_locks without limit -- one retained Lock per
        # distinct rejected string, at a point before queue admission so
        # nothing rate-limits it. Both sources reject an unknown product
        # at the top of latest(), before any S3 call, so delegating here
        # costs nothing and keeps the source's own message.
        if product not in source.products:
            return source.latest(site, product)

        key = (source.name, site.code, product)

        with self._discovery_lock:
            hit = self._discovery.get(key)
            if ttl > 0 and hit is not None and self._monotonic() - hit.at < ttl:
                return hit.ref
            key_lock = self._discovery_key_locks.setdefault(key, threading.Lock())

        with key_lock:
            # Re-check: a caller that waited on key_lock may find the
            # winner already populated the entry.
            with self._discovery_lock:
                hit = self._discovery.get(key)
                if ttl > 0 and hit is not None and self._monotonic() - hit.at < ttl:
                    return hit.ref

            ref = source.latest(site, product)

            if ttl > 0:
                with self._discovery_lock:
                    self._discovery[key] = _Discovered(ref=ref, at=self._monotonic())
            return ref

    def _data_age(self, ref: ScanRef) -> float:
        """Seconds since the scan was uploaded, clamped at zero.

        Clamping absorbs sub-second NTP skew between the local clock and S3's:
        a negative age would be honest but useless.
        """
        return max(0.0, (self._clock() - ref.uploaded_at).total_seconds())


def _apply_view(site: Site, opts: RenderOptions) -> RenderOptions:
    """Resolve a named view preset into concrete center and range.

    Done here rather than in the HTTP layer so the cache key folds in the
    RESOLVED values: two requests that land on the same view must share a
    cache entry, and a preset that changes must not silently reuse one.
    """
    if opts.view is None:
        return opts
    from dataclasses import replace

    from radar_service.renderers.views import resolve as resolve_view

    preset = resolve_view(site.code, opts.view)
    if preset is None:
        # An unknown site/view combination is not an error -- it resolves to
        # the radar-centered default, which is what DRAS does today.
        return replace(opts, view=None)
    return replace(
        opts,
        center_lat=preset.center_lat,
        center_lon=preset.center_lon,
        range_km=preset.range_km,
        view=None,
    )


def _cache_key(ref: ScanRef, fmt: str, opts: RenderOptions, min_dbz: float) -> str:
    """Identity of one rendered payload.

    `encoding` is deliberately absent: it is a transport concern applied on
    the way out, so raw and base64 requests share one cached payload.

    `min_dbz` IS present: it changes which gates are contoured, so two floors
    are two different payloads. Leaving it out would serve the first caller's
    bytes to the second under their own floor -- silently, since the cache
    has no TTL.
    """
    center = (
        "-" if opts.center_lat is None else f"{opts.center_lat:.3f}",
        "-" if opts.center_lon is None else f"{opts.center_lon:.3f}",
    )
    return "|".join(
        [
            ref.source,
            ref.site.code,
            ref.product,
            # requested_product is in the key too: on the l3 N0B->N0Q fallback
            # path a direct N0Q request and an N0B-served-as-N0Q request
            # produce identical bytes but different metadata, and a shared
            # entry would report the other caller's requested_product.
            ref.requested_product,
            fmt,
            ref.identity,
            # Volume PROGRESS, not just volume identity. A Level II
            # identity is the volume-start stamp alone, but within that one
            # identity the chunk set grows for 4-6 minutes and `complete`
            # flips False->True. Without this, a caller arriving early
            # renders 3 of 17 chunks and every later caller in the cycle is
            # served that partial image -- with a `complete: false` that is
            # no longer true -- because PayloadCache has no TTL, only LRU.
            # level2.py justifies serving in-progress volumes on the premise
            # that a partial render expires with the cache; this is what
            # makes that premise true. Level III locators are always one
            # key, so this is a constant there and costs nothing.
            f"n{len(ref.locator)}",
            f"{opts.width}x{opts.height}",
            f"r{opts.range_km:.1f}",
            f"c{center[0]},{center[1]}",
            f"m{min_dbz:.1f}",
        ]
    )


def _with_age(metadata: Metadata, age: float) -> Metadata:
    return replace(metadata, data_age_seconds=age)


def build_service(config: Config) -> RadarService:
    """Wire a service from configuration."""
    from radar_service.sources import build_sources

    return RadarService(
        config=config,
        sources=build_sources(config),
        cache=PayloadCache(max_bytes=config.cache_max_bytes, max_entries=config.cache_max_entries),
        queue=RenderQueue(
            workers=config.render_workers,
            depth=config.render_queue_depth,
            timeout=config.render_queue_timeout,
        ),
    )


__all__ = [
    "DEFAULT_RENDERER",
    "DEFAULT_SOURCE",
    "RadarService",
    "ScanRequest",
    "ScanResponse",
    "build_service",
]
