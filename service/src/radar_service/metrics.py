"""One MeterProvider, one instrument set, one reader.

§8.2: both sinks -- the Prometheus scrape endpoint and (later) an OTLP push
-- are fed by a single MeterProvider with MetricReaders attached, so
instruments are defined exactly once. The alternative, prometheus_client for
the scrape plus a separate OTLP path, would define every counter twice and
guarantee drift, since "what we measure" is shared knowledge, not shared
shape. Only the Prometheus reader is attached today; the OTLP reader is one
more argument, not a rewrite.

The exporter is Beta and has no multiprocessing support (upstream #3747),
which is why the service runs a single uvicorn worker permanently.
"""

from __future__ import annotations

import threading
from collections.abc import Callable, Iterable
from dataclasses import dataclass
from typing import Any

from opentelemetry.exporter.prometheus import PrometheusMetricReader
from opentelemetry.metrics import CallbackOptions, Counter, Histogram, Observation
from opentelemetry.sdk.metrics import MeterProvider
from opentelemetry.sdk.metrics.view import ExplicitBucketHistogramAggregation, View
from opentelemetry.sdk.resources import SERVICE_NAME, SERVICE_VERSION, Resource
from prometheus_client import CollectorRegistry, generate_latest

from radar_service.version import VERSION

_NAMESPACE = "radar"

# SECONDS, not the SDK's default millisecond-shaped boundaries. A render is
# 10-16s native and ~40s under emulation; on the defaults every one of them
# lands in a single bucket and the histogram says nothing.
_RENDER_BUCKETS = (0.5, 1.0, 2.0, 5.0, 10.0, 15.0, 20.0, 30.0, 45.0, 60.0, 90.0, 120.0)

_shared_lock = threading.Lock()
# Unquoted forward reference: `from __future__ import annotations` makes every
# annotation lazy, and RUF/UP037 flags the quotes as redundant.
_shared: tuple[MeterProvider, Callable[[], bytes], Instruments] | None = None


@dataclass(frozen=True)
class Instruments:
    """The instrument set, defined once and recorded on by the request path.

    There is deliberately no `s3_errors_total`. DRAS exported
    `renderer_s3_errors_total`, but the request path cannot tell an S3
    failure from any other: `sources/level2.py:182,198` and
    `sources/level3.py:121,130` raise `internal` for a failed listing or
    download, and so do `service.py:153` (payload too large) and
    `level2.py:155` (unparseable timestamp). `no_recent_scan` is not an S3
    failure at all -- discovery SUCCEEDED and the radar was quiet. A counter
    fired on those would page on quiet weather and stay silent through a
    bucket outage. `requests_total{source,outcome}` carries the same
    knowledge honestly: `outcome="internal"` by source is the S3-failure
    signal, and the same counter distinguishes it from `queue_full`,
    `decode_failed` and the rest. §8.2 already records that the radar_*
    rename breaks every DRAS dashboard, so nothing is preserved by keeping a
    name whose meaning would not survive the move.
    """

    requests_total: Counter
    render_duration: Histogram


def build_meter_provider() -> tuple[MeterProvider, Callable[[], bytes]]:
    """A FRESH provider with the Prometheus reader attached, and its renderer.

    An EXPLICIT CollectorRegistry, never prometheus_client's global REGISTRY:
    the global one carries PROCESS_COLLECTOR, PLATFORM_COLLECTOR and
    GC_COLLECTOR, which DRAS deliberately excludes and which would surface
    here as python_info and python_gc_objects_collected_total.

    Tests call this for isolation; the process uses shared_metrics().
    """
    registry = CollectorRegistry()
    reader = PrometheusMetricReader(registry=registry)
    provider = MeterProvider(
        metric_readers=[reader],
        resource=Resource.create({SERVICE_NAME: "radar", SERVICE_VERSION: VERSION}),
        views=[
            View(
                instrument_name=f"{_NAMESPACE}_render_duration",
                aggregation=ExplicitBucketHistogramAggregation(_RENDER_BUCKETS),
            )
        ],
    )
    return provider, lambda: generate_latest(registry)


