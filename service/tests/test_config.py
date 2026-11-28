import pytest

from radar_service.config import Config, _cpu_quota


@pytest.fixture(autouse=True)
def _clean_env(monkeypatch: pytest.MonkeyPatch) -> None:
    """Every test starts from an empty config environment.

    Without this, a developer or CI runner with AWS_REGION or LOG_LEVEL
    exported gets different results from the same code.
    """
    for key in Config.ENV_KEYS:
        monkeypatch.delenv(key, raising=False)


def test_defaults() -> None:
    cfg = Config.from_env()
    assert cfg.port == 8080
    assert cfg.log_level == "INFO"
    assert cfg.s3_bucket_l2 == "unidata-nexrad-level2-chunks"
    assert cfg.s3_bucket_l3 == "unidata-nexrad-level3"
    assert cfg.aws_region == "us-east-1"
    assert cfg.discovery_ttl_seconds == 30
    assert cfg.max_payload_bytes == 67108864
    assert cfg.cache_max_bytes == 268435456
    assert cfg.cache_max_entries == 256
    assert cfg.geojson_decimate == 1
    assert cfg.geojson_dbz_levels == (20, 80, 5)
    assert cfg.render_workers >= 1
    assert cfg.render_queue_depth == 2 * cfg.render_workers
    assert cfg.render_queue_timeout == 10.0
    assert cfg.range_limit_km == 230.0
    assert cfg.geojson_min_dbz == 20.0


