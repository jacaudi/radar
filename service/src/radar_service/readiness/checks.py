"""The individual readiness checks.

Every one exists because of a failure that has actually happened: an image
that builds and starts green, then fails every request. A check that cannot
distinguish "working" from "present" is not worth running, so each one
exercises the dependency rather than asserting its existence.
"""

from __future__ import annotations

import os
import tempfile
import time
from collections.abc import Callable
from datetime import UTC, datetime
from typing import TYPE_CHECKING, Any

from radar_service.fixtures import l2_fixture_path, smoke_fixture_path
from radar_service.readiness.model import CheckKind, CheckResult, CheckStatus

if TYPE_CHECKING:
    from radar_service.config import Config

# The Natural Earth layers the renderer needs and the Dockerfile warms. This
# is the ONE definition: service/scripts/cartopy_cache.py imports it. Adding a
# layer to basemap.py means adding it here, which warms it at build time AND
# checks it at startup -- the two cannot drift.
# NB: the name is inherited verbatim from scripts/cartopy_cache.py and is not
# strictly accurate -- only COASTLINE is physical. STATES is
# cultural/admin_1_states_provinces_lakes and BORDERS is
# cultural/admin_0_boundary_lines_land. Kept so the two files read alike, and
# harmless because the check reads `.category` off each feature object rather
# than assuming it.
PHYSICAL_50M = ("STATES", "COASTLINE", "BORDERS")
# 10m because 50m drops every inland lake smaller than a Great Lake.
PHYSICAL_10M = ("LAND", "LAKES")
POPULATED_PLACES_RES = "10m"
# Loaded directly via shapereader, as (category, name).
RAW_10M = (
    ("cultural", "admin_2_counties_lakes"),  # basemap.add_counties
    ("cultural", "roads"),  # basemap.add_roads
    ("physical", "lakes_north_america"),  # basemap.add_inland_lakes
)


def timed(name: str, kind: CheckKind, required: bool, fn: Callable[[], str]) -> CheckResult:
    """Run one check, measure it, and never let it raise.

    A probe handler that can be taken down by its own diagnostics is worse
    than no probe: Kubernetes would see a 500 and could not tell a failed
    dependency from a broken checker.
    """
    started = time.monotonic()
    try:
        detail = fn()
        status: CheckStatus = "pass"
    except Exception as exc:
        detail = f"{type(exc).__name__}: {exc}"
        status = "fail"
    return CheckResult(
        name=name,
        kind=kind,
        required=required,
        status=status,
        detail=detail,
        latency_ms=round((time.monotonic() - started) * 1000, 3),
        checked_at=datetime.now(UTC),
    )


def check_sites_table() -> CheckResult:
    """A truncated table silently rejects valid sites as unknown_site."""

    def run() -> str:
        from radar_service.sites import all_sites

        sites = all_sites()
        if not sites:
            raise RuntimeError("sites.json parsed to an empty table")
        return f"{len(sites)} sites loaded"

    return timed("sites_table", "static", True, run)


def check_pyart_import() -> CheckResult:
    """Py-ART, cartopy and matplotlib actually imported, with Agg active."""

    def run() -> str:
        import matplotlib
        import pyart  # type: ignore[import-untyped]

        backend = matplotlib.get_backend()
        if backend.lower() != "agg":
            raise RuntimeError(f"matplotlib backend is {backend!r}, expected Agg")
        return f"pyart {pyart.__version__}, matplotlib {matplotlib.__version__} {backend}"

    return timed("pyart_import", "static", True, run)


