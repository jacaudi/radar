"""HTTP surface: the v1 wire contract.

Raw is the default encoding -- the payload is returned under its own media
type with metadata in a header -- because it drops base64's 33% inflation on
every PNG and lets a proxying caller stream a multi-megabyte GeoJSON body
straight through without re-wrapping it. base64 is available for callers that
want one JSON shape.
"""

from __future__ import annotations

import base64
import logging
import time
from typing import Protocol

from fastapi import FastAPI, Query, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse, Response
from starlette.exceptions import HTTPException as StarletteHTTPException

from radar_service.config import MAX_ENCODABLE_DBZ, MIN_ENCODABLE_DBZ, Config
from radar_service.errors import STATUS_FOR_CODE, ServiceError
from radar_service.metrics import shared_metrics
from radar_service.model import (
    DEFAULT_HEIGHT,
    DEFAULT_RANGE_KM,
    DEFAULT_RANGE_MAX_KM,
    DEFAULT_RANGE_MIN_KM,
    DEFAULT_WIDTH,
    RenderOptions,
)
from radar_service.renderers import DEFAULT_RENDERER, RENDERER_NAMES
from radar_service.service import ScanRequest, ScanResponse, build_service
from radar_service.sources import DEFAULT_SOURCE, SOURCE_NAMES
from radar_service.version import VERSION

_LOG = logging.getLogger("radar.app")

# Query parameters that only mean something for the PNG renderer. Presence in
# the raw query string -- not value -- is what makes them "supplied".
_PNG_ONLY_PARAMS = frozenset({"width", "height", "range_km", "center_lat", "center_lon", "view"})

# Seconds. Small because a saturated queue drains in seconds, and the Go
# client honours integer Retry-After only.
_RETRY_AFTER_QUEUE_FULL = "2"


class _Servable(Protocol):
    def serve(self, request: ScanRequest) -> ScanResponse: ...