def test_env_overrides(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("PORT", "9000")
    monkeypatch.setenv("LOG_LEVEL", "debug")
    monkeypatch.setenv("CACHE_MAX_BYTES", "1024")
    monkeypatch.setenv("GEOJSON_DECIMATE", "4")
    monkeypatch.setenv("GEOJSON_DBZ_LEVELS", "10:60:10")
    monkeypatch.setenv("RENDER_WORKERS", "2")
    cfg = Config.from_env()
    assert cfg.port == 9000
    assert cfg.log_level == "DEBUG"
    assert cfg.cache_max_bytes == 1024
    assert cfg.geojson_decimate == 4
    assert cfg.geojson_dbz_levels == (10, 60, 10)
    assert cfg.render_workers == 2
    assert cfg.render_queue_depth == 4


def test_explicit_queue_depth_wins(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("RENDER_WORKERS", "2")
    monkeypatch.setenv("RENDER_QUEUE_DEPTH", "7")
    assert Config.from_env().render_queue_depth == 7


@pytest.mark.parametrize(
    ("key", "value", "message"),
    [
        ("PORT", "0", "PORT"),
        ("PORT", "70000", "PORT"),
        ("PORT", "not-a-number", "PORT"),
        ("LOG_LEVEL", "LOUD", "LOG_LEVEL"),
        ("CACHE_MAX_BYTES", "-1", "CACHE_MAX_BYTES"),
        ("CACHE_MAX_ENTRIES", "0", "CACHE_MAX_ENTRIES"),
        ("MAX_PAYLOAD_BYTES", "0", "MAX_PAYLOAD_BYTES"),
        ("GEOJSON_DECIMATE", "0", "GEOJSON_DECIMATE"),
        ("GEOJSON_DBZ_LEVELS", "5:80", "GEOJSON_DBZ_LEVELS"),
        ("GEOJSON_DBZ_LEVELS", "80:5:5", "GEOJSON_DBZ_LEVELS"),
        ("GEOJSON_DBZ_LEVELS", "5:80:0", "GEOJSON_DBZ_LEVELS"),
        ("RENDER_WORKERS", "0", "RENDER_WORKERS"),
        ("RENDER_QUEUE_DEPTH", "0", "RENDER_QUEUE_DEPTH"),
        ("RENDER_QUEUE_TIMEOUT", "0", "RENDER_QUEUE_TIMEOUT"),
        ("DISCOVERY_TTL_SECONDS", "-1", "DISCOVERY_TTL_SECONDS"),
        # Set-but-blank is an error for every key, not a fallback to the
        # default: a rendered-but-empty Helm value must not start the service.
        ("S3_BUCKET_L2", "", "S3_BUCKET_L2"),
        ("S3_BUCKET_L3", "   ", "S3_BUCKET_L3"),
        ("AWS_REGION", "", "AWS_REGION"),
        ("LOG_LEVEL", "", "LOG_LEVEL"),
        ("PORT", "", "PORT"),
        ("RENDER_QUEUE_TIMEOUT", "", "RENDER_QUEUE_TIMEOUT"),
        ("GEOJSON_DBZ_LEVELS", "  ", "GEOJSON_DBZ_LEVELS"),
        # float() parses these; the render queue timeout must not.
        ("RENDER_QUEUE_TIMEOUT", "nan", "RENDER_QUEUE_TIMEOUT"),
        ("RENDER_QUEUE_TIMEOUT", "inf", "RENDER_QUEUE_TIMEOUT"),
    ],
)
def test_invalid_config_refuses_to_start(
    monkeypatch: pytest.MonkeyPatch, key: str, value: str, message: str
) -> None:
    monkeypatch.setenv(key, value)
    with pytest.raises(ValueError, match=message):
        Config.from_env()


def test_dbz_levels_are_exclusive_of_stop(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("GEOJSON_DBZ_LEVELS", raising=False)
    cfg = Config.from_env()
    assert cfg.dbz_level_values() == [20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75]
    assert 80 not in cfg.dbz_level_values()


def test_render_workers_is_capped_by_cpu_quota(monkeypatch: pytest.MonkeyPatch) -> None:
    # A 2-core quota must not yield 4 workers even on a many-core host.
    # This patches _cpu_quota out, so it covers from_env's arithmetic only --
    # _cpu_quota's own parsing is covered by the three cases below.
    monkeypatch.setattr("radar_service.config._cpu_quota", lambda: 2)
    assert Config.from_env().render_workers == 2


# _cpu_quota returns min(affinity, quota), so a case that asserts an exact
# value has to pick a quota no larger than the smallest plausible affinity.
# A quota of 1 ("100000 100000") is exact on every host; the 2-core case can
# only assert the upper bound, because a single-CPU runner legitimately
# returns 1.
@pytest.mark.parametrize(
    ("cpu_max", "exact", "at_most"),
    [
        ("100000 100000", 1, None),  # 1-core quota: exact on any host
        ("200000 100000", None, 2),  # 2-core quota: clamps at or below 2
        ("max 100000", None, None),  # unlimited: falls through to affinity
    ],
)
def test_cpu_quota_reads_cgroup_v2(
    monkeypatch: pytest.MonkeyPatch,
    cpu_max: str,
    exact: int | None,
    at_most: int | None,
) -> None:
    import io

    def fake_open(path, *args, **kwargs):  # type: ignore[no-untyped-def]
        return io.StringIO(cpu_max)

    # Scoped to the module under test, not builtins: config.py's own open()
    # resolves through module globals first, so this never touches any other
    # file the test session happens to read.
    monkeypatch.setattr("radar_service.config.open", fake_open, raising=False)
    result = _cpu_quota()
    assert result >= 1
    if exact is not None:
        assert result == exact
    if at_most is not None:
        assert result <= at_most


def test_cpu_quota_falls_back_when_cgroup_is_absent(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    def fake_open(path, *args, **kwargs):  # type: ignore[no-untyped-def]
        raise OSError("no cgroup here")

    monkeypatch.setattr("radar_service.config.open", fake_open, raising=False)
    assert _cpu_quota() >= 1


def test_range_limit_km_from_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("RANGE_LIMIT_KM", "150")
    assert Config.from_env().range_limit_km == 150.0


def test_range_limit_km_rejects_blank(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("RANGE_LIMIT_KM", "")
    with pytest.raises(ValueError, match="RANGE_LIMIT_KM is set but empty"):
        Config.from_env()


def test_range_limit_km_rejects_below_minimum(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("RANGE_LIMIT_KM", "5")
    with pytest.raises(ValueError, match="RANGE_LIMIT_KM must be >= 10"):
        Config.from_env()


def test_range_limit_km_rejects_past_the_longest_sweep(monkeypatch: pytest.MonkeyPatch) -> None:
    """460 km is the full NEXRAD surveillance range; past it the knob is a lie."""
    monkeypatch.setenv("RANGE_LIMIT_KM", "600")
    with pytest.raises(ValueError, match="RANGE_LIMIT_KM must be <= 460"):
        Config.from_env()


def test_geojson_min_dbz_from_env(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("GEOJSON_MIN_DBZ", "-5")
    assert Config.from_env().geojson_min_dbz == -5.0


def test_geojson_min_dbz_rejects_blank(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("GEOJSON_MIN_DBZ", "")
    with pytest.raises(ValueError, match="GEOJSON_MIN_DBZ is set but empty"):
        Config.from_env()


def test_geojson_min_dbz_rejects_below_the_encodable_floor(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """-32 dBZ is the lowest value NEXRAD encodes; under it the knob is a no-op."""
    monkeypatch.setenv("GEOJSON_MIN_DBZ", "-99")
    with pytest.raises(ValueError, match="GEOJSON_MIN_DBZ must be >= -32"):
        Config.from_env()


def test_geojson_min_dbz_rejects_above_the_encodable_ceiling(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """A floor above every possible return silently empties every response."""
    monkeypatch.setenv("GEOJSON_MIN_DBZ", "120")
    with pytest.raises(ValueError, match="GEOJSON_MIN_DBZ must be <= 95"):
        Config.from_env()


def test_ready_defaults() -> None:
    cfg = Config.from_env()
    assert cfg.ready_require_sources == frozenset({"l2", "l3"})
    assert cfg.ready_cache_seconds == 30
    assert cfg.ready_fail_on_queue_full is True
    assert cfg.ready_queue_saturated_seconds == 15.0


def test_valid_sources_matches_the_source_registry() -> None:
    """config.py cannot import the registry -- sources/__init__.py imports
    Config, so it would be a cycle. A test module has no such problem, and
    without this guard adding a third source and forgetting config.py makes
    READY_REQUIRE_SOURCES=<new> a startup failure with nothing to catch it."""
    from radar_service.config import _VALID_SOURCES
    from radar_service.sources import SOURCE_NAMES

    assert _VALID_SOURCES == frozenset(SOURCE_NAMES)


def test_ready_require_sources_parses_a_subset(monkeypatch: pytest.MonkeyPatch) -> None:
    """DRAS uses only Level II; a Level III outage must not take it out of rotation."""
    monkeypatch.setenv("READY_REQUIRE_SOURCES", "l2")
    assert Config.from_env().ready_require_sources == frozenset({"l2"})


def test_ready_require_sources_tolerates_spacing(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("READY_REQUIRE_SOURCES", " l3 , l2 ")
    assert Config.from_env().ready_require_sources == frozenset({"l2", "l3"})


def test_ready_require_sources_rejects_an_unknown_source(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("READY_REQUIRE_SOURCES", "l2,l4")
    with pytest.raises(ValueError, match="unknown source"):
        Config.from_env()


def test_ready_require_sources_rejects_empty_selection(monkeypatch: pytest.MonkeyPatch) -> None:
    """An empty required set would make /ready green with both buckets down."""
    monkeypatch.setenv("READY_REQUIRE_SOURCES", ",")
    with pytest.raises(ValueError, match="must name at least one source"):
        Config.from_env()


def test_ready_require_sources_rejects_blank(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("READY_REQUIRE_SOURCES", "")
    with pytest.raises(ValueError, match="READY_REQUIRE_SOURCES is set but empty"):
        Config.from_env()


def test_ready_fail_on_queue_full_can_be_disabled(monkeypatch: pytest.MonkeyPatch) -> None:
    """Single-replica deploys have no sibling to shed to."""
    monkeypatch.setenv("READY_FAIL_ON_QUEUE_FULL", "false")
    assert Config.from_env().ready_fail_on_queue_full is False


def test_ready_cache_seconds_rejects_zero(monkeypatch: pytest.MonkeyPatch) -> None:
    """A zero TTL would make the refresher spin."""
    monkeypatch.setenv("READY_CACHE_SECONDS", "0")
    with pytest.raises(ValueError, match="READY_CACHE_SECONDS must be >= 1"):
        Config.from_env()


def test_ready_queue_saturated_seconds_allows_zero(monkeypatch: pytest.MonkeyPatch) -> None:
    """Zero is a legitimate choice: flip with no hysteresis."""
    monkeypatch.setenv("READY_QUEUE_SATURATED_SECONDS", "0")
    assert Config.from_env().ready_queue_saturated_seconds == 0.0