def check_mpl_configdir() -> CheckResult:
    """MPLCONFIGDIR must be writable.

    Reads the ENVIRONMENT VARIABLE, not the literal path §7.2 names: the image
    moved it to /opt/share/matplotlib (mode 1777) and the spec predates that.
    matplotlib discards a cache directory it cannot write and silently
    rebuilds its font list on every start.
    """

    def run() -> str:
        path = os.environ.get("MPLCONFIGDIR")
        if not path:
            raise RuntimeError("MPLCONFIGDIR is unset")
        if not os.path.isdir(path):
            raise RuntimeError(f"{path} is not a directory")
        # Actually write. os.access answers a permission question the kernel
        # may still refuse (read-only mount, full filesystem, SELinux).
        with tempfile.NamedTemporaryFile(dir=path, prefix=".readyprobe"):
            pass
        return f"{path} writable"

    return timed("mpl_configdir", "static", True, run)


def _cached_shapefile(category: str, name: str, resolution: str) -> str:
    """Resolve one Natural Earth shapefile WITHOUT downloading it.

    `shapereader.natural_earth`, and `NaturalEarthFeature.geometries` through
    it, fall through to `Downloader.acquire_resource` when a layer is missing
    (`cartopy/io/__init__.py`, `Downloader.path`). Asking for a layer the
    normal way therefore turns a cold cache into a ~100 MB fetch -- at
    startup, inside a readiness check, and inside a unit suite that never
    touches the network. Worse, it makes the check report `pass` on exactly
    the cache miss it exists to catch.
    """
    import cartopy  # type: ignore[import-untyped]
    from cartopy.io import Downloader  # type: ignore[import-untyped]

    downloader = Downloader.from_config(("shapefiles", "natural_earth", resolution, category, name))
    spec = {
        "config": cartopy.config,
        "category": category,
        "name": name,
        "resolution": resolution,
    }
    for candidate in (downloader.pre_downloaded_path(spec), downloader.target_path(spec)):
        if candidate is not None and candidate.exists():
            return str(candidate)
    raise RuntimeError(f"{category}/{name} {resolution} is not in the warmed cache")


def check_cartopy_cache() -> CheckResult:
    """Every warmed Natural Earth layer, readable under the runtime uid.

    All of them, not just the 50m physical three: DRAS #107/#108 were a
    uid-coupled cache path, and a check covering a third of the layers passes
    while add_counties and add_roads still fail for that exact reason.

    Every layer is resolved from the cache only, via `_cached_shapefile`.
    """

    def run() -> str:
        import cartopy.feature as cf  # type: ignore[import-untyped]
        import cartopy.io.shapereader as shp  # type: ignore[import-untyped]

        # (category, name, resolution) for every warmed layer. The cfeature
        # constants carry the shapefile identity the cache is keyed on, so
        # one loop covers both the feature layers and the raw ones.
        layers: list[tuple[str, str, str]] = []
        for attr in PHYSICAL_50M:
            feature = getattr(cf, attr)
            layers.append((feature.category, feature.name, "50m"))
        for attr in PHYSICAL_10M:
            feature = getattr(cf, attr)
            layers.append((feature.category, feature.name, "10m"))
        layers.append(("cultural", "populated_places", POPULATED_PLACES_RES))
        layers.extend((category, name, "10m") for category, name in RAW_10M)

        for category, name, resolution in layers:
            path = _cached_shapefile(category, name, resolution)
            if len(shp.Reader(path)) == 0:
                raise RuntimeError(f"{name} {resolution} resolved to zero records")
        return f"{len(layers)} Natural Earth layers readable"

    return timed("cartopy_cache", "static", True, run)