def build_app(config: Config | None = None, service: _Servable | None = None) -> FastAPI:
    cfg = config if config is not None else Config.from_env()
    svc: _Servable = service if service is not None else build_service(cfg)

    # openapi_url=None as well as docs_url/redoc_url: disabling the two doc
    # UIs leaves /openapi.json serving the full schema, which is a third
    # public endpoint the contract never declared. Once a caller generates
    # a client from it, it is part of the surface.
    app = FastAPI(
        title="radar",
        version=VERSION,
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
    )
    app.state.config = cfg
    app.state.service = svc
    app.state.started_at = time.monotonic()

    @app.exception_handler(RequestValidationError)
    async def _validation_handler(_r: Request, exc: RequestValidationError) -> Response:
        """FastAPI's 422 body is not our envelope; make it one.

        Every error this service emits is {"error": <code>, "detail": <text>}
        with a code from the closed set. A framework-shaped 422 would be a
        second error contract callers have to handle.
        """
        first = exc.errors()[0] if exc.errors() else {}
        field = ".".join(str(p) for p in first.get("loc", ())[1:]) or "request"
        return _error(
            ServiceError("unsupported", f"invalid {field}: {first.get('msg', 'bad value')}")
        )

    @app.exception_handler(StarletteHTTPException)
    async def _http_handler(_r: Request, exc: StarletteHTTPException) -> Response:
        # A 404 from the router is an unknown ROUTE, not an unknown site;
        # unknown_site is raised by the service layer and never reaches here.
        #
        # DELIBERATE EXCEPTION TO THE SIX-CODE TABLE, documented because it
        # is otherwise a contradiction: exc.status_code is passed through
        # verbatim, so an unknown path answers 404 and a wrong method 405,
        # while STATUS_FOR_CODE["unsupported"] is 400. These are TRANSPORT
        # statuses from the router, not service errors -- coercing a
        # router 404 to 400 would be worse HTTP, and a generated client
        # should read the envelope's `error` field, which is always one of
        # the six. The six-code table governs what the SERVICE raises.
        code = "unsupported" if exc.status_code < 500 else "internal"
        return JSONResponse(
            status_code=exc.status_code,
            content={"error": code, "detail": str(exc.detail)},
        )

    @app.exception_handler(Exception)
    async def _unhandled_handler(_r: Request, exc: Exception) -> Response:
        """The route's try covers service.serve(); this covers everything else.

        to_header(), to_dict(), b64encode and any handler or middleware
        fault all sit OUTSIDE that try. Without this, Starlette's
        ServerErrorMiddleware answers them with a plain-text
        "Internal Server Error" -- a second error contract, on the one
        layer that cannot be changed once a caller depends on it.
        """
        _LOG.exception("unhandled error outside the request handler")
        return _error(ServiceError("internal", "internal error"))

    @app.get("/health")
    async def health() -> dict[str, object]:
        """Liveness only. Touches no dependency and performs no I/O."""
        return {
            "status": "ok",
            "version": VERSION,
            "uptime_seconds": round(time.monotonic() - app.state.started_at, 3),
        }

    # None until main.run() starts the monitor. A service still importing
    # pyart is genuinely not ready, and saying so beats a 500.
    app.state.readiness = None

    @app.get("/ready")
    async def ready() -> Response:
        """Readiness, with every upstream dependency enumerated.

        Distinct from /health in kind, not degree: /health is liveness and
        touches nothing; this reports whether the replica should receive
        traffic, which includes shedding under sustained queue saturation.
        Never wire a container healthcheck or a restart policy to it.
        """
        monitor = app.state.readiness
        if monitor is None:
            document: dict[str, object] = {
                "status": "not_ready",
                "version": VERSION,
                "checks": [],
            }
        else:
            document = monitor.snapshot().to_dict(VERSION)

        return JSONResponse(
            status_code=200 if document["status"] == "ready" else 503,
            content=document,
            # A cached readiness answer is worse than none: a probe would act
            # on a verdict the service has already contradicted.
            headers={"Cache-Control": "no-store"},
        )

    _provider, render_metrics, instruments = shared_metrics()
    app.state.metrics = instruments

    # §7.6 mechanism 5 wants the probe routes exempt from any middleware on
    # the render path. Registration order does NOT achieve that: Starlette's
    # build_middleware_stack wraps the whole router, so middleware added later
    # will wrap /health, /ready and /metrics too. There is no middleware today.
    # Whoever adds the first one must implement the exemption explicitly --
    # a path check inside the middleware, or a separate sub-app for the probes.
    @app.get("/metrics")
    async def metrics() -> Response:
        """Prometheus text exposition. Requires nothing external."""
        return Response(
            content=render_metrics(),
            media_type="text/plain; version=0.0.4; charset=utf-8",
            headers={"Cache-Control": "no-store"},
        )

    # NOT `async def`. RadarService.serve() is fully synchronous: it performs
    # S3 discovery and then blocks on the render queue for seconds. On the
    # event loop that would stall every other request, including /health and
    # including the cache hits and queue_full rejections that are supposed to
    # stay fast under load. Starlette runs a sync handler in a threadpool.
    @app.get("/v1/scan/{site}")
    def scan(
        request: Request,
        site: str,
        source: str = Query(DEFAULT_SOURCE),
        product: str | None = Query(None, max_length=32),
        format: str = Query(DEFAULT_RENDERER),  # shadows a builtin; it is the wire name
        encoding: str = Query("raw"),
        width: int = Query(DEFAULT_WIDTH, ge=200, le=4000),
        height: int = Query(DEFAULT_HEIGHT, ge=200, le=4000),
        range_km: float = Query(DEFAULT_RANGE_KM, ge=DEFAULT_RANGE_MIN_KM, le=DEFAULT_RANGE_MAX_KM),
        center_lat: float | None = Query(None, ge=-90.0, le=90.0),
        center_lon: float | None = Query(None, ge=-180.0, le=180.0),
        view: str | None = Query(None, max_length=32),
        # Bounds come from config.py, where GEOJSON_MIN_DBZ is validated
        # against the same numbers -- the env knob and the query parameter
        # must not disagree about what a radar can encode. Default None
        # means "not supplied"; the service supplies its own default, so a
        # cached payload is never keyed on a floor nobody asked for.
        min_dbz: float | None = Query(None, ge=MIN_ENCODABLE_DBZ, le=MAX_ENCODABLE_DBZ),
    ) -> Response:
        if encoding not in ("raw", "base64"):
            return _error(ServiceError("unsupported", "encoding must be raw or base64"))
        if source not in SOURCE_NAMES:
            return _error(
                ServiceError("unsupported", f"source must be one of {list(SOURCE_NAMES)}")
            )
        if format not in RENDERER_NAMES:
            return _error(
                ServiceError("unsupported", f"format must be one of {list(RENDERER_NAMES)}")
            )

        # Distinguish "not supplied" from "supplied at the default value".
        # FastAPI fills every unsupplied Query with its default, so comparing
        # the built RenderOptions against RenderOptions() would silently accept
        # ?format=geojson&width=1000 -- exactly the silent ignoring the design
        # forbids. The raw query string is the only place the difference exists.
        supplied = set(request.query_params.keys()) & _PNG_ONLY_PARAMS

        scan_request = ScanRequest(
            site=site,
            source=source,
            product=product,
            fmt=format,
            opts=RenderOptions(
                width=width,
                height=height,
                range_km=range_km,
                center_lat=center_lat,
                center_lon=center_lon,
                view=view,
            ),
            supplied_png_params=frozenset(supplied),
            min_dbz=min_dbz,
        )

        started = time.monotonic()
        instruments = request.app.state.metrics
        try:
            result = request.app.state.service.serve(scan_request)
        except ServiceError as exc:
            # The error CODE is the outcome label. There is no separate S3
            # counter: the handler cannot tell an S3 listing or download
            # failure (which raises "internal") from an oversized payload
            # (also "internal"), and "no_recent_scan" is not a failure of S3
            # at all -- discovery succeeded and the radar was quiet.
            # requests_total{source="l2",outcome="internal"} is the honest
            # S3-failure signal.
            instruments.requests_total.add(
                1, {"source": source, "format": format, "outcome": exc.code}
            )
            return _error(exc)
        except Exception:
            # Never leak the underlying message: it can carry bucket names
            # and keys. Log it server-side instead.
            _LOG.exception("unhandled error serving %s", site)
            instruments.requests_total.add(
                1, {"source": source, "format": format, "outcome": "internal"}
            )
            return _error(ServiceError("internal", "internal error"))

        instruments.requests_total.add(1, {"source": source, "format": format, "outcome": "ok"})
        instruments.render_duration.record(
            time.monotonic() - started, {"source": source, "format": format}
        )

        header = result.metadata.to_header()
        if encoding == "base64":
            return JSONResponse(
                status_code=200,
                content={
                    "data": base64.b64encode(result.payload).decode("ascii"),
                    "metadata": result.metadata.to_dict(),
                },
                headers={"X-Radar-Metadata": header},
            )
        return Response(
            content=result.payload,
            media_type=result.media_type,
            headers={"X-Radar-Metadata": header},
        )

    return app


def _error(exc: ServiceError) -> JSONResponse:
    headers: dict[str, str] = {}
    if exc.code == "queue_full":
        headers["Retry-After"] = _RETRY_AFTER_QUEUE_FULL
    return JSONResponse(
        status_code=STATUS_FOR_CODE[exc.code],
        content={"error": exc.code, "detail": exc.detail},
        headers=headers,
    )


__all__ = ["build_app"]