def build_instruments(provider: MeterProvider) -> Instruments:
    """Every synchronous instrument, created once.

    The exported names are generated from real output into the deployment
    docs, not asserted here: §8.2 says to treat every radar_* name in the
    design as intent, not contract, because the exporter mangles names.
    """
    meter = provider.get_meter(_NAMESPACE)
    return Instruments(
        requests_total=meter.create_counter(
            f"{_NAMESPACE}_requests",
            description="Scan requests served, by source, format and outcome",
        ),
        render_duration=meter.create_histogram(
            f"{_NAMESPACE}_render_duration",
            unit="s",
            description="Wall-clock time spent serving one scan request",
        ),
    )


def shared_metrics() -> tuple[MeterProvider, Callable[[], bytes], Instruments]:
    """The process-wide provider. §8.2 says A single MeterProvider.

    build_app() may be called many times in a test session; each provider
    registers an atexit shutdown hook that keeps it alive to interpreter
    exit, so building one per app both contradicts §8.2 and accumulates.
    """
    global _shared
    with _shared_lock:
        if _shared is None:
            provider, render = build_meter_provider()
            _shared = (provider, render, build_instruments(provider))
        return _shared


def register_observables(provider: MeterProvider, monitor: Any, queue: Any) -> None:
    """§7.4's dependency and queue gauges, read at scrape time.

    `monitor` must expose `snapshot()` and `last_pass()`; `queue` must expose
    `depth`, `capacity` and `busy`. Both are typed `Any` rather than given an
    interface: there is one implementation of each and no test double that
    needs one, so an interface here would be a boundary with nothing on the
    other side.

    Observable rather than recorded: every value here is derived from state
    that already exists -- the monitor's latched snapshot and the queue's
    counters -- so recording them from the request path would keep the same
    numbers in two places. snapshot() performs no I/O, so a scrape is cheap.

    "Every check is exported to Prometheus so failures are visible before a
    probe flips" (§7.4). The queue gauges matter most: they make saturation
    alertable well before it would ever flip a probe, which is the outcome
    readiness-based shedding is usually reached for in the first place.
    """
    meter = provider.get_meter(_NAMESPACE)

    # Two callbacks call snapshot() per scrape (_last_success reads the
    # retained map instead). snapshot() advances the /ready hysteresis latch,
    # which is safe -- the latch is a function of the queue's monotonic marks
    # and the previous verdict, so an extra evaluation only lets a transition
    # fire at the earliest instant its condition already holds -- but it is
    # why these are two calls and not six.

    def _up(_options: CallbackOptions) -> Iterable[Observation]:
        for check in monitor.snapshot().checks:
            yield Observation(
                1 if check.passing() else 0,
                {"name": check.name, "kind": check.kind},
            )

    def _duration(_options: CallbackOptions) -> Iterable[Observation]:
        for check in monitor.snapshot().checks:
            yield Observation(check.latency_ms / 1000.0, {"name": check.name})

    def _last_success(_options: CallbackOptions) -> Iterable[Observation]:
        # RETAINED across failures, read from the monitor rather than off the
        # current result. "How long has this dependency been down?" is the
        # only question this gauge answers, so dropping the series the moment
        # a check starts failing removes it exactly when it is needed --
        # §7.4's example shows it beside radar_dependency_up{s3_l2} 0.
        for name, when in monitor.last_pass().items():
            yield Observation(when.timestamp(), {"name": name})

    meter.create_observable_gauge(
        f"{_NAMESPACE}_dependency_up",
        callbacks=[_up],
        description="1 when a readiness check passes, 0 when it fails",
    )
    meter.create_observable_gauge(
        f"{_NAMESPACE}_dependency_check_duration_seconds",
        callbacks=[_duration],
        description="How long the latest evaluation of each check took",
    )
    meter.create_observable_gauge(
        f"{_NAMESPACE}_dependency_last_success_timestamp_seconds",
        callbacks=[_last_success],
        description="Unix time of each check's most recent pass",
    )
    meter.create_observable_gauge(
        f"{_NAMESPACE}_render_queue_depth",
        callbacks=[lambda _o: [Observation(queue.depth)]],
        description="Admitted render work not yet complete",
    )
    meter.create_observable_gauge(
        f"{_NAMESPACE}_render_queue_capacity",
        callbacks=[lambda _o: [Observation(queue.capacity)]],
        description="Total admitted work the queue will hold",
    )
    meter.create_observable_gauge(
        f"{_NAMESPACE}_render_workers_busy",
        callbacks=[lambda _o: [Observation(queue.busy)]],
        description="Render workers currently executing",
    )