def check_smoke_render(config: Config) -> CheckResult:
    """Render both formats from a committed fixture, once, at startup.

    kind="startup": evaluated once and latched by the monitor, never re-run.
    It costs seconds, and nothing it exercises can change without a restart.

    Both formats, not one: they share a decode path but nothing else, and the
    linker failure this exists to catch lives in the PNG path only.

    clip_to_range is applied exactly as service.py applies it between decode
    and render, so the check exercises the production path rather than a
    shorter one.
    """

    def run() -> str:
        import datetime as dt

        from radar_service.model import RenderOptions, ScanRef
        from radar_service.rangeclip import clip_to_range
        from radar_service.renderers import get_renderer
        from radar_service.sites import resolve
        from radar_service.sources.level3 import Level3Source

        site = resolve("TLX")
        if site is None:
            raise RuntimeError("TLX missing from the site table")
        when = dt.datetime.now(dt.UTC)
        ref = ScanRef(
            source="l3",
            site=site,
            product="N0B",
            requested_product="N0B",
            identity="smoke",
            scan_time=when,
            uploaded_at=when,
            complete=True,
            locator=("smoke",),
        )
        raw = smoke_fixture_path().read_bytes()
        # client=object(): decode performs no I/O, and constructing a real
        # boto3 client here would make a startup check reach the network.
        scan = Level3Source(
            bucket=config.s3_bucket_l3, region=config.aws_region, client=object()
        ).decode(raw, ref)
        clip_to_range(scan, config.range_limit_km)

        sizes = {}
        for fmt in ("png", "geojson"):
            payload = get_renderer(fmt).render(scan, RenderOptions(), config).payload
            if not payload:
                raise RuntimeError(f"{fmt} renderer returned an empty payload")
            sizes[fmt] = len(payload)
        return (
            f"png+geojson rendered from fixture ({sizes['png']}B png, {sizes['geojson']}B geojson)"
        )

    return timed("smoke_render", "startup", True, run)


def check_bucket(
    name: str, bucket: str, region: str, required: bool, client: Any | None = None
) -> CheckResult:
    """An anonymous list against one bucket, MaxKeys=1.

    Separate checks per bucket because the two fail independently and each
    gates a different source (§7.3). The detail names the bucket and the
    error: "s3 unavailable" is not actionable at 3am.
    """

    def run() -> str:
        import boto3  # type: ignore[import-untyped]
        from botocore import UNSIGNED  # type: ignore[import-untyped]
        from botocore.config import Config as BotocoreConfig  # type: ignore[import-untyped]

        s3 = client
        if s3 is None:
            # The socket phases are bounded at 2.5s each (connect, read), one
            # attempt. But DNS resolution (socket.getaddrinfo) runs BEFORE
            # settimeout applies and is bounded only by the OS resolver, not
            # by botocore -- so a hung resolver can make a refresh pass take
            # considerably longer than the 5s the socket timeouts suggest.
            # This runs on the refresher, never on a probe, but an unbounded
            # connect would wedge the refresher and stale every result.
            s3 = boto3.client(
                "s3",
                region_name=region,
                config=BotocoreConfig(
                    signature_version=UNSIGNED,
                    connect_timeout=2.5,
                    read_timeout=2.5,
                    # total_max_attempts, NOT max_attempts: botocore counts
                    # max_attempts as retries AFTER the initial request and
                    # normalises it to total_max_attempts = value + 1
                    # (botocore/args.py, _compute_retry_max_attempts). So
                    # max_attempts=1 is two attempts and a 10s worst case,
                    # double §7.2's 5-second budget. One attempt, 5s worst
                    # case: connect 2.5 + read 2.5.
                    retries={"total_max_attempts": 1},
                ),
            )
        try:
            s3.list_objects_v2(Bucket=bucket, MaxKeys=1)
        except Exception as exc:
            # The wrapper looks redundant -- timed() already turns any
            # exception into a failed CheckResult -- but it is not: botocore
            # does NOT put the bucket name in its message. Verified against
            # moto: a missing bucket yields "NoSuchBucket: An error occurred
            # (NoSuchBucket) when calling the ListObjectsV2 operation: The
            # specified bucket does not exist", with no bucket anywhere in
            # it. §7.2 requires the detail to name the bucket, and the two
            # buckets fail independently, so without this the document cannot
            # say WHICH one is down. The inner type name is kept because
            # NoSuchBucket vs EndpointConnectionError is the actionable part.
            raise RuntimeError(f"list {bucket}: {type(exc).__name__}: {exc}") from exc
        return f"list {bucket} ok"

    return timed(name, "network", required, run)


