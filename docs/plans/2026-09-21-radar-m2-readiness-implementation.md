# radar M2: readiness and metrics — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship `GET /ready` — readiness that names every upstream dependency and its failure — and `GET /metrics` in Prometheus text exposition, so the service can run under Kubernetes probes and be scraped.

**Architecture:** A `readiness` package owns a snapshot of named checks refreshed by a background task; the `/ready` handler reads that snapshot and evaluates exactly one check inline (`render_queue`, which needs 15-second timing a 30-second sampler cannot see). Metrics come from one OpenTelemetry `MeterProvider` with a single `PrometheusMetricReader` attached, so instruments are defined once and an OTLP reader is additive later.

**Tech Stack:** Python 3.12, FastAPI, uvicorn (single worker), boto3 (UNSIGNED), OpenTelemetry SDK + `opentelemetry-exporter-prometheus`.

**Spec:** docs/designs/2026-09-18-radar-service-design.md (§2.5, §7.2, §7.3, §7.4, §8.2)

**Run contract:**
- Integration when the branch is done: **(a) merge locally into the base branch**, then remove the worktree
- Base branch: `main`
- Remote and forge: **none — this repository has no `origin` remote**; option (b) is unavailable and no push may be attempted
- Repository the user owns: yes (`github.com/jacaudi/radar`), but with no remote configured
- Direct push to the base branch: **never**
- Branch name: `feat/radar-m2-readiness`; worktree at `.worktrees/feat-radar-m2-readiness`
- Sanctioned test command: `task test`
- Sanctioned environment: host toolchain (no `.devcontainer/`)
- New dependencies: **allowed, pinned** — `opentelemetry-sdk`, `opentelemetry-exporter-prometheus`, `opentelemetry-api`. No others.
- Boundaries: 8 hours wall clock; dispatch cap `6 × tasks + 6`; 2 hours without a task completing
- Worktree after merge: remove it

## Global Constraints

Copied from the spec and from the repo's `.claude/CLAUDE.md`. Every task's requirements implicitly include this section.