def check_smoke_decode_l2(config: Config) -> CheckResult:
    """Decode a Level II volume from a committed fixture, once, at startup.

    kind="startup": evaluated once and latched, never re-run.

    smoke_render decodes Level III through nexrad_level3.py, a different
    reader, so pyart.io.read_nexrad_archive runs nowhere else at startup:
    the Message-31 parser, the per-chunk bz2 decompression, sweep selection
    and VCP extraction are all uncovered without this. A break in any of
    them passes every other check and surfaces on the first source=l2
    request.

    What this does NOT cover, despite the obvious guess: the compiled
    nexrad_interpolate extension. `import pyart` already dlopens it, so
    check_pyart_import covers its import, and _fast_interpolate_scan_* is
    only CALLED for a volume whose scans have mixed gate spacing
    (nexrad_archive._find_scans_to_interp). This one-sweep fixture never
    reaches it -- measured, not assumed. Making it fire would need a
    mixed-spacing fixture, and pyart warns when it interpolates, which
    Global Constraint 5 would then need a scoped filterwarnings entry for.

    DECODE only, deliberately. The render path is already exercised by
    smoke_render in both formats, and a Level II render costs 10-16s natively
    and ~40s under emulation -- tens of seconds of bootstrap for coverage that
    already exists. Decoding this fixture takes 34-60ms.
    """

    def run() -> str:
        import datetime as dt

        from radar_service.model import ScanRef
        from radar_service.sites import resolve
        from radar_service.sources.level2 import Level2Source

        site = resolve("TLX")
        if site is None:
            raise RuntimeError("TLX missing from the site table")
        # The fixture's real volume start, not now(): scan_time is what
        # _sweep_time falls back to if the volume header ever fails to parse,
        # and a check that then reported "now" would be reporting a lie.
        when = dt.datetime(2026, 9, 22, 3, 7, 13, tzinfo=dt.UTC)
        ref = ScanRef(
            source="l2",
            site=site,
            product="base_reflectivity",
            requested_product="base_reflectivity",
            identity="smoke",
            scan_time=when,
            uploaded_at=when,
            # No -E chunk in a two-chunk set; the service serves in-progress
            # volumes and marks them incomplete, so this is the honest flag.
            complete=False,
            locator=("smoke",),
        )
        raw = l2_fixture_path().read_bytes()
        # client=object(): decode performs no I/O, and constructing a real
        # boto3 client here would make a startup check reach the network.
        scan = Level2Source(
            bucket=config.s3_bucket_l2, region=config.aws_region, client=object()
        ).decode(raw, ref)
        # Rays, not sweeps: decode returns extract_sweeps([sweep]), so the
        # sweep count is 1 by construction and reporting it would report a
        # constant. Rays is the number that would be 0 if the decode had
        # produced nothing. No zero-sweep guard here either -- select_sweep
        # already raises "volume has no sweeps" upstream, and this repo does
        # not write unreachable branches (see select_sweep's own comment).
        rays = int(scan.radar.nrays)
        if rays < 1:
            raise RuntimeError("level II fixture decoded to zero rays")
        return f"level II decoded: {rays} rays from {len(raw) // 1024} KiB"

    # required tracks READY_REQUIRE_SOURCES exactly as check_bucket's s3_l2
    # does (§7.3): a Level III-only deployment must not be held out of
    # rotation by a Level II path it never uses. It still runs and is still
    # reported either way.
    return timed("smoke_decode_l2", "startup", "l2" in config.ready_require_sources, run)


# Document order, matching §7.2's example body. Each entry carries the NAME
# of the result it produces: the refresher retries a failed static check by
# that name, and deriving it from `fn.__name__` breaks the moment a check is
# wrapped or substituted.
STATIC_CHECKS: tuple[tuple[str, Callable[[], CheckResult]], ...] = (
    ("sites_table", check_sites_table),
    ("pyart_import", check_pyart_import),
    ("mpl_configdir", check_mpl_configdir),
    ("cartopy_cache", check_cartopy_cache),
)