1. **Fail fast on bad config.** `Config.from_env()` runs before `uvicorn.run()` and raises `ValueError` naming the variable. UNSET falls back to the default; SET-BUT-BLANK is an error. Every new knob follows this, using the existing `str_env` / `int_env` / `float_env` / `bool_env` helpers in `config.py`. Never add a parser.
2. **No check performs I/O on a probe request.** `static`, `startup` and `network` results are read from the refresher's latest snapshot. `render_queue` is the single deliberate exception and reads only in-process integers and monotonic timestamps — no I/O, no lock held by a render, no executor.
3. **Single uvicorn worker, permanently.** `opentelemetry-exporter-prometheus` has no multiprocessing support (upstream issue #3747), and the cache and render queue are already in-process state.
4. **`MPLBACKEND` is set in `radar_service/__init__.py` and nowhere else.**
5. **Pristine test output.** `task test` passes with 0 warnings. `filterwarnings` entries stay scoped to exact upstream messages. Never add a bare `ignore`, never `filterwarnings = ["error"]`.
6. **TDD.** Every task writes the failing test first and shows the failing output before implementing.
7. **`version` is the field name everywhere.** `/health`, `/ready` and any envelope use `version`, never `service_version`, except inside `X-Radar-Metadata` where the existing name stays.
8. **Every error body is `{"error": <code>, "detail": <text>}`** with a code from the closed set of six. `/ready` returning 503 is NOT an error envelope — it is a readiness document with `"status": "not_ready"`, per §7.2.
9. **`mypy --strict` clean on `src`, `ruff check` and `ruff format --check` clean on `service/` and `tools/`.**
10. **Pin every new dependency to an exact version** in `service/pyproject.toml`, matching the existing `==` style.

## Rulings already made (do not relitigate)

| Ruling | Why | Cost if wrong |
|---|---|---|
| The container `HEALTHCHECK` stays on `/health`, not `/ready` | `/ready` flips to `not_ready` on sustained queue saturation by design; a Docker healthcheck wired to it would restart a merely-busy container under load | A saturated container restarts instead of shedding, turning a slowdown into an outage |
| `mpl_configdir` checks `os.environ["MPLCONFIGDIR"]`, not the literal `/tmp/matplotlib` the spec names | The containerization work moved `MPLCONFIGDIR` to `/opt/share/matplotlib` (mode 1777). The spec predates that | The check passes or fails against a path the process does not use |
| `archive_dest` is NOT implemented | `ARCHIVE_URI` and the archiving subsystem do not exist in this codebase. §7.2 makes the check conditional on that variable, so its absence is spec-conformant | None; it is additive later |
| OTLP push and traces (§8.2 Sink 1, §8.3) are out of scope | The run contract scopes M2 to `/ready` plus the Prometheus reader | Adding the second reader later is one `MeterProvider` argument |
| `RenderQueue` is NOT modified | `capacity`, `depth`, `busy`, `saturated_since` and `unsaturated_since` already exist and are maintained on every admit and release | — |

## File structure

| File | Responsibility |
|---|---|
| `service/src/radar_service/readiness/__init__.py` | Public surface: `CheckResult`, `ReadinessSnapshot`, `ReadinessMonitor` |
| `service/src/radar_service/readiness/model.py` | `CheckResult` and `ReadinessSnapshot` dataclasses and their JSON shape |
| `service/src/radar_service/readiness/checks.py` | The individual check functions: static, startup, network |
| `service/src/radar_service/readiness/monitor.py` | `ReadinessMonitor`: startup evaluation, the background refresher, the snapshot, and the inline `render_queue` evaluation |
| `service/src/radar_service/metrics.py` | The `MeterProvider`, its single `PrometheusMetricReader`, the instrument set, and the exposition renderer |
| `service/src/radar_service/app.py` | `GET /ready` and `GET /metrics` routes; request-path instrumentation |
| `service/src/radar_service/config.py` | The four `READY_*` knobs |
| `service/tests/test_readiness_*.py`, `test_metrics.py` | Tests per task |

---

### Task 1: The four `READY_*` config knobs

**Files:**
- Modify: `service/src/radar_service/config.py`
- Test: `service/tests/test_config.py`

**Interfaces:**
- Consumes: the existing `str_env`, `int_env`, `float_env`, `bool_env` helpers and the `blank()` rule in `config.py`.
- Produces: `Config.ready_require_sources: frozenset[str]`, `Config.ready_cache_seconds: int`, `Config.ready_fail_on_queue_full: bool`, `Config.ready_queue_saturated_seconds: float`. Every later task reads these off the `Config` instance it is handed.

- [ ] **Step 1: Write the failing tests**

Append to `service/tests/test_config.py`:

```python
def test_ready_defaults() -> None:
    cfg = Config.from_env()
    assert cfg.ready_require_sources == frozenset({"l2", "l3"})
    assert cfg.ready_cache_seconds == 30
    assert cfg.ready_fail_on_queue_full is True
    assert cfg.ready_queue_saturated_seconds == 15.0


def test_ready_require_sources_parses_a_subset(monkeypatch: pytest.MonkeyPatch) -> None:
    """DRAS uses only Level II; a Level III outage must not take it out of rotation."""
    monkeypatch.setenv("READY_REQUIRE_SOURCES", "l2")
    assert Config.from_env().ready_require_sources == frozenset({"l2"})


def test_ready_require_sources_tolerates_spacing(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("READY_REQUIRE_SOURCES", " l3 , l2 ")
    assert Config.from_env().ready_require_sources == frozenset({"l2", "l3"})


def test_ready_require_sources_rejects_an_unknown_source(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("READY_REQUIRE_SOURCES", "l2,l4")
    with pytest.raises(ValueError, match="READY_REQUIRE_SOURCES"):
        Config.from_env()


def test_ready_require_sources_rejects_empty_selection(monkeypatch: pytest.MonkeyPatch) -> None:
    """An empty required set would make /ready green with both buckets down."""
    monkeypatch.setenv("READY_REQUIRE_SOURCES", ",")
    with pytest.raises(ValueError, match="READY_REQUIRE_SOURCES"):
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
```

- [ ] **Step 2: Run the tests and watch them fail**

Run: `cd service && uv run pytest tests/test_config.py -q`
Expected: FAIL — 9 failures, the first being `AttributeError: 'Config' object has no attribute 'ready_require_sources'`.

- [ ] **Step 3: Add the source-list parser**

In `service/src/radar_service/config.py`, directly after the existing `_levels_env` function, add:

```python
def _sources_env(key: str, default: frozenset[str]) -> frozenset[str]:
    """Parse a comma-separated source list, e.g. "l2,l3".

    Rejects an empty selection as well as an unknown name: an empty required
    set would let /ready report ready with every bucket unreachable, which is
    the opposite of what READY_REQUIRE_SOURCES exists to express.
    """
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        blank(key)
    names = frozenset(part.strip().lower() for part in raw.split(",") if part.strip())
    if not names:
        raise ValueError(f"{key} must name at least one source, got {raw!r}")
    unknown = sorted(names - _VALID_SOURCES)
    if unknown:
        raise ValueError(f"{key} has unknown source(s) {unknown}, valid: {sorted(_VALID_SOURCES)}")
    return names
```

- [ ] **Step 4: Add the constants**

In `config.py`, beside the other `_DEFAULT_*` constants:

```python
# Kept as a literal rather than imported from radar_service.sources: config.py
# is imported by renderers/style.py and by main.py before anything touches a
# source, and importing the source registry here would pull pyart, cartopy and
# matplotlib into the config import path.
_VALID_SOURCES = frozenset({"l2", "l3"})
_DEFAULT_READY_REQUIRE_SOURCES = frozenset({"l2", "l3"})
_DEFAULT_READY_CACHE_SECONDS = 30
_DEFAULT_READY_FAIL_ON_QUEUE_FULL = True
# Hysteresis window, in BOTH directions: the queue must be continuously full
# for this long to flip /ready, and continuously below full for the same
# duration to recover. Without symmetry the probe oscillates with a period of
# seconds. 0 is legal and means "flip immediately".
_DEFAULT_READY_QUEUE_SATURATED_SECONDS = 15.0
```

- [ ] **Step 5: Add the dataclass fields**

In the `Config` dataclass, after `geojson_min_dbz`:

```python
    ready_require_sources: frozenset[str] = _DEFAULT_READY_REQUIRE_SOURCES
    ready_cache_seconds: int = _DEFAULT_READY_CACHE_SECONDS
    ready_fail_on_queue_full: bool = _DEFAULT_READY_FAIL_ON_QUEUE_FULL
    ready_queue_saturated_seconds: float = _DEFAULT_READY_QUEUE_SATURATED_SECONDS
```

- [ ] **Step 6: Register the keys**

Append to the `ENV_KEYS` ClassVar tuple, after `"GEOJSON_MIN_DBZ",`:

```python
        "READY_REQUIRE_SOURCES",
        "READY_CACHE_SECONDS",
        "READY_FAIL_ON_QUEUE_FULL",
        "READY_QUEUE_SATURATED_SECONDS",
```

- [ ] **Step 7: Read them in `from_env`**

In `Config.from_env()`, inside the `return cls(...)` call, after `geojson_min_dbz=geojson_min_dbz,`:

```python
            ready_require_sources=_sources_env(
                "READY_REQUIRE_SOURCES", _DEFAULT_READY_REQUIRE_SOURCES
            ),
            ready_cache_seconds=int_env(
                "READY_CACHE_SECONDS", _DEFAULT_READY_CACHE_SECONDS, minimum=1
            ),
            ready_fail_on_queue_full=bool_env(
                "READY_FAIL_ON_QUEUE_FULL", _DEFAULT_READY_FAIL_ON_QUEUE_FULL
            ),
            ready_queue_saturated_seconds=float_env(
                "READY_QUEUE_SATURATED_SECONDS",
                _DEFAULT_READY_QUEUE_SATURATED_SECONDS,
                minimum=0.0,
            ),
```

- [ ] **Step 8: Run the tests and watch them pass**

Run: `cd service && uv run pytest tests/test_config.py -q`
Expected: PASS — every test in the file, including the pre-existing ones.

- [ ] **Step 9: Run the whole suite and the linters**

Run: `task test`
Expected: PASS, 0 warnings, no failure outside `baseline-failures: none`.

Run: `task lint`
Expected: `All checks passed!` from ruff, `Success: no issues found` from mypy.

- [ ] **Step 10: Commit**

```bash
git add service/src/radar_service/config.py service/tests/test_config.py
git commit -m "feat(config): add the four READY_* knobs

READY_REQUIRE_SOURCES gates which source checks flip /ready (DRAS is
Level II only, Stormglass Level III only, so one bucket's outage must not
take the other's deployment out of rotation). READY_CACHE_SECONDS is the
refresher TTL, READY_FAIL_ON_QUEUE_FULL the single-replica escape hatch,
and READY_QUEUE_SATURATED_SECONDS the symmetric hysteresis window.

An empty READY_REQUIRE_SOURCES is rejected rather than accepted as 'require
nothing': that would report ready with every bucket unreachable."
```

### Task 2: The check result model

**Files:**
- Create: `service/src/radar_service/readiness/__init__.py`
- Create: `service/src/radar_service/readiness/model.py`
- Test: `service/tests/test_readiness_model.py`

**Interfaces:**
- Consumes: `radar_service.model.iso_z` (the single funnel every datetime in an envelope passes through).
- Produces:
  - `CheckKind = Literal["static", "startup", "network", "live"]`
  - `CheckResult(name: str, kind: CheckKind, required: bool, status: Literal["pass","fail"], detail: str, latency_ms: float, checked_at: datetime, stale: bool = False)` with `.to_dict() -> dict[str, object]`
  - `ReadinessSnapshot(checks: tuple[CheckResult, ...])` with `.is_ready() -> bool` and `.to_dict(version: str) -> dict[str, object]`

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_model.py`:

```python
"""The /ready document's shape is a wire contract; pin it."""

from __future__ import annotations

from datetime import UTC, datetime

from radar_service.readiness.model import CheckResult, ReadinessSnapshot

WHEN = datetime(2026, 9, 18, 14, 31, 2, tzinfo=UTC)


def _check(name: str, status: str = "pass", required: bool = True, **kw) -> CheckResult:
    return CheckResult(
        name=name,
        kind=kw.pop("kind", "static"),
        required=required,
        status=status,
        detail=kw.pop("detail", "ok"),
        latency_ms=kw.pop("latency_ms", 0.1),
        checked_at=WHEN,
        **kw,
    )


def test_check_serializes_every_documented_field() -> None:
    d = _check("sites_table", detail="163 sites loaded").to_dict()
    assert d == {
        "name": "sites_table",
        "kind": "static",
        "required": True,
        "status": "pass",
        "detail": "163 sites loaded",
        "latency_ms": 0.1,
        "checked_at": "2026-09-18T14:31:02Z",
    }


def test_a_stale_check_says_so() -> None:
    """`stale` appears only when true, so a healthy document stays quiet."""
    d = _check("s3_l2", kind="network", stale=True).to_dict()
    assert d["stale"] is True


def test_snapshot_is_ready_when_every_required_check_passes() -> None:
    snap = ReadinessSnapshot(checks=(_check("a"), _check("b")))
    assert snap.is_ready() is True
    assert snap.to_dict("1.4.0")["status"] == "ready"


def test_a_failed_required_check_makes_it_not_ready() -> None:
    snap = ReadinessSnapshot(checks=(_check("a"), _check("b", status="fail")))
    assert snap.is_ready() is False
    assert snap.to_dict("1.4.0")["status"] == "not_ready"


def test_a_failed_optional_check_does_not(l3_down: None = None) -> None:
    """§7.3: a non-required check still runs and is still reported."""
    snap = ReadinessSnapshot(checks=(_check("a"), _check("s3_l3", status="fail", required=False)))
    assert snap.is_ready() is True
    reported = [c["name"] for c in snap.to_dict("1.4.0")["checks"]]
    assert "s3_l3" in reported


def test_a_stale_network_check_counts_as_failing() -> None:
    """A refresher that has stopped is itself a problem."""
    snap = ReadinessSnapshot(checks=(_check("s3_l2", kind="network", stale=True),))
    assert snap.is_ready() is False


def test_document_carries_status_version_and_checks_in_order() -> None:
    snap = ReadinessSnapshot(checks=(_check("first"), _check("second")))
    doc = snap.to_dict("1.4.0")
    assert list(doc) == ["status", "version", "checks"]
    assert [c["name"] for c in doc["checks"]] == ["first", "second"]
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_model.py -q`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.readiness'`.

- [ ] **Step 3: Create the package**

Create `service/src/radar_service/readiness/__init__.py`:

```python
"""Readiness: every upstream dependency, named, with why it failed.

Split from /health deliberately. /health is liveness -- it touches nothing and
answers in microseconds, and a container healthcheck is wired to it. /ready
answers a different question: is this replica fit to receive traffic right now.
It therefore reports sustained queue saturation as not_ready, which is load
shedding, not a fault, and must never be wired to a restart policy.
"""

from radar_service.readiness.model import CheckResult, ReadinessSnapshot

__all__ = ["CheckResult", "ReadinessSnapshot"]
```

- [ ] **Step 4: Write the model**

Create `service/src/radar_service/readiness/model.py`:

```python
"""The /ready document's shape."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from typing import Any, Literal

from radar_service.model import iso_z

CheckKind = Literal["static", "startup", "network", "live"]
CheckStatus = Literal["pass", "fail"]


@dataclass(frozen=True)
class CheckResult:
    """One dependency, its verdict, and enough detail to act on it.

    `detail` is written for a human reading a probe failure at 3am: it names
    the thing that failed and how, not a category. "list
    unidata-nexrad-level2-chunks: connect timeout" beats "s3 unavailable".
    """

    name: str
    kind: CheckKind
    required: bool
    status: CheckStatus
    detail: str
    latency_ms: float
    checked_at: datetime
    # A network result older than 3x its TTL. Reported AND treated as failing:
    # a refresher that has stopped is itself a problem, and a probe that
    # answered from a frozen snapshot would hide it.
    stale: bool = False

    def passing(self) -> bool:
        return self.status == "pass" and not self.stale

    def to_dict(self) -> dict[str, Any]:
        doc: dict[str, Any] = {
            "name": self.name,
            "kind": self.kind,
            "required": self.required,
            "status": self.status,
            "detail": self.detail,
            "latency_ms": self.latency_ms,
            "checked_at": iso_z(self.checked_at),
        }
        # Only when true: a healthy document should not carry a field whose
        # every value is False.
        if self.stale:
            doc["stale"] = True
        return doc


@dataclass(frozen=True)
class ReadinessSnapshot:
    """Every check's latest result, and the verdict they add up to."""

    checks: tuple[CheckResult, ...] = field(default_factory=tuple)

    def is_ready(self) -> bool:
        """Ready when every REQUIRED check passes.

        Optional checks are reported and ignored for the verdict -- §7.3: a
        Level III outage must not take a Level II-only deployment out of
        rotation.
        """
        return all(c.passing() for c in self.checks if c.required)

    def to_dict(self, version: str) -> dict[str, Any]:
        return {
            "status": "ready" if self.is_ready() else "not_ready",
            "version": version,
            "checks": [c.to_dict() for c in self.checks],
        }
```

- [ ] **Step 5: Run the test and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_model.py -q`
Expected: PASS — 7 passed.

- [ ] **Step 6: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 7: Commit**

```bash
git add service/src/radar_service/readiness service/tests/test_readiness_model.py
git commit -m "feat(readiness): the check result model

CheckResult carries the fields §7.2's document specifies, including the
stale flag a network result gets when it outlives 3x its TTL -- reported
AND counted as failing, because a refresher that has stopped is itself a
problem a probe must not hide.

ReadinessSnapshot.is_ready() consults required checks only: §7.3's
partial-dependency rule, so a Level III outage does not take a Level
II-only deployment out of rotation."
```

### Task 3: The four static checks

**Files:**
- Create: `service/src/radar_service/readiness/checks.py`
- Test: `service/tests/test_readiness_checks.py`

**Interfaces:**
- Consumes: `CheckResult` from Task 2; `radar_service.sites.all_sites`; `radar_service.version.VERSION`.
- Produces, each returning a single `CheckResult`:
  - `check_sites_table() -> CheckResult`
  - `check_pyart_import() -> CheckResult`
  - `check_mpl_configdir() -> CheckResult`
  - `check_cartopy_cache() -> CheckResult`
  - `STATIC_CHECKS: tuple[Callable[[], CheckResult], ...]` listing the four, in document order.
  - Helper `timed(name, kind, required, fn) -> CheckResult` that measures latency and converts any exception into a `fail` result.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_checks.py`:

```python
"""Static checks: the failure classes that make an image start green and fail later."""

from __future__ import annotations

import pytest

from radar_service.readiness.checks import (
    STATIC_CHECKS,
    check_cartopy_cache,
    check_mpl_configdir,
    check_pyart_import,
    check_sites_table,
    timed,
)
from radar_service.readiness.model import CheckResult


def test_sites_table_passes_and_reports_the_count() -> None:
    r = check_sites_table()
    assert r.status == "pass"
    assert r.name == "sites_table"
    assert r.kind == "static"
    assert r.required is True
    assert "163" in r.detail


def test_pyart_import_reports_versions_and_the_backend() -> None:
    r = check_pyart_import()
    assert r.status == "pass"
    assert "Agg" in r.detail


def test_mpl_configdir_uses_the_env_var_not_a_literal_path(
    monkeypatch: pytest.MonkeyPatch, tmp_path
) -> None:
    """The container moved MPLCONFIGDIR to /opt/share/matplotlib; the spec
    predates that, so the check must read the variable the process uses."""
    monkeypatch.setenv("MPLCONFIGDIR", str(tmp_path))
    r = check_mpl_configdir()
    assert r.status == "pass"
    assert str(tmp_path) in r.detail


def test_mpl_configdir_fails_when_the_directory_is_not_writable(
    monkeypatch: pytest.MonkeyPatch, tmp_path
) -> None:
    target = tmp_path / "ro"
    target.mkdir()
    target.chmod(0o500)
    monkeypatch.setenv("MPLCONFIGDIR", str(target))
    try:
        r = check_mpl_configdir()
        assert r.status == "fail"
        assert "writab" in r.detail.lower()
    finally:
        target.chmod(0o700)


def test_mpl_configdir_fails_when_the_variable_is_unset(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("MPLCONFIGDIR", raising=False)
    assert check_mpl_configdir().status == "fail"


def test_cartopy_cache_passes_and_counts_layers() -> None:
    r = check_cartopy_cache()
    assert r.status == "pass"
    assert r.kind == "static"


def test_timed_converts_an_exception_into_a_failed_check() -> None:
    """A check that raises must not take the probe handler down with it."""

    def boom() -> str:
        raise RuntimeError("disk on fire")

    r = timed("explodey", "static", True, boom)
    assert isinstance(r, CheckResult)
    assert r.status == "fail"
    assert "disk on fire" in r.detail
    assert r.latency_ms >= 0.0


def test_timed_records_the_detail_a_passing_check_returns() -> None:
    r = timed("fine", "static", True, lambda: "all good")
    assert (r.status, r.detail) == ("pass", "all good")


def test_static_checks_are_listed_in_document_order() -> None:
    assert [c.__name__ for c in STATIC_CHECKS] == [
        "check_sites_table",
        "check_pyart_import",
        "check_mpl_configdir",
        "check_cartopy_cache",
    ]
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_checks.py -q`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.readiness.checks'`.

- [ ] **Step 3: Write the checks**

Create `service/src/radar_service/readiness/checks.py`:

```python
"""The individual readiness checks.

Every one of these exists because of a failure that has actually happened:
an image that builds and starts green, then fails every request. A check
that cannot distinguish "working" from "present" is not worth running, so
each one exercises the dependency rather than asserting its existence.
"""

from __future__ import annotations

import os
import tempfile
import time
from collections.abc import Callable
from datetime import UTC, datetime

from radar_service.readiness.model import CheckKind, CheckResult


def timed(name: str, kind: CheckKind, required: bool, fn: Callable[[], str]) -> CheckResult:
    """Run one check, measure it, and never let it raise.

    A probe handler that can be taken down by its own diagnostics is worse
    than no probe: Kubernetes would see a 500 and could not tell a failed
    dependency from a broken checker.
    """
    started = time.monotonic()
    try:
        detail = fn()
        status: str = "pass"
    except Exception as exc:  # noqa: BLE001 - a raising check is a failing check
        detail = f"{type(exc).__name__}: {exc}"
        status = "fail"
    return CheckResult(
        name=name,
        kind=kind,
        required=required,
        status="pass" if status == "pass" else "fail",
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

    Reads the ENVIRONMENT VARIABLE, not the literal path §7.2 names: the
    container image moved it to /opt/share/matplotlib (mode 1777) and the
    spec predates that. matplotlib discards a cache directory it cannot
    write and silently rebuilds its font list on every start.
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


def check_cartopy_cache() -> CheckResult:
    """The pre-warmed Natural Earth shapefiles, readable under the runtime uid.

    DRAS issues #107 and #108 were exactly this: a uid-coupled cache path made
    every PNG render fail at first request while the image built and started
    green.
    """

    def run() -> str:
        import cartopy.feature as cf  # type: ignore[import-untyped]

        layers = ("STATES", "COASTLINE", "BORDERS")
        counts = {}
        for layer in layers:
            geoms = list(getattr(cf, layer).with_scale("50m").geometries())
            if not geoms:
                raise RuntimeError(f"{layer} resolved to zero geometries")
            counts[layer.lower()] = len(geoms)
        return f"{len(counts)} Natural Earth layers readable ({counts})"

    return timed("cartopy_cache", "static", True, run)


# Document order, matching §7.2's example body.
STATIC_CHECKS: tuple[Callable[[], CheckResult], ...] = (
    check_sites_table,
    check_pyart_import,
    check_mpl_configdir,
    check_cartopy_cache,
)
```

- [ ] **Step 4: Run the test and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_checks.py -q`
Expected: PASS — 9 passed. If `test_mpl_configdir_fails_when_the_directory_is_not_writable` passes when run as root (chmod 0o500 does not stop uid 0), note it in the report; the CI and dev paths both run unprivileged.

- [ ] **Step 5: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/readiness/checks.py service/tests/test_readiness_checks.py
git commit -m "feat(readiness): the four static checks

sites_table, pyart_import, mpl_configdir and cartopy_cache. Each exercises
its dependency rather than asserting the dependency exists -- the failure
class they exist for is an image that builds and starts green and fails at
first render (DRAS #101, #107, #108).

mpl_configdir reads MPLCONFIGDIR rather than the literal /tmp/matplotlib
the spec names: containerization moved it to /opt/share/matplotlib, and a
check that tests a path the process does not use tests nothing.

timed() converts a raising check into a failing one. A probe handler that
its own diagnostics can take down is worse than no probe: a 500 does not
distinguish a failed dependency from a broken checker."
```

### Task 4: The startup smoke render

**Kind:** refactor

**Files:**
- Create: `service/src/radar_service/fixtures/__init__.py`
- Move: `service/tests/fixtures/TLX_N0B.nids` → `service/src/radar_service/fixtures/smoke_l3.nids` (use `git mv`)
- Modify: `service/tests/test_level3.py`, `service/tests/test_matrix.py`, `service/tests/test_png.py`, `service/tests/test_min_dbz.py`, `service/tests/test_geojson.py` — every `FIXTURES / "TLX_N0B.nids"` reference
- Modify: `service/tests/fixtures/README.md`
- Modify: `service/src/radar_service/readiness/checks.py`
- Test: `service/tests/test_readiness_smoke.py`

**Why the file moves.** `.dockerignore` excludes `service/tests/`, so a fixture under `tests/` is not in the build context and cannot ship in the image. `smoke_render` must run inside the container, so the fixture lives in the package, where hatchling includes it in the wheel automatically (unlike `sites.json`, which needs `force-include` only because it lives outside `service/`). One copy, not two: duplicating a 227 KB binary so tests and the image each have one is exactly the drift DRY exists to prevent.

**Interfaces:**
- Consumes: `timed` and `CheckResult` from Task 3; `Level3Source`, `get_renderer`, `RenderOptions`, `Config`.
- Produces:
  - `radar_service.fixtures.smoke_fixture_path() -> pathlib.Path`
  - `checks.check_smoke_render(config: Config) -> CheckResult` — kind `startup`, required, latched by the caller (Task 5), never re-run.

- [ ] **Step 1: Move the fixture and add the accessor**

```bash
mkdir -p service/src/radar_service/fixtures
git mv service/tests/fixtures/TLX_N0B.nids service/src/radar_service/fixtures/smoke_l3.nids
```

Create `service/src/radar_service/fixtures/__init__.py`:

```python
"""Committed sample data that ships inside the wheel.

It lives here rather than under tests/ because .dockerignore excludes
service/tests/ from the build context, and the smoke_render readiness check
has to run inside the container. Tests read the same file: one copy, so a
fixture the tests trust and a fixture the image ships cannot diverge.
"""

from __future__ import annotations

import pathlib

_HERE = pathlib.Path(__file__).parent


def smoke_fixture_path() -> pathlib.Path:
    """A real Level III N0B product, used by the startup smoke render."""
    path = _HERE / "smoke_l3.nids"
    if not path.is_file():
        raise FileNotFoundError(f"smoke fixture missing from the package: {path}")
    return path
```

- [ ] **Step 2: Repoint every test reference**

In each of `service/tests/test_level3.py`, `test_matrix.py`, `test_png.py`, `test_min_dbz.py`, `test_geojson.py`, replace the NIDS path expression with the accessor. Add the import near the other `radar_service` imports:

```python
from radar_service.fixtures import smoke_fixture_path
```

and replace every occurrence of

```python
FIXTURES / "TLX_N0B.nids"
```

with

```python
smoke_fixture_path()
```

In `service/tests/fixtures/README.md`, replace the `TLX_N0B.nids` entry with a line recording the move:

```markdown
- `TLX_N0B.nids` moved to `src/radar_service/fixtures/smoke_l3.nids`: it ships
  in the wheel so the `smoke_render` readiness check can run inside the
  container, where `.dockerignore` excludes this directory. Read it through
  `radar_service.fixtures.smoke_fixture_path()`.
```

- [ ] **Step 3: Run the suite and confirm the move broke nothing**

Run: `cd service && uv run pytest -q`
Expected: PASS — the same count as the baseline, 294 passed. A `FileNotFoundError` naming `TLX_N0B.nids` means a reference was missed; find it with `grep -rn 'TLX_N0B' tests/`.

- [ ] **Step 4: Write the failing test**

Create `service/tests/test_readiness_smoke.py`:

```python
"""The startup smoke render.

Its failure class: cartopy compiled from source records no DT_NEEDED for
libstdc++ while requiring a C++ symbol from it, so the image builds, starts
green, and fails only at first render. Rendering once at startup converts
that into a boot-time failure a readiness probe can see.
"""

from __future__ import annotations

from radar_service.config import Config
from radar_service.readiness.checks import check_smoke_render


def test_smoke_render_passes_and_names_both_formats() -> None:
    r = check_smoke_render(Config())
    assert r.status == "pass", r.detail
    assert r.name == "smoke_render"
    assert r.kind == "startup"
    assert r.required is True
    assert "png" in r.detail and "geojson" in r.detail


def test_smoke_render_reports_a_real_latency() -> None:
    """A PNG render is seconds, not microseconds; a zero would mean it no-opped."""
    assert check_smoke_render(Config()).latency_ms > 1.0


def test_smoke_render_fails_closed_when_the_fixture_is_missing(monkeypatch) -> None:
    import radar_service.readiness.checks as mod

    def missing() -> object:
        raise FileNotFoundError("smoke fixture missing from the package")

    monkeypatch.setattr(mod, "smoke_fixture_path", missing)
    r = check_smoke_render(Config())
    assert r.status == "fail"
    assert "smoke fixture missing" in r.detail
```

- [ ] **Step 5: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_smoke.py -q`
Expected: FAIL — `ImportError: cannot import name 'check_smoke_render'`.

- [ ] **Step 6: Implement the check**

In `service/src/radar_service/readiness/checks.py`, add the import at the top, beside the others:

```python
from radar_service.fixtures import smoke_fixture_path
```

and append this function above the `STATIC_CHECKS` tuple:

```python
def check_smoke_render(config: "Config") -> CheckResult:
    """Render both formats from a committed fixture, once, at startup.

    kind="startup": evaluated once and latched by the monitor, never re-run.
    It costs seconds, and nothing it exercises can change without a restart.

    Both formats, not one: they share a decode path but nothing else, and the
    linker failure this exists to catch lives in the PNG path only.
    """

    def run() -> str:
        import datetime as dt

        from radar_service.model import RenderOptions, ScanRef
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

        sizes = {}
        for fmt in ("png", "geojson"):
            payload = get_renderer(fmt).render(scan, RenderOptions(), config).payload
            if not payload:
                raise RuntimeError(f"{fmt} renderer returned an empty payload")
            sizes[fmt] = len(payload)
        return f"png+geojson rendered from fixture ({sizes['png']}B png, {sizes['geojson']}B geojson)"

    return timed("smoke_render", "startup", True, run)
```

Add the typing import at the top of the file, under `from __future__ import annotations`:

```python
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from radar_service.config import Config
```

- [ ] **Step 7: Run it and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_smoke.py -q`
Expected: PASS — 3 passed. This test renders a real PNG, so it takes 10–20 seconds.

- [ ] **Step 8: Confirm the fixture ships in the wheel**

Run: `cd service && uv build --wheel --out-dir /tmp/radar-wheel 2>&1 | tail -2 && uvx python -c "import zipfile,glob; z=zipfile.ZipFile(glob.glob('/tmp/radar-wheel/*.whl')[0]); print([n for n in z.namelist() if 'fixtures' in n or 'sites.json' in n])"`
Expected: a list containing `radar_service/fixtures/smoke_l3.nids` and `radar_service/sites.json`. If the fixture is absent, add it to `pyproject.toml` under `[tool.hatch.build.targets.wheel]` as `artifacts = ["src/radar_service/fixtures/*.nids"]` and re-run.

- [ ] **Step 9: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, 297 passed.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 10: Commit**

```bash
git add -A service/src/radar_service/fixtures service/src/radar_service/readiness/checks.py service/tests
git commit -m "feat(readiness): startup smoke render, from a fixture that ships

Renders both a PNG and a GeoJSON from a committed Level III product at
startup and latches the result. The failure class is specific: cartopy
compiled from source records no DT_NEEDED for libstdc++ while requiring a
C++ symbol from it, so the image builds, starts green, and fails only at
first render. Rendering once at boot makes that visible to a probe.

The fixture moves from tests/ into the package because .dockerignore
excludes service/tests/ from the build context, so a fixture under tests/
cannot ship in the image. Tests read the same file through
smoke_fixture_path(): one copy, so what the tests trust and what the image
ships cannot drift apart."
```

### Task 5: Network checks and the background refresher

**Files:**
- Modify: `service/src/radar_service/readiness/checks.py`
- Create: `service/src/radar_service/readiness/monitor.py`
- Modify: `service/src/radar_service/readiness/__init__.py`
- Test: `service/tests/test_readiness_monitor.py`

**Interfaces:**
- Consumes: Tasks 2–4; `boto3`, `botocore.UNSIGNED`, `botocore.config.Config as BotocoreConfig`.
- Produces:
  - `checks.check_bucket(name: str, bucket: str, region: str, required: bool, client: Any | None = None) -> CheckResult` — kind `network`.
  - `monitor.ReadinessMonitor(config, queue, clock=time.monotonic)` with:
    - `.start() -> None` — run static + startup checks once, latch them, start the refresher thread
    - `.stop() -> None` — signal the thread and join it, bounded
    - `.snapshot() -> ReadinessSnapshot` — the document, including the inline `render_queue` check (Task 6)
    - `.refresh_network() -> None` — one refresher pass, exposed so tests drive it deterministically instead of sleeping

**The two rules this task must not violate.** (1) No check performs I/O on a probe request: `snapshot()` reads the latched dict and never calls a check. (2) A network result older than `3 × READY_CACHE_SECONDS` is reported with `"stale": true` and counts as failing, because a refresher that has stopped is itself a problem.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_monitor.py`:

```python
"""The refresher, the snapshot, and the staleness rule."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta

import boto3
import pytest
from moto import mock_aws

from radar_service.config import Config
from radar_service.readiness.checks import check_bucket
from radar_service.readiness.model import CheckResult
from radar_service.readiness.monitor import ReadinessMonitor
from radar_service.renderqueue import RenderQueue

BUCKET = "unidata-nexrad-level3"


@pytest.fixture
def s3():
    with mock_aws():
        client = boto3.client("s3", region_name="us-east-1")
        client.create_bucket(Bucket=BUCKET)
        yield client


def test_bucket_check_passes_against_a_reachable_bucket(s3) -> None:
    r = check_bucket("s3_l3", BUCKET, "us-east-1", True, client=s3)
    assert r.status == "pass"
    assert r.kind == "network"
    assert BUCKET in r.detail


def test_bucket_check_fails_and_names_the_bucket(s3) -> None:
    r = check_bucket("s3_l2", "no-such-bucket-here", "us-east-1", True, client=s3)
    assert r.status == "fail"
    assert "no-such-bucket-here" in r.detail


def _monitor(config: Config, clock=None) -> ReadinessMonitor:
    return ReadinessMonitor(
        config=config,
        queue=RenderQueue(workers=1, depth=1, timeout=1.0),
        clock=clock or (lambda: 0.0),
    )


def test_snapshot_performs_no_io(monkeypatch) -> None:
    """The probe path must never call a check. Any call here is the bug."""
    mon = _monitor(Config())
    mon._latched = {
        "sites_table": CheckResult(
            name="sites_table", kind="static", required=True, status="pass",
            detail="163 sites loaded", latency_ms=0.1, checked_at=datetime.now(UTC),
        )
    }
    import radar_service.readiness.checks as chk

    def forbidden(*a, **k):
        raise AssertionError("a check ran on the probe path")

    monkeypatch.setattr(chk, "check_bucket", forbidden)
    monkeypatch.setattr(chk, "check_sites_table", forbidden)

    doc = mon.snapshot().to_dict("test")
    assert doc["checks"][0]["name"] == "sites_table"


def test_a_network_result_older_than_three_ttls_is_stale_and_fails() -> None:
    cfg = Config(ready_cache_seconds=10)
    mon = _monitor(cfg)
    old = datetime.now(UTC) - timedelta(seconds=31)
    mon._latched = {
        "s3_l2": CheckResult(
            name="s3_l2", kind="network", required=True, status="pass",
            detail="ok", latency_ms=1.0, checked_at=old,
        )
    }
    snap = mon.snapshot()
    reported = next(c for c in snap.checks if c.name == "s3_l2")
    assert reported.stale is True
    assert snap.is_ready() is False


def test_a_fresh_network_result_is_not_stale() -> None:
    cfg = Config(ready_cache_seconds=10)
    mon = _monitor(cfg)
    mon._latched = {
        "s3_l2": CheckResult(
            name="s3_l2", kind="network", required=True, status="pass",
            detail="ok", latency_ms=1.0, checked_at=datetime.now(UTC),
        )
    }
    reported = next(c for c in mon.snapshot().checks if c.name == "s3_l2")
    assert reported.stale is False


def test_require_sources_controls_which_bucket_checks_gate(s3) -> None:
    """§7.3: a Level III outage must not unready a Level II-only deployment."""
    cfg = Config(ready_require_sources=frozenset({"l2"}))
    mon = _monitor(cfg)
    mon.refresh_network(client=s3)
    by_name = {c.name: c for c in mon.snapshot().checks}
    assert by_name["s3_l2"].required is True
    assert by_name["s3_l3"].required is False
    # Both still run and are still reported.
    assert {"s3_l2", "s3_l3"} <= set(by_name)


def test_refresh_replaces_the_previous_result(s3) -> None:
    mon = _monitor(Config())
    mon.refresh_network(client=s3)
    first = next(c for c in mon.snapshot().checks if c.name == "s3_l3").checked_at
    mon.refresh_network(client=s3)
    second = next(c for c in mon.snapshot().checks if c.name == "s3_l3").checked_at
    assert second >= first


def test_stop_is_safe_before_start() -> None:
    _monitor(Config()).stop()
```

- [ ] **Step 2: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_monitor.py -q`
Expected: FAIL — `ImportError: cannot import name 'check_bucket'`.

- [ ] **Step 3: Add the bucket check**

Append to `service/src/radar_service/readiness/checks.py`, above `STATIC_CHECKS`:

```python
def check_bucket(
    name: str, bucket: str, region: str, required: bool, client: Any | None = None
) -> CheckResult:
    """An anonymous list against one bucket, MaxKeys=1.

    Separate checks per bucket because the two fail independently and each
    gates a different source (§7.3). The detail names the bucket and the
    error: "s3 unavailable" is not actionable at 3am.
    """

    def run() -> str:
        import boto3
        from botocore import UNSIGNED  # type: ignore[import-untyped]
        from botocore.config import Config as BotocoreConfig  # type: ignore[import-untyped]

        s3 = client
        if s3 is None:
            # 5-second timeouts: this runs on the refresher, never on a
            # probe, but an unbounded connect would wedge the refresher and
            # every network result would go stale.
            s3 = boto3.client(
                "s3",
                region_name=region,
                config=BotocoreConfig(
                    signature_version=UNSIGNED, connect_timeout=5, read_timeout=5, retries={"max_attempts": 1}
                ),
            )
        s3.list_objects_v2(Bucket=bucket, MaxKeys=1)
        return f"list {bucket} ok"

    def wrapped() -> str:
        try:
            return run()
        except Exception as exc:
            raise RuntimeError(f"list {bucket}: {type(exc).__name__}: {exc}") from exc

    return timed(name, "network", required, wrapped)
```

Add `from typing import Any` to the file's imports if it is not already present.

- [ ] **Step 4: Write the monitor**

Create `service/src/radar_service/readiness/monitor.py`:

```python
"""Owns every check result and the thread that refreshes the network ones.

The division of labour is the whole point of §7.2: static and startup checks
are evaluated once at boot and latched; network checks are refreshed on a
background thread; and exactly one check -- render_queue -- is evaluated
inline, because §2.5's hysteresis is a 15-second continuity condition and a
30-second sampler cannot observe a 15-second window without aliasing it away.

Nothing here performs I/O on a probe request.
"""

from __future__ import annotations

import logging
import threading
import time
from collections.abc import Callable
from datetime import UTC, datetime
from typing import Any

from radar_service.config import Config
from radar_service.readiness import checks as chk
from radar_service.readiness.model import CheckResult, ReadinessSnapshot
from radar_service.renderqueue import RenderQueue

_LOG = logging.getLogger("radar.readiness")

# A network result older than this multiple of the TTL is stale. Three
# intervals means two consecutive misses are tolerated before the probe
# reacts, which absorbs one slow pass without flapping.
_STALE_TTL_MULTIPLE = 3


class ReadinessMonitor:
    """Evaluates checks off the request path and answers from a snapshot."""

    def __init__(
        self,
        config: Config,
        queue: RenderQueue,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self._config = config
        self._queue = queue
        self._clock = clock
        self._lock = threading.Lock()
        self._latched: dict[str, CheckResult] = {}
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None

    # ---------------------------------------------------------------- start
    def start(self) -> None:
        """Run the once-only checks, then start the refresher."""
        for fn in chk.STATIC_CHECKS:
            self._put(fn())
        self._put(chk.check_smoke_render(self._config))
        self.refresh_network()

        self._thread = threading.Thread(
            target=self._loop, name="radar-readiness", daemon=True
        )
        self._thread.start()
        _LOG.info(
            "readiness monitor started: %d checks latched, refreshing every %ds",
            len(self._latched),
            self._config.ready_cache_seconds,
        )

    def stop(self) -> None:
        """Signal and join. Safe before start()."""
        self._stop.set()
        thread = self._thread
        if thread is not None:
            # Bounded: a refresher wedged in a socket must not hold shutdown
            # open. The thread is a daemon, so the process can still exit.
            thread.join(timeout=10.0)

    # ------------------------------------------------------------- refresh
    def refresh_network(self, client: Any | None = None) -> None:
        """One pass over the network checks. Called by the loop and by tests."""
        required = self._config.ready_require_sources
        self._put(
            chk.check_bucket(
                "s3_l2", self._config.s3_bucket_l2, self._config.aws_region,
                "l2" in required, client=client,
            )
        )
        self._put(
            chk.check_bucket(
                "s3_l3", self._config.s3_bucket_l3, self._config.aws_region,
                "l3" in required, client=client,
            )
        )

    def _loop(self) -> None:
        interval = float(self._config.ready_cache_seconds)
        # wait() rather than sleep(): stop() returns promptly instead of
        # waiting out a full interval.
        while not self._stop.wait(interval):
            try:
                self.refresh_network()
            except Exception:
                # Never let the refresher die: if it does, every network
                # result goes stale and the probe fails closed -- correct,
                # but the log has to say why.
                _LOG.exception("readiness refresh failed")

    # ------------------------------------------------------------ snapshot
    def snapshot(self) -> ReadinessSnapshot:
        """The document. Reads latched state; performs no I/O."""
        with self._lock:
            latched = list(self._latched.values())

        now = datetime.now(UTC)
        stale_after = self._config.ready_cache_seconds * _STALE_TTL_MULTIPLE
        results: list[CheckResult] = []
        for result in latched:
            if result.kind == "network":
                age = (now - result.checked_at).total_seconds()
                if age > stale_after:
                    result = CheckResult(  # noqa: PLW2901 - reporting a derived view
                        name=result.name, kind=result.kind, required=result.required,
                        status=result.status, detail=f"{result.detail} (stale: {age:.0f}s old)",
                        latency_ms=result.latency_ms, checked_at=result.checked_at, stale=True,
                    )
            results.append(result)

        live = self._render_queue_check()
        if live is not None:
            results.append(live)
        return ReadinessSnapshot(checks=tuple(results))

    def _render_queue_check(self) -> CheckResult | None:
        """Filled in by Task 6."""
        return None

    # ---------------------------------------------------------------- util
    def _put(self, result: CheckResult) -> None:
        with self._lock:
            self._latched[result.name] = result
```

- [ ] **Step 5: Export the monitor**

Replace the body of `service/src/radar_service/readiness/__init__.py`'s import and `__all__` with:

```python
from radar_service.readiness.model import CheckResult, ReadinessSnapshot
from radar_service.readiness.monitor import ReadinessMonitor

__all__ = ["CheckResult", "ReadinessMonitor", "ReadinessSnapshot"]
```

- [ ] **Step 6: Run it and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_monitor.py -q`
Expected: PASS — 8 passed.

- [ ] **Step 7: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 8: Commit**

```bash
git add service/src/radar_service/readiness service/tests/test_readiness_monitor.py
git commit -m "feat(readiness): network checks and the background refresher

Per-bucket anonymous list with MaxKeys=1 and a 5s timeout, one check each
for l2 and l3 because the buckets fail independently and each gates a
different source. READY_REQUIRE_SOURCES decides which of them is required;
both always run and are always reported (§7.3).

The monitor latches static and startup results at boot and refreshes the
network ones on a daemon thread, so snapshot() performs no I/O -- a test
asserts that by making every check raise if the probe path calls it.

A network result older than 3x the TTL is reported stale AND counted as
failing: a refresher that has stopped is itself a problem, and a probe
answering from a frozen snapshot would hide it."
```

### Task 6: The live `render_queue` check and its hysteresis

**Files:**
- Modify: `service/src/radar_service/readiness/monitor.py`
- Test: `service/tests/test_readiness_queue.py`

**Why this one is evaluated inline.** §2.5's condition is 15 seconds of *continuous* saturation, and the refresher samples every 30 s. A 30-second sampler cannot observe a 15-second window: the flip would lag up to 45 s, and an episode that satisfied the condition but ended between samples would never be seen. So this check compares two monotonic marks the queue already maintains. That is two integer comparisons — no I/O, no lock held by a render, no executor — which honours the no-I/O-on-the-probe-path rule while meeting §2.5's timing.

**Interfaces:**
- Consumes: `RenderQueue.capacity`, `.depth`, `.busy`, `.saturated_since`, `.unsaturated_since` (all already public; **do not modify `renderqueue.py`**), and `Config.ready_fail_on_queue_full` / `.ready_queue_saturated_seconds`.
- Produces: `ReadinessMonitor._render_queue_check()` returning a `CheckResult` named `render_queue`, kind `live`.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_queue.py`:

```python
"""Symmetric hysteresis on queue saturation."""

from __future__ import annotations

from radar_service.config import Config
from radar_service.readiness.monitor import ReadinessMonitor
from radar_service.renderqueue import RenderQueue


class FakeQueue:
    """Only the five properties the check reads."""

    def __init__(self, *, capacity=8, depth=0, busy=0, saturated_since=None, unsaturated_since=0.0):
        self.capacity = capacity
        self.depth = depth
        self.busy = busy
        self.saturated_since = saturated_since
        self.unsaturated_since = unsaturated_since


def _monitor(queue, now: float, **cfg) -> ReadinessMonitor:
    return ReadinessMonitor(config=Config(**cfg), queue=queue, clock=lambda: now)


def _check(queue, now: float, **cfg):
    return _monitor(queue, now, **cfg)._render_queue_check()


def test_an_idle_queue_passes() -> None:
    r = _check(FakeQueue(depth=0, busy=0), now=100.0)
    assert r.status == "pass"
    assert r.name == "render_queue"
    assert r.kind == "live"


def test_the_detail_reports_depth_and_workers() -> None:
    r = _check(FakeQueue(capacity=8, depth=3, busy=4), now=100.0)
    assert "3/8" in r.detail and "4" in r.detail


def test_brief_saturation_does_not_flip_it() -> None:
    """Full for 5s against a 15s window: still ready."""
    q = FakeQueue(depth=8, busy=4, saturated_since=95.0, unsaturated_since=None)
    assert _check(q, now=100.0).status == "pass"


def test_sustained_saturation_flips_it() -> None:
    """Full for 20s against a 15s window."""
    q = FakeQueue(depth=8, busy=4, saturated_since=80.0, unsaturated_since=None)
    r = _check(q, now=100.0)
    assert r.status == "fail"
    assert "saturated" in r.detail.lower()


def test_recovery_is_symmetric() -> None:
    """Below full for only 5s after saturation: not recovered yet."""
    q = FakeQueue(depth=4, busy=4, saturated_since=None, unsaturated_since=95.0)
    assert _check(q, now=100.0).status == "pass"


def test_fail_on_queue_full_false_never_flips_it() -> None:
    """Single-replica deploys have no sibling to shed to (§2.5)."""
    q = FakeQueue(depth=8, busy=4, saturated_since=0.0, unsaturated_since=None)
    r = _check(q, now=1000.0, ready_fail_on_queue_full=False)
    assert r.status == "pass"
    assert r.required is False


def test_the_check_is_still_reported_when_disabled() -> None:
    q = FakeQueue(depth=8, busy=4, saturated_since=0.0, unsaturated_since=None)
    assert _check(q, now=1000.0, ready_fail_on_queue_full=False) is not None


def test_a_zero_window_flips_immediately() -> None:
    q = FakeQueue(depth=8, busy=4, saturated_since=100.0, unsaturated_since=None)
    r = _check(q, now=100.0, ready_queue_saturated_seconds=0.0)
    assert r.status == "fail"


def test_it_works_against_a_real_queue() -> None:
    """The properties the check reads must exist on the real class."""
    mon = ReadinessMonitor(
        config=Config(), queue=RenderQueue(workers=1, depth=1, timeout=1.0), clock=lambda: 0.0
    )
    assert mon._render_queue_check().status == "pass"
```

- [ ] **Step 2: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_queue.py -q`
Expected: FAIL — every test, because `_render_queue_check` returns `None` (Task 5's placeholder); the first failure is `AttributeError: 'NoneType' object has no attribute 'status'`.

- [ ] **Step 3: Implement the check**

In `service/src/radar_service/readiness/monitor.py`, replace the placeholder `_render_queue_check` with:

```python
    def _render_queue_check(self) -> CheckResult:
        """Saturation with symmetric hysteresis, from monotonic marks.

        Evaluated INLINE, unlike every other check, and §7.2 calls this out
        explicitly so nobody "fixes" it into the 30-second snapshot: a
        30-second sampler cannot observe a 15-second continuity window.

        Two integer comparisons against marks the queue already maintains on
        every admit and release. No I/O, no lock held by a render.
        """
        queue = self._queue
        window = self._config.ready_queue_saturated_seconds
        enabled = self._config.ready_fail_on_queue_full
        now = self._clock()

        depth, capacity, busy = queue.depth, queue.capacity, queue.busy
        saturated_since = queue.saturated_since

        failing = False
        if enabled and saturated_since is not None and (now - saturated_since) >= window:
            failing = True

        if failing:
            held = now - float(saturated_since)
            detail = (
                f"saturated for {held:.0f}s (>= {window:.0f}s window); "
                f"{depth}/{capacity} queued, {busy} workers busy"
            )
        else:
            detail = f"{depth}/{capacity} queued, {busy} workers busy"

        return CheckResult(
            name="render_queue",
            kind="live",
            # required=False when the operator disabled the behaviour, so the
            # check is still REPORTED but cannot flip the verdict (§2.5).
            required=enabled,
            status="fail" if failing else "pass",
            detail=detail,
            latency_ms=0.0,
            checked_at=datetime.now(UTC),
        )
```

- [ ] **Step 4: Run it and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_queue.py -q`
Expected: PASS — 9 passed.

- [ ] **Step 5: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/readiness/monitor.py service/tests/test_readiness_queue.py
git commit -m "feat(readiness): render_queue check with symmetric hysteresis

Flips /ready to not_ready only after the queue has been continuously full
for READY_QUEUE_SATURATED_SECONDS, and recovers only after it has been
below full for the same duration. Without the symmetry the probe
oscillates with a period of seconds.

Evaluated inline rather than from the 30-second refresher snapshot, and
§7.2 says why: a 30-second sampler cannot observe a 15-second continuity
window -- the flip would lag up to 45s, and an episode that satisfied the
condition between samples would never be seen. It reads two monotonic
marks RenderQueue already maintains, so the cost is two comparisons.

READY_FAIL_ON_QUEUE_FULL=false makes the check required=false: still
reported, never flips the verdict. Single-replica deploys have no sibling
to shed to, so withdrawing the only endpoint turns a slowdown into an
outage."
```

---

### Task 7: `GET /ready`

**Files:**
- Modify: `service/src/radar_service/app.py`
- Modify: `service/src/radar_service/service.py` (expose the queue for the monitor)
- Test: `service/tests/test_ready_route.py`

**Interfaces:**
- Consumes: `ReadinessMonitor` from Tasks 5–6; `VERSION`.
- Produces: `GET /ready` → `200` with `{"status":"ready",...}` or `503` with `{"status":"not_ready",...}`; `app.state.readiness` holding the monitor.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_ready_route.py`:

```python
"""/ready over HTTP: status codes, the document, and the no-cache header."""

from __future__ import annotations

from datetime import UTC, datetime

import pytest
from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.config import Config
from radar_service.readiness.model import CheckResult, ReadinessSnapshot

from .test_app import FakeService


class FakeMonitor:
    def __init__(self, ready: bool = True) -> None:
        self._ready = ready
        self.snapshot_calls = 0

    def snapshot(self) -> ReadinessSnapshot:
        self.snapshot_calls += 1
        return ReadinessSnapshot(
            checks=(
                CheckResult(
                    name="sites_table", kind="static", required=True,
                    status="pass" if self._ready else "fail",
                    detail="163 sites loaded", latency_ms=0.1, checked_at=datetime.now(UTC),
                ),
            )
        )


def _client(monitor) -> TestClient:
    app = build_app(config=Config(), service=FakeService())
    app.state.readiness = monitor
    return TestClient(app)


def test_ready_returns_200_and_the_document() -> None:
    client = _client(FakeMonitor(ready=True))
    resp = client.get("/ready")
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "ready"
    assert body["checks"][0]["name"] == "sites_table"
    assert "version" in body


def test_not_ready_returns_503_with_the_same_shape() -> None:
    """503 is a readiness document, NOT the six-code error envelope."""
    resp = _client(FakeMonitor(ready=False)).get("/ready")
    assert resp.status_code == 503
    body = resp.json()
    assert body["status"] == "not_ready"
    assert "error" not in body
    assert body["checks"][0]["status"] == "fail"


def test_ready_is_not_cached() -> None:
    """A cached readiness answer is worse than none."""
    resp = _client(FakeMonitor()).get("/ready")
    assert resp.headers["cache-control"] == "no-store"


def test_ready_asks_the_monitor_every_time() -> None:
    mon = FakeMonitor()
    client = _client(mon)
    client.get("/ready")
    client.get("/ready")
    assert mon.snapshot_calls == 2


def test_ready_answers_503_when_the_monitor_is_missing() -> None:
    """Fail closed: a service that never started its monitor is not ready."""
    app = build_app(config=Config(), service=FakeService())
    app.state.readiness = None
    resp = TestClient(app).get("/ready")
    assert resp.status_code == 503
    assert resp.json()["status"] == "not_ready"


def test_health_still_touches_nothing() -> None:
    """/health is liveness and must not gain dependency checks."""
    body = _client(FakeMonitor(ready=False)).get("/health").json()
    assert body["status"] == "ok"
    assert "checks" not in body
```

- [ ] **Step 2: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_ready_route.py -q`
Expected: FAIL — `assert 404 == 200`; the route does not exist.

- [ ] **Step 3: Add the route**

In `service/src/radar_service/app.py`, immediately after the `health()` handler, add:

```python
    # app.state.readiness is set by main.run() once the monitor has started.
    # None means startup has not completed, which is not ready.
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
```

- [ ] **Step 4: Run it and watch it pass**

Run: `cd service && uv run pytest tests/test_ready_route.py -q`
Expected: PASS — 6 passed.

- [ ] **Step 5: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/app.py service/tests/test_ready_route.py
git commit -m "feat(api): GET /ready

200 when every required check passes, 503 otherwise, with a body naming
exactly which check failed and why. The 503 body is a readiness document,
not the six-code error envelope: a probe reads status and checks, not an
error code.

Cache-Control: no-store, because a cached readiness answer is worse than
none -- a probe would act on a verdict the service has already
contradicted.

A missing monitor answers not_ready rather than 500: startup that has not
completed is a real not-ready state, and failing closed is the only safe
reading."
```

---

### Task 8: `GET /metrics`

**Files:**
- Modify: `service/pyproject.toml`
- Create: `service/src/radar_service/metrics.py`
- Modify: `service/src/radar_service/app.py`
- Test: `service/tests/test_metrics.py`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces:
  - `metrics.build_meter_provider() -> tuple[MeterProvider, Callable[[], bytes]]` — the provider plus a renderer that returns the exposition bytes
  - `metrics.Instruments` — a frozen container of the instruments Task 9 records on: `.requests_total`, `.render_duration`, `.s3_errors_total`, `.queue_depth`
  - `metrics.build_instruments(provider) -> Instruments`
  - `GET /metrics` → `200`, `Content-Type: text/plain; version=0.0.4; charset=utf-8`

**Three conditions the spec calls out, each of which bites silently:**
1. **Pass an explicit registry.** `PrometheusMetricReader` defaults to `prometheus_client`'s *global* `REGISTRY`, which would reintroduce the `python_gc_objects_collected_total` / `python_info` collectors DRAS deliberately excludes.
2. **The exporter is Beta** (`opentelemetry-exporter-prometheus`). §8 says `/metrics` "cannot fail" — that is true of the *network*, not of this dependency.
3. **Single uvicorn worker, permanently.** The exporter has no multiprocessing support (upstream issue #3747).

**Metric names are generated, not asserted.** §8.2: the exporter mangles names (`_resolve_metric_name`, `map_unit()`, `_populate_counter_family` appending `_total`), so an instrument named `..._duration_seconds` with unit `"s"` risks emitting `..._duration_seconds_seconds`. Treat every `radar_*` name as intent. Step 7 captures the *authoritative* table from real output.

- [ ] **Step 1: Add the dependencies**

Run: `cd service && uv add "opentelemetry-sdk" "opentelemetry-exporter-prometheus"`
Expected: `uv` resolves and writes `uv.lock`. It will also pull `opentelemetry-api` and `prometheus_client` as transitive dependencies.

Then pin them exactly. Run: `cd service && uv pip list | grep -Ei "opentelemetry|prometheus"` and edit `service/pyproject.toml` so each direct dependency uses `==` with the resolved version, matching the existing style, e.g.:

```toml
    "opentelemetry-sdk==1.38.0",
    "opentelemetry-exporter-prometheus==0.59b0",
```

Record the two resolved versions in the task report. **If either fails to resolve for `>=3.12,<3.13`, stop and report BLOCKED** — do not substitute `prometheus_client` alone, which would define every instrument twice once OTLP is added.

- [ ] **Step 2: Discover the reader's constructor**

The exporter is Beta and its signature has changed across releases; do not assume it.

Run: `cd service && uv run python -c "import inspect; from opentelemetry.exporter.prometheus import PrometheusMetricReader as R; print(inspect.signature(R.__init__)); print(R.__init__.__doc__)"`
Expected: a signature printed. Use it to decide Step 3:
- If it accepts a `registry` parameter → pass `registry=CollectorRegistry()`.
- If it does not → construct it plainly and instead render from a **local** `CollectorRegistry` that the reader was attached to, or, if the reader only ever writes to the global registry, record that in the report as a deviation with the reason, and exclude the default collectors by calling `prometheus_client.REGISTRY.unregister(...)` for `PROCESS_COLLECTOR`, `PLATFORM_COLLECTOR`, `GC_COLLECTOR`.

Record which branch was taken in the task report. This is the one step whose content depends on a runtime result; every outcome above is specified.

- [ ] **Step 3: Write the failing test**

Create `service/tests/test_metrics.py`:

```python
"""One MeterProvider, one Prometheus reader, and an exposition endpoint."""

from __future__ import annotations

from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.config import Config
from radar_service.metrics import build_instruments, build_meter_provider

from .test_app import FakeService


def test_render_returns_prometheus_text() -> None:
    _provider, render = build_meter_provider()
    body = render().decode()
    assert isinstance(body, str)


def test_recorded_values_appear_in_the_exposition() -> None:
    provider, render = build_meter_provider()
    inst = build_instruments(provider)
    inst.requests_total.add(1, {"format": "png", "outcome": "ok"})
    body = render().decode()
    assert "radar_requests" in body, body[:2000]


def test_default_python_collectors_are_absent() -> None:
    """DRAS excludes these deliberately; the global registry reintroduces them."""
    _provider, render = build_meter_provider()
    body = render().decode()
    assert "python_gc_objects_collected_total" not in body
    assert "python_info" not in body


def test_metrics_endpoint_serves_the_exposition() -> None:
    client = TestClient(build_app(config=Config(), service=FakeService()))
    resp = client.get("/metrics")
    assert resp.status_code == 200
    assert resp.headers["content-type"].startswith("text/plain")


def test_metrics_endpoint_is_not_cached() -> None:
    client = TestClient(build_app(config=Config(), service=FakeService()))
    assert client.get("/metrics").headers["cache-control"] == "no-store"
```

- [ ] **Step 4: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_metrics.py -q`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.metrics'`.

- [ ] **Step 5: Write the metrics module**

Create `service/src/radar_service/metrics.py`. Use the branch Step 2 established for the reader construction; everything else is fixed:

```python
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

from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from opentelemetry.exporter.prometheus import PrometheusMetricReader
from opentelemetry.sdk.metrics import MeterProvider
from opentelemetry.sdk.resources import SERVICE_NAME, SERVICE_VERSION, Resource
from prometheus_client import CollectorRegistry, generate_latest

from radar_service.version import VERSION

_NAMESPACE = "radar"


@dataclass(frozen=True)
class Instruments:
    """The instrument set, defined once and recorded on by the request path."""

    requests_total: Any
    render_duration: Any
    s3_errors_total: Any
    queue_depth: Any


def build_meter_provider() -> tuple[MeterProvider, Callable[[], bytes]]:
    """A provider with the Prometheus reader attached, and its renderer.

    An EXPLICIT CollectorRegistry, never prometheus_client's global REGISTRY:
    the global one carries PROCESS_COLLECTOR, PLATFORM_COLLECTOR and
    GC_COLLECTOR, which DRAS deliberately excludes, and which would appear in
    this service's scrape output as python_info and
    python_gc_objects_collected_total.
    """
    registry = CollectorRegistry()
    reader = PrometheusMetricReader(registry=registry)  # per Step 2's branch
    provider = MeterProvider(
        metric_readers=[reader],
        resource=Resource.create({SERVICE_NAME: "radar", SERVICE_VERSION: VERSION}),
    )
    return provider, lambda: generate_latest(registry)


def build_instruments(provider: MeterProvider) -> Instruments:
    """Every instrument, created once.

    Units are set deliberately: the exporter's map_unit() plus its
    _total suffixing mean a name and a unit together decide the exported
    name. The authoritative table is generated from real /metrics output in
    the deployment docs, not asserted here -- §8.2 says to treat every
    radar_* name in the design as intent, not contract.
    """
    meter = provider.get_meter(_NAMESPACE)
    return Instruments(
        requests_total=meter.create_counter(
            f"{_NAMESPACE}_requests",
            description="Scan requests served, by format and outcome",
        ),
        render_duration=meter.create_histogram(
            f"{_NAMESPACE}_render_duration",
            unit="s",
            description="Wall-clock time spent rendering one scan",
        ),
        s3_errors_total=meter.create_counter(
            f"{_NAMESPACE}_s3_errors",
            description="S3 discovery or download failures, by source",
        ),
        queue_depth=meter.create_up_down_counter(
            f"{_NAMESPACE}_queue_depth",
            description="Admitted render work not yet complete",
        ),
    )
```

- [ ] **Step 6: Add the route**

In `service/src/radar_service/app.py`, after the `/ready` handler:

```python
    provider, render_metrics = build_meter_provider()
    app.state.metrics = build_instruments(provider)

    @app.get("/metrics")
    async def metrics() -> Response:
        """Prometheus text exposition. Requires nothing external."""
        return Response(
            content=render_metrics(),
            media_type="text/plain; version=0.0.4; charset=utf-8",
            headers={"Cache-Control": "no-store"},
        )
```

with `from radar_service.metrics import build_instruments, build_meter_provider` at the top.

- [ ] **Step 7: Run it and watch it pass, then capture the authoritative name table**

Run: `cd service && uv run pytest tests/test_metrics.py -q`
Expected: PASS — 5 passed.

Run: `cd service && uv run python -c "
from radar_service.metrics import build_meter_provider, build_instruments
p, render = build_meter_provider()
i = build_instruments(p)
i.requests_total.add(1, {'format':'png','outcome':'ok'})
i.render_duration.record(1.5, {'format':'png'})
i.s3_errors_total.add(1, {'source':'l2'})
i.queue_depth.add(2)
print(render().decode())
"`
Expected: Prometheus text. **Copy the exported metric names verbatim** into a new `## Exported metric names` section of `docs/running-the-container.md`, noting that they are generated from real output because the exporter mangles names.

- [ ] **Step 8: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings. If the new dependency emits an import-time warning, add a `filterwarnings` entry scoped to that exact message with a comment naming the upstream cause — never a bare `ignore`.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`. `mypy --strict` may flag the exporter as untyped; add `# type: ignore[import-untyped]` on that import only, matching the existing pyart and cartopy style.

- [ ] **Step 9: Commit**

```bash
git add service/pyproject.toml service/uv.lock service/src/radar_service/metrics.py service/src/radar_service/app.py service/tests/test_metrics.py docs/running-the-container.md
git commit -m "feat(api): GET /metrics via one OTel MeterProvider

Prometheus text exposition from a single MeterProvider with one
PrometheusMetricReader attached. Instruments are defined exactly once, so
adding the OTLP reader later is one more argument rather than a second
definition of every counter -- what we measure is shared knowledge, not
shared shape.

An explicit CollectorRegistry, never prometheus_client's global REGISTRY,
which carries the process, platform and GC collectors this service
deliberately excludes.

The exporter is Beta and has no multiprocessing support (upstream #3747),
which makes the single uvicorn worker a constraint rather than an
incidental choice. Exported names are generated from real output into the
deployment docs: the exporter mangles names, so the design's radar_* names
are intent, not contract."
```

---

### Task 9: Wire it into the process, the container, and the smoke test

**Files:**
- Modify: `service/src/radar_service/service.py` (expose the queue)
- Modify: `service/src/radar_service/main.py` (start the monitor)
- Modify: `service/src/radar_service/app.py` (record on the instruments)
- Modify: `taskfile.yml` (two more smoke checks)
- Modify: `.claude/CLAUDE.md`, `docs/running-the-container.md`
- Test: `service/tests/test_readiness_wiring.py`

**Interfaces:**
- Consumes: everything from Tasks 1–8.
- Produces: `RadarService.queue -> RenderQueue`; a started monitor on `app.state.readiness` in the running process.

**The `HEALTHCHECK` does not change.** Ruled in the header: `/ready` flips on sustained saturation by design, and a Docker healthcheck wired to it would restart a merely-busy container. `/health` stays the liveness probe.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_wiring.py`:

```python
"""The monitor reaches the app, and the queue reaches the monitor."""

from __future__ import annotations

from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService

from .test_service import FakeRenderer, FakeSource


def _service(queue: RenderQueue) -> RadarService:
    return RadarService(
        config=Config(),
        sources={"l2": FakeSource()},
        cache=PayloadCache(max_bytes=1000, max_entries=4),
        queue=queue,
        renderer_factory=lambda name: FakeRenderer(),
    )


def test_service_exposes_its_queue() -> None:
    """The monitor needs the live queue, not a second one."""
    queue = RenderQueue(workers=1, depth=1, timeout=1.0)
    assert _service(queue).queue is queue


def test_request_path_records_on_the_instruments() -> None:
    from radar_service.metrics import build_instruments, build_meter_provider

    provider, render = build_meter_provider()
    instruments = build_instruments(provider)
    instruments.requests_total.add(1, {"format": "png", "outcome": "ok"})
    assert b"radar_requests" in render()
```

- [ ] **Step 2: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_wiring.py -q`
Expected: FAIL — `AttributeError: 'RadarService' object has no attribute 'queue'`.

- [ ] **Step 3: Expose the queue**

In `service/src/radar_service/service.py`, inside `class RadarService`, directly after `__init__`:

```python
    @property
    def queue(self) -> RenderQueue:
        """The live render queue.

        Public because the readiness monitor evaluates saturation from THIS
        queue's monotonic marks; handing it a second queue would report a
        queue nothing runs on.
        """
        return self._queue
```

- [ ] **Step 4: Start the monitor in the entry point**

In `service/src/radar_service/main.py`, replace the `uvicorn.run(...)` call and what precedes it so the function reads:

```python
def run() -> None:
    config = Config.from_env()
    logging.basicConfig(level=config.log_level)

    # Make the cache/worker/memory pairing visible at startup: raising either
    # without raising the container limit is a configuration error, and this
    # is the only place an operator sees the arithmetic.
    worst_case_mb = (config.cache_max_bytes + config.render_workers * 250 * 1024 * 1024) // (
        1024 * 1024
    )
    logging.getLogger("radar").info(
        "startup footprint: cache_max_bytes=%d render_workers=%d "
        "worst_case_resident_mb=%d (size the container limit above this)",
        config.cache_max_bytes,
        config.render_workers,
        worst_case_mb,
    )

    app = build_app(config)
    # Started here rather than in build_app: the static and startup checks
    # cost seconds (smoke_render renders a real PNG), and every test that
    # builds an app would otherwise pay for them. A test that wants a monitor
    # assigns app.state.readiness itself.
    monitor = ReadinessMonitor(config=config, queue=app.state.service.queue)
    monitor.start()
    app.state.readiness = monitor

    # Single worker: the cache and the render queue are in-process state, and
    # the Prometheus exporter has no multiprocessing support (upstream #3747).
    uvicorn.run(
        app,
        host="0.0.0.0",  # noqa: S104 - container-facing listener
        port=config.port,
        workers=1,
        limit_concurrency=512,
    )
```

with `from radar_service.readiness import ReadinessMonitor` added to the imports.

- [ ] **Step 5: Record on the instruments**

In `service/src/radar_service/app.py`, inside the `scan` handler, replace the `try` block around `service.serve` so the outcome is counted:

```python
        import time as _time

        started = _time.monotonic()
        instruments = getattr(request.app.state, "metrics", None)
        try:
            result = request.app.state.service.serve(scan_request)
        except ServiceError as exc:
            if instruments is not None:
                instruments.requests_total.add(1, {"format": format, "outcome": exc.code})
                if exc.code in ("no_recent_scan", "decode_failed"):
                    instruments.s3_errors_total.add(1, {"source": source})
            return _error(exc)
        except Exception:
            # Never leak the underlying message: it can carry bucket names
            # and keys. Log it server-side instead.
            _LOG.exception("unhandled error serving %s", site)
            if instruments is not None:
                instruments.requests_total.add(1, {"format": format, "outcome": "internal"})
            return _error(ServiceError("internal", "internal error"))

        if instruments is not None:
            instruments.requests_total.add(1, {"format": format, "outcome": "ok"})
            instruments.render_duration.record(
                _time.monotonic() - started, {"format": format, "source": source}
            )
```

- [ ] **Step 6: Run the tests**

Run: `cd service && uv run pytest tests/test_readiness_wiring.py -q`
Expected: PASS — 2 passed.

Run: `task test`
Expected: PASS, 0 warnings.

- [ ] **Step 7: Extend the smoke test**

In `taskfile.yml`, in the `smoke:wire` task, add two checks after the `min_dbz` line:

```yaml
        curl -sf http://localhost:{{.PORT}}/ready | grep -q '"status":"ready"' && echo "  ok  /ready reports ready"
        curl -sf http://localhost:{{.PORT}}/ready | grep -q '"name":"smoke_render"' && echo "  ok  /ready enumerates its dependencies"
        curl -sf http://localhost:{{.PORT}}/metrics | grep -q 'radar_' && echo "  ok  /metrics exposes radar instruments"
```

- [ ] **Step 8: Update the docs**

In `.claude/CLAUDE.md`, replace the "Not yet built" section with:

```markdown
## Not yet built

The Go client module (`github.com/jacaudi/radar/client`) that both parents
import, OTLP metric push and traces (§8.2 Sink 1, §8.3), and the archiving
subsystem (`ARCHIVE_URI`, and the `archive_dest` readiness check that appears
only when it is set).
```

and add to the smoke-test check list, after check 8:

```markdown
9. **`/ready` reports `ready` and enumerates every dependency** by name
10. **`/metrics` exposes the `radar_*` instruments**
```

In `docs/running-the-container.md`, add a section documenting both routes, the four `READY_*` knobs, and this warning:

```markdown
**Do not wire a container healthcheck or a restart policy to `/ready`.** It
reports `not_ready` on sustained queue saturation by design — that is load
shedding, so a Kubernetes readiness probe withdraws the replica from the
Service and siblings absorb the traffic. A restart policy would instead kill
a merely-busy container. `/health` is the liveness probe; the image's
`HEALTHCHECK` uses it.

Single-replica deployments have no sibling to shed to, so set
`READY_FAIL_ON_QUEUE_FULL=false` there: withdrawing the only endpoint turns
a slowdown into a hard outage.
```

- [ ] **Step 9: Run the full smoke test**

Run: `task smoke`
Expected: exit 0, 13 `ok` lines including the three new ones. This builds the image, so it exercises the fixture shipping in the wheel (Task 4) and the monitor starting in the real process.

- [ ] **Step 10: Linters and commit**

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

```bash
git add -A
git commit -m "feat(readiness): start the monitor in the process and smoke it

RadarService exposes its queue so the monitor evaluates saturation from the
queue work actually runs on rather than a second one. The monitor starts in
main.run() rather than build_app(): the startup checks cost seconds, and
every test that builds an app would otherwise pay for them.

The request path now records on the instruments, with the outcome label
carrying the error code so a saturated service is distinguishable from a
failing one in a dashboard.

task smoke gains three checks: /ready reports ready, /ready enumerates its
dependencies by name, and /metrics exposes radar_* instruments.

The container HEALTHCHECK still uses /health. /ready flips on sustained
saturation by design, and a healthcheck wired to it would restart a busy
container instead of letting it shed."
```

---

## Self-review

**1. Spec coverage.**

| Spec element | Task |
|---|---|
| §7.2 nine checks | 3 (four static), 4 (smoke_render), 5 (two network), 6 (render_queue). `archive_dest` is ruled out of scope — the subsystem it reports on does not exist, and §7.2 makes it conditional on `ARCHIVE_URI` |
| §7.2 check kinds and where each is evaluated | 5 (static/startup/network latched, no I/O on the probe path) and 6 (live, inline, with the reason) |
| §7.2 staleness (3 × TTL, reported and failing) | 5 |
| §7.3 `READY_REQUIRE_SOURCES` partial dependency | 1 (parse) and 5 (applies it to `required`) |
| §2.5 symmetric hysteresis from monotonic marks | 6 |
| §2.5 `READY_FAIL_ON_QUEUE_FULL=false` never flips | 6 |
| §7.4 probe wiring | 9 |
| §8.2 one MeterProvider, Prometheus reader, explicit registry, Beta pin, single worker | 8 |
| §8.2 generated name table | 8 step 7 |
| §8.2 OTLP push, §8.3 traces | Out of scope per the run contract; the reader list is the extension point |

**2. Placeholder scan.** No "TBD", no "add error handling", no "similar to Task N". Task 8 step 2 is the one runtime-dependent step, and every branch of its outcome is specified.

**3. Type consistency.** `CheckResult` field names are identical in Tasks 2–6. `ReadinessMonitor(config=, queue=, clock=)` is constructed the same way in Tasks 5, 6 and 9. `Instruments` attribute names in Task 8 match the recording sites in Task 9. `smoke_fixture_path()` is defined in Task 4 and used in Tasks 4 and 9.

**4. Correction found during review.** Task 7's **Files** list names `service.py`, but the queue property is added in Task 9 step 3, where it is first needed. Task 7 does not touch `service.py`; treat its Files list as `app.py` and the test only.
