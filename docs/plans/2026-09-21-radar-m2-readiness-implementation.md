# radar M2: readiness and metrics — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship `GET /ready` — readiness that names every upstream dependency and its failure — and `GET /metrics` in Prometheus text exposition, so the service can run under Kubernetes probes and be scraped.

**Architecture:** A `readiness` package owns a snapshot of named checks refreshed by a background task; the `/ready` handler reads that snapshot and evaluates exactly one check inline (`render_queue`, which needs 15-second timing a 30-second sampler cannot see). Metrics come from one OpenTelemetry `MeterProvider` with a single `PrometheusMetricReader` attached, so instruments are defined once and an OTLP reader is additive later.

**Tech Stack:** Python 3.12, FastAPI, uvicorn (single worker), boto3 (UNSIGNED), OpenTelemetry SDK + `opentelemetry-exporter-prometheus` + `prometheus_client`.

**Spec:** docs/designs/2026-09-18-radar-service-design.md (§2.5, §7.2, §7.3, §7.4, §7.6, §8.2)

**Run contract:**
- Integration when the branch is done: **(a) merge locally into the base branch**, then remove the worktree. Executed by `superpowers:finishing-a-development-branch` in the workflow's Phase 5, **not** by a task in this plan.
- Base branch: `main`
- Remote and forge: **none — this repository has no `origin` remote**; option (b) is unavailable and no push may be attempted
- Repository the user owns: yes (`github.com/jacaudi/radar`), but with no remote configured
- Direct push to the base branch: **never**
- Branch name: `feat/radar-m2-readiness`; worktree at `.worktrees/feat-radar-m2-readiness`
- Sanctioned test command: `task test`
- Sanctioned environment: host toolchain (no `.devcontainer/`)
- New dependencies: **allowed, pinned** — `opentelemetry-sdk`, `opentelemetry-exporter-prometheus`, **`prometheus_client`** (`metrics.py` imports `CollectorRegistry` and `generate_latest` from it) and **`opentelemetry-api`** (Task 9 imports `CallbackOptions` and `Observation` from `opentelemetry.metrics`, which that distribution owns — not the SDK). One rule, applied to all four: a module this codebase imports directly is a declared, pinned dependency, never a transitive one. No others.
- Boundaries: 8 hours wall clock; dispatch cap `6 × tasks + 6`; 2 hours without a task completing
- Worktree after merge: remove it

## Global Constraints

Copied from the spec and from the repo's `.claude/CLAUDE.md`. Every task's requirements implicitly include this section.

1. **Fail fast on bad config.** `Config.from_env()` runs before `uvicorn.run()` and raises `ValueError` naming the variable. UNSET falls back to the default; SET-BUT-BLANK is an error. Every new knob reuses the existing `str_env` / `int_env` / `float_env` / `bool_env` helpers where one fits. A value shape none of them covers gets a new module-level parser following `_levels_env`'s precedent (`config.py:184`) — never a bespoke rule inside `from_env`, and never a second copy of the UNSET/BLANK logic.
2. **No check performs I/O on a probe request.** `static`, `startup` and `network` results are read from the refresher's latest snapshot. `render_queue` is the single deliberate exception and reads only in-process integers and monotonic timestamps — no I/O, no lock held by a render, no executor.
3. **Single uvicorn worker, permanently.** `opentelemetry-exporter-prometheus` has no multiprocessing support (upstream issue #3747), and the cache and render queue are already in-process state.
4. **`MPLBACKEND` is set in `radar_service/__init__.py` and nowhere else.**
5. **Pristine test output.** `task test` passes with 0 warnings. `filterwarnings` entries stay scoped to exact upstream messages. Never add a bare `ignore`, never `filterwarnings = ["error"]`.
6. **TDD.** Every task writes the failing test first, shows the failing output, and the test must fail *for the reason the task exists* — a test that would pass against the previous commit is not a gate.
7. **`version` is the field name everywhere** in `/health` and `/ready`.
8. **Every error body is `{"error": <code>, "detail": <text>}`** with a code from the closed set of six. `/ready` returning 503 is NOT an error envelope — it is a readiness document with `"status": "not_ready"`, per §7.2.
9. **`mypy --strict` clean on `src`; `ruff check` and `ruff format --check` clean on `service/` and `tools/`.** `ruff`'s enabled rule set is `["E","W","F","I","B","C4","UP","S","RUF"]` (`service/pyproject.toml:83`). **`RUF100` is enabled**, so a `# noqa` naming a rule outside that list is itself an error. Never write `# noqa: BLE001`, `# noqa: PLW2901`, or any other non-enabled code.
10. **Pin every new dependency to an exact version** in `service/pyproject.toml`, matching the existing `==` style.
11. **Third-party imports without stubs carry `# type: ignore[import-untyped]`**, matching `sources/level3.py:19` (`boto3`, `botocore`, `pyart`, `cartopy`). `prometheus_client` ships `py.typed` and needs none.
12. **A wall clock never drives a TTL or an age comparison.** `service.py:76-80` states the rule: an NTP step backwards would extend every entry. Use `time.monotonic()` through the injected `clock` seam.

## Rulings already made (do not relitigate)

| Ruling | Why | Cost if wrong |
|---|---|---|
| The container `HEALTHCHECK` stays on `/health`, not `/ready` | `/ready` flips to `not_ready` on sustained queue saturation by design; a Docker healthcheck wired to it would restart a merely-busy container under load | A saturated container restarts instead of shedding, turning a slowdown into an outage |
| `mpl_configdir` checks `os.environ["MPLCONFIGDIR"]`, not the literal `/tmp/matplotlib` the spec names | Containerization moved it to `/opt/share/matplotlib` (mode 1777), verified in the Dockerfile. The spec predates that | The check tests a path the process does not use |
| `archive_dest` is NOT implemented | `ARCHIVE_URI` and the archiving subsystem do not exist. §7.2 makes the check conditional on that variable, so its absence is spec-conformant | None; it is additive later |
| OTLP push and traces (§8.2 Sink 1, §8.3) are out of scope | The run contract scopes M2 to `/ready` plus the Prometheus reader | Adding the second reader later is one `MeterProvider` argument |
| §7.6's under-load probe test is out of scope | It belongs to §9's test plan, needs a load harness this branch does not build, and gates nothing here | Probe starvation under load stays unverified; §7.6's six mechanisms are design-level and unchanged by this branch |
| `RenderQueue` is NOT modified | `capacity`, `depth`, `busy`, `saturated_since` and `unsaturated_since` already exist and are maintained on every admit and release | — |
| §7.4's `radar_render_queue_wait_seconds` histogram is NOT implemented | The wait duration is only observable inside `RenderQueue.submit()`, between admit and start, and this branch does not modify `RenderQueue`. The five gauges §7.4 also names are all derivable from existing state and ARE implemented | Queue wait time stays unmeasured; adding it later is one histogram plus one `record()` call inside `submit()` |
| `render_queue`'s detail reads `"{depth}/{capacity} queued"` where `capacity` is `workers + depth` (`renderqueue.py:51`), not §7.2's example `"3/8 queued, 4/4 workers busy"` | Same ruling: the denominator is what the unmodified queue exposes. At defaults it reads `0/12`, not `0/8` | An operator comparing the document to §7.2's example sees a different denominator; the deployment doc states it, and `radar_render_queue_capacity` carries the same semantics |
| `render_queue`'s failing detail is `"saturated for 20s (>= 15s window); 8/8 queued, 0 workers busy"`, not §2.5's `"queue_full"` | §2.5's one-word detail says only that the check failed, which its `status` already says. The window that actually held and the depth at the time are what an operator needs at 3am, and §7.2 asks every detail to be actionable | A reader diffing the document against §2.5's example sees a longer string; nothing consumes the detail programmatically |
| `check_smoke_render` runs OUTSIDE the bounded render pool | It runs once, on the readiness thread, before the pool is doing anything on a cold start. Routing it through `RenderQueue` would make bootstrap contend with real traffic for a worker slot, and `main.run()` starts the monitor before the first request | Two costs. **Memory:** the bootstrap-window worst case is `RENDER_WORKERS + 1` concurrent renders, so `main.py`'s `worst_case_resident_mb` log understates peak by roughly one render (~250 MB per design §2.4) for that window; §2.4's 2Gi has the headroom, but a deployment tuned to the logged figure is tight for ~60 s. **Concurrency:** `renderers/png.py:85,254` and `renderers/geojson.py:80,112` use `matplotlib.pyplot`, whose `Gcf` figure manager is global and not thread-safe, and until now every pyplot call was inside `RenderQueue`. This is a +1 on a hazard the pool already accepts at 4 concurrent renders, not a new class — but the readiness thread is the first pyplot user the pool does not bound. Making it airtight means `matplotlib.figure.Figure` instead of `plt.figure` in the renderers, which is a renderer change and out of M2's scope |
| `atexit.register(monitor.stop)` is accepted despite `stop()`'s 10s join | The thread is a daemon, so this only shortens shutdown; the join is immediate unless the refresher is mid-S3 call (≤5s) or mid-bootstrap | Worst case adds 10s to a shutdown budget `.claude/CLAUDE.md` already documents as ~48s against a 60s grace period: 58s, inside it but with little margin |
| Startup checks run on the background thread, not before `uvicorn.run()` | §7.4: "Py-ART and cartopy imports plus the smoke render take tens of seconds, deployments need a **startup probe** on `/ready` with a generous failure threshold". Binding the listener first and reporting `not_ready` until the checks latch is exactly that contract. The monitor carries a `_bootstrapped` flag for this: `app.state.readiness` is assigned before the thread latches anything, so "no checks yet" has to be a stated failing check rather than an inferred absence (Task 5) | Blocking the bind would exceed `task smoke`'s 30s health wait and any startup probe tuned for a fast bind |

## Failure and rollback behaviour

Applies to every task; no task repeats it.

- **`task test` goes red mid-task** and the failure is in code this task wrote: fix forward. If the failure is in a test this task did not touch, the task has broken something out of scope — `git restore` the working tree to the task's starting commit and re-approach.
- **`task lint` fails:** fix forward. `ruff check --fix` and `ruff format` are safe to run; `--unsafe-fixes` is not.
- **A step's `Expected:` does not match and the step has no stated branch for that outcome:** stop and report `BLOCKED` with the actual output. Do not improvise.
- **Task 4's `git mv` needs undoing:** `git mv service/src/radar_service/fixtures/smoke_l3.nids service/tests/fixtures/TLX_N0B.nids` and revert the import edits; nothing else in that task has side effects.
- **Task 8's dependency resolution fails:** report `BLOCKED`. Never substitute `prometheus_client` alone as the metrics backend — that would define every instrument twice once OTLP is added.
- **Every task ends in a commit.** A task that cannot reach its commit leaves the worktree dirty; the next task must not start until it is clean.

## Test-count checkpoints

Baseline is **294** (`uv run pytest --collect-only -q`). Each task's suite run expects the running total below. A *lower* number means a test was lost and is a stop; a higher one means extra tests were added and should be explained in the report.

| After task | Tests added | Total |
|---|---|---|
| 1 | 10 | 304 |
| 2 | 8 | 312 |
| 3 | 10 | 322 |
| 4 | 3 | 325 |
| 5 | 13 | 338 |
| 6 | 11 | 349 |
| 7 | 6 | 355 |
| 8 | 5 | 360 |
| 9 | 5 | 365 |

Each "tests added" figure is the count of `def test_` in that task's test
block in this document. They agree with every task's per-file `Expected:`
line by construction; where a task's step states a number, it is copied from
this table rather than counted again.

## File structure

| File | Responsibility |
|---|---|
| `service/src/radar_service/readiness/__init__.py` | Public surface: `CheckResult`, `ReadinessSnapshot`, `ReadinessMonitor` |
| `service/src/radar_service/readiness/model.py` | `CheckResult` and `ReadinessSnapshot` dataclasses and their JSON shape |
| `service/src/radar_service/readiness/checks.py` | The individual check functions: static, startup, network |
| `service/src/radar_service/readiness/monitor.py` | `ReadinessMonitor`: startup evaluation, the background refresher, the snapshot, the latched queue verdict, and metric export |
| `service/src/radar_service/metrics.py` | The `MeterProvider`, its single `PrometheusMetricReader`, the instrument set, and the exposition renderer |
| `service/src/radar_service/app.py` | `GET /ready` and `GET /metrics` routes; request-path instrumentation |
| `service/src/radar_service/config.py` | The four `READY_*` knobs |
| `service/tests/test_readiness_*.py`, `test_metrics.py` | Tests per task |

---

### Task 1: The four `READY_*` config knobs

**Kind:** additive (new fields on an existing dataclass; no existing behaviour is rewritten)

**Files:**
- Modify: `service/src/radar_service/config.py`
- Test: `service/tests/test_config.py`

**Interfaces:**
- Consumes: the existing `str_env`, `int_env`, `float_env`, `bool_env` helpers and the `blank()` rule in `config.py`; `_levels_env` (`config.py:184`) as the precedent for a new parser.
- Produces: `Config.ready_require_sources: frozenset[str]`, `Config.ready_cache_seconds: int`, `Config.ready_fail_on_queue_full: bool`, `Config.ready_queue_saturated_seconds: float`.

- [ ] **Step 1: Write the failing tests**

Append to `service/tests/test_config.py` (the file already imports `pytest` and `Config`):

```python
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
Expected: FAIL — 10 failures, the first being `AttributeError: 'Config' object has no attribute 'ready_require_sources'`.

- [ ] **Step 3: Add the constants**

In `service/src/radar_service/config.py`, beside the other `_DEFAULT_*` constants:

```python
# Kept as a literal rather than imported from radar_service.sources. Two
# reasons, and the first is decisive: sources/__init__.py:5 does
# `from radar_service.config import Config`, so importing the registry here is
# a CIRCULAR import, not merely an expensive one. Second, config.py is
# imported by renderers/style.py and by main.py before anything touches a
# source, and the registry pulls pyart, cartopy and matplotlib into that path.
# The duplication is guarded by a test (Step 1) that imports both from the
# test module, where no cycle applies.
_VALID_SOURCES = frozenset({"l2", "l3"})
# The same set: requiring every configured source is the safe default, and
# writing the literal twice would let the two drift.
_DEFAULT_READY_REQUIRE_SOURCES = _VALID_SOURCES
_DEFAULT_READY_CACHE_SECONDS = 30
_DEFAULT_READY_FAIL_ON_QUEUE_FULL = True
# Hysteresis window, in BOTH directions: the queue must be continuously full
# for this long to flip /ready, and continuously below full for the same
# duration to recover. Without symmetry the probe oscillates with a period of
# seconds. 0 is legal and means "flip immediately".
_DEFAULT_READY_QUEUE_SATURATED_SECONDS = 15.0
```

- [ ] **Step 4: Add the source-list parser**

A comma-separated allowlist is a shape none of `str_env`/`int_env`/`float_env`/`bool_env` covers, so it gets a module-level parser following `_levels_env`'s precedent (Global Constraint 1). Add it directly after `_levels_env`:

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

Inside the `return cls(...)` call, after `geojson_min_dbz=geojson_min_dbz,`:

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
Expected: PASS — every test in the file.

- [ ] **Step 9: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, **304 passed**.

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

An empty READY_REQUIRE_SOURCES is rejected rather than read as 'require
nothing': that would report ready with every bucket unreachable."
```

---

### Task 2: The check result model

**Kind:** additive (new package)

**Files:**
- Create: `service/src/radar_service/readiness/__init__.py`
- Create: `service/src/radar_service/readiness/model.py`
- Test: `service/tests/test_readiness_model.py`

**Interfaces:**
- Consumes: `radar_service.model.iso_z` (`model.py:90`).
- Produces:
  - `CheckKind = Literal["static", "startup", "network", "live"]`
  - `CheckResult(name, kind, required, status, detail, latency_ms, checked_at, stale=False)` with `.passing() -> bool` and `.to_dict() -> dict[str, Any]`
  - `ReadinessSnapshot(checks: tuple[CheckResult, ...])` with `.is_ready() -> bool` and `.to_dict(version: str) -> dict[str, Any]`

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_model.py`:

```python
"""The /ready document's shape is a wire contract; pin it."""

from __future__ import annotations

from datetime import UTC, datetime
from typing import Any

from radar_service.readiness.model import CheckResult, ReadinessSnapshot

WHEN = datetime(2026, 9, 18, 14, 31, 2, tzinfo=UTC)


def _check(name: str, status: str = "pass", required: bool = True, **kw: Any) -> CheckResult:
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
    assert _check("s3_l2", kind="network", stale=True).to_dict()["stale"] is True


def test_snapshot_is_ready_when_every_required_check_passes() -> None:
    snap = ReadinessSnapshot(checks=(_check("a"), _check("b")))
    assert snap.is_ready() is True
    assert snap.to_dict("1.4.0")["status"] == "ready"


def test_a_failed_required_check_makes_it_not_ready() -> None:
    snap = ReadinessSnapshot(checks=(_check("a"), _check("b", status="fail")))
    assert snap.is_ready() is False
    assert snap.to_dict("1.4.0")["status"] == "not_ready"


def test_a_failed_optional_check_does_not() -> None:
    """§7.3: a non-required check still runs and is still reported."""
    snap = ReadinessSnapshot(checks=(_check("a"), _check("s3_l3", status="fail", required=False)))
    assert snap.is_ready() is True
    assert "s3_l3" in [c["name"] for c in snap.to_dict("1.4.0")["checks"]]


def test_a_stale_network_check_counts_as_failing() -> None:
    """A refresher that has stopped is itself a problem."""
    snap = ReadinessSnapshot(checks=(_check("s3_l2", kind="network", stale=True),))
    assert snap.is_ready() is False


def test_an_empty_document_is_never_ready() -> None:
    """all() over nothing is True; a snapshot with no checks must not be.

    A monitor that has evaluated nothing knows nothing, and "ready" is a
    claim about dependencies it has not looked at.
    """
    snap = ReadinessSnapshot()
    assert snap.is_ready() is False
    assert snap.to_dict("1.4.0")["status"] == "not_ready"


def test_document_carries_status_version_and_checks_in_order() -> None:
    doc = ReadinessSnapshot(checks=(_check("first"), _check("second"))).to_dict("1.4.0")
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
answers in microseconds, and the image's HEALTHCHECK is wired to it. /ready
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
        """Ready when there ARE checks and every REQUIRED one passes.

        Optional checks are reported and ignored for the verdict -- §7.3: a
        Level III outage must not take a Level II-only deployment out of
        rotation.

        The emptiness guard is load-bearing, not defensive padding: `all()`
        over an empty selection is True, so without it a monitor that has
        not evaluated anything yet reports `ready` -- a document asserting
        that nothing is broken because nothing has been looked at. An empty
        document is evidence of ignorance, never of health.
        """
        if not self.checks:
            return False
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
Expected: PASS — 8 passed.

- [ ] **Step 6: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, **312 passed**.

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
II-only deployment out of rotation. It also refuses an EMPTY document:
all() over nothing is True, so without that guard a monitor which has
evaluated nothing would report ready."
```

---

### Task 3: The four static checks

**Kind:** refactor (also rewrites `service/scripts/cartopy_cache.py`'s layer table into a single source)

**Files:**
- Create: `service/src/radar_service/readiness/checks.py`
- Modify: `service/scripts/cartopy_cache.py`
- Test: `service/tests/test_readiness_checks.py`

**Interfaces:**
- Consumes: `CheckResult`, `CheckKind` from Task 2; `radar_service.sites.all_sites`.
- Produces:
  - `timed(name, kind, required, fn) -> CheckResult`
  - `check_sites_table()`, `check_pyart_import()`, `check_mpl_configdir()`, `check_cartopy_cache()`
  - `STATIC_CHECKS: tuple[tuple[str, Callable[[], CheckResult]], ...]` — `(result name, check function)` pairs, in document order
  - `PHYSICAL_50M`, `PHYSICAL_10M`, `RAW_10M`, `POPULATED_PLACES_RES` — the warmed-layer table, imported by `scripts/cartopy_cache.py`

**Why the layer table moves.** `service/scripts/cartopy_cache.py:34` already holds this list, under the comment at line 30 saying "Keep this list in sync with render.py". A third copy in the readiness check would be a contract in three places. Worse, checking only the three 50m layers would let the check pass while `basemap.add_counties` and `add_roads` fail for exactly the uid-coupled reason the check exists for (DRAS #107/#108). The package owns the table; the warmer imports it. The warmer can import `radar_service` in both Dockerfile stages, by two different routes: the builder stage runs `uv sync --no-editable`, which installs a real wheel into `/app/.venv`, and the runtime stage does no sync at all — it `COPY --from=builder`s that whole venv, wheel included.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_checks.py`:

```python
"""Static checks: the failure classes that make an image start green and fail later."""

from __future__ import annotations

from pathlib import Path

import pytest

from radar_service.readiness.checks import (
    PHYSICAL_10M,
    PHYSICAL_50M,
    RAW_10M,
    STATIC_CHECKS,
    check_cartopy_cache,
    check_mpl_configdir,
    check_pyart_import,
    check_sites_table,
    timed,
)


def test_sites_table_passes_and_reports_the_count() -> None:
    r = check_sites_table()
    assert (r.status, r.name, r.kind, r.required) == ("pass", "sites_table", "static", True)
    assert "163" in r.detail


def test_pyart_import_reports_versions_and_the_backend() -> None:
    r = check_pyart_import()
    assert r.status == "pass"
    assert "Agg" in r.detail


def test_mpl_configdir_uses_the_env_var_not_a_literal_path(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    """Containerization moved MPLCONFIGDIR to /opt/share/matplotlib; the spec
    predates that, so the check must read the variable the process uses."""
    monkeypatch.setenv("MPLCONFIGDIR", str(tmp_path))
    r = check_mpl_configdir()
    assert r.status == "pass"
    assert str(tmp_path) in r.detail


def test_mpl_configdir_fails_when_the_directory_is_not_writable(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    target = tmp_path / "ro"
    target.mkdir()
    target.chmod(0o500)
    monkeypatch.setenv("MPLCONFIGDIR", str(target))
    try:
        r = check_mpl_configdir()
        assert r.status == "fail"
    finally:
        target.chmod(0o700)


def test_mpl_configdir_fails_when_the_variable_is_unset(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("MPLCONFIGDIR", raising=False)
    assert check_mpl_configdir().status == "fail"


def test_cartopy_cache_checks_every_warmed_layer() -> None:
    """Three of nine would pass while add_counties and add_roads still fail."""
    r = check_cartopy_cache()
    assert r.status == "pass", r.detail
    expected = len(PHYSICAL_50M) + len(PHYSICAL_10M) + len(RAW_10M) + 1  # +1 = populated_places
    assert f"{expected} Natural Earth layers" in r.detail


def test_timed_converts_an_exception_into_a_failed_check() -> None:
    """A check that raises must not take the probe handler down with it."""

    def boom() -> str:
        raise RuntimeError("disk on fire")

    r = timed("explodey", "static", True, boom)
    assert r.status == "fail"
    assert "disk on fire" in r.detail
    assert r.latency_ms >= 0.0


def test_timed_records_the_detail_a_passing_check_returns() -> None:
    r = timed("fine", "static", True, lambda: "all good")
    assert (r.status, r.detail) == ("pass", "all good")


def test_static_checks_carry_their_result_name_in_document_order() -> None:
    """The refresher retries a FAILED static check by name, so the name is
    carried on the entry rather than recovered from the function's __name__:
    a wrapped or substituted check would otherwise miss the lookup silently."""
    assert [name for name, _fn in STATIC_CHECKS] == [
        "sites_table",
        "pyart_import",
        "mpl_configdir",
        "cartopy_cache",
    ]
    assert [fn for _name, fn in STATIC_CHECKS] == [
        check_sites_table,
        check_pyart_import,
        check_mpl_configdir,
        check_cartopy_cache,
    ]


def test_cartopy_cache_fails_instead_of_downloading_a_missing_layer(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path
) -> None:
    """shapereader.natural_earth DOWNLOADS a layer it cannot find.

    A readiness check that fetches ~100 MB at startup instead of reporting a
    broken cache passes on the exact cache miss it exists to catch -- and the
    unit suite never touches the network.
    """
    import cartopy

    monkeypatch.setitem(cartopy.config, "pre_existing_data_dir", tmp_path)
    monkeypatch.setitem(cartopy.config, "data_dir", tmp_path)
    r = check_cartopy_cache()
    assert r.status == "fail"
    assert "not in the warmed cache" in r.detail
```

- [ ] **Step 2: Run the test and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_checks.py -q`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.readiness.checks'`.

- [ ] **Step 3: Write the checks**

Create `service/src/radar_service/readiness/checks.py`:

```python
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

from radar_service.readiness.model import CheckKind, CheckResult, CheckStatus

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
            if not list(shp.Reader(path).records()):
                raise RuntimeError(f"{name} {resolution} resolved to zero records")
        return f"{len(layers)} Natural Earth layers readable"

    return timed("cartopy_cache", "static", True, run)


# Document order, matching §7.2's example body. Each entry carries the NAME
# of the result it produces: the refresher retries a failed static check by
# that name (Task 5), and deriving it from `fn.__name__` breaks the moment a
# check is wrapped or substituted.
STATIC_CHECKS: tuple[tuple[str, Callable[[], CheckResult]], ...] = (
    ("sites_table", check_sites_table),
    ("pyart_import", check_pyart_import),
    ("mpl_configdir", check_mpl_configdir),
    ("cartopy_cache", check_cartopy_cache),
)
```

- [ ] **Step 4: Single-source the warmer's layer table**

In `service/scripts/cartopy_cache.py`, delete the four local constants `_PHYSICAL_50M`, `_PHYSICAL_10M`, `_POPULATED_PLACES_RES` and `_RAW_10M` together with the "Keep this list in sync with render.py" comment, and import them instead. Add after the existing `import` lines:

```python
# The ONE definition of the warmed layer set lives in the package, where the
# readiness check reads it too: warming a layer the check does not verify, or
# verifying one the build does not warm, is the drift this import prevents.
from radar_service.readiness.checks import (
    PHYSICAL_10M as _PHYSICAL_10M,
)
from radar_service.readiness.checks import (
    PHYSICAL_50M as _PHYSICAL_50M,
)
from radar_service.readiness.checks import (
    POPULATED_PLACES_RES as _POPULATED_PLACES_RES,
)
from radar_service.readiness.checks import (
    RAW_10M as _RAW_10M,
)
```

After editing, run `cd service && uv run ruff check --fix scripts/` — import
placement is `I001`'s business, not yours, and the rollback section sanctions
`--fix`. Expected: `All checks passed!`.

The rest of the script is unchanged: it already reads those four names, and
it keeps calling `shp.natural_earth`, which downloads. That asymmetry is the
point: the warmer's job in the builder stage is to *fetch* the layers, and
the readiness check's job at startup is to *fail* when they are absent.

No `# noqa` on these imports. The file's imports all precede its first
statement, so `E402` does not fire, and `RUF100` is enabled (Global
Constraint 9) — an unused `# noqa` is itself a lint error.

- [ ] **Step 5: Run the test and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_checks.py -q`
Expected: PASS — 10 passed. `check_cartopy_cache` reads ~72,000 shapefile records, so it takes several seconds.

**Precondition: the Natural Earth cache must already be warm on the host.**
This is not new — `service/tests/test_png.py` renders real PPI figures and
has always required it. What changes is the failure mode: `check_cartopy_cache`
now *fails* on a missing layer instead of silently downloading it, so a cold
cache surfaces as `test_cartopy_cache_checks_every_warmed_layer` failing with
the layer named, rather than as a ~100 MB fetch inside the suite. If that is
what you see, warm the cache once with
`cd service && uv run python scripts/cartopy_cache.py warm` and re-run.

**If `test_mpl_configdir_fails_when_the_directory_is_not_writable` FAILS with
`assert 'pass' == 'fail'`**, the suite is running as uid 0, where `chmod 0o500`
does not stop root from writing — so the check correctly reports `pass` and the
test's expectation cannot hold. That is an environment fact, not a defect: note
it in the report and continue. Both the dev and CI paths run unprivileged, so
this should not arise.

- [ ] **Step 6: Verify the warmer still runs**

Run: `cd service && uv run python scripts/cartopy_cache.py verify-after-refactor`
Expected: `cartopy cache verified (verify-after-refactor): ... states, ... coastline, ... borders, ...` — the same nine layers it printed before.

- [ ] **Step 7: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, **322 passed**.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 8: Commit**

```bash
git add service/src/radar_service/readiness/checks.py service/scripts/cartopy_cache.py service/tests/test_readiness_checks.py
git commit -m "feat(readiness): the four static checks

sites_table, pyart_import, mpl_configdir and cartopy_cache. Each exercises
its dependency rather than asserting the dependency exists -- the failure
class they exist for is an image that builds and starts green and fails at
first render (DRAS #101, #107, #108).

cartopy_cache verifies all nine warmed layers, not the three 50m physical
ones: a check covering a third of them passes while add_counties and
add_roads still fail for exactly the uid-coupled reason it exists for. The
layer table moves into the package and scripts/cartopy_cache.py imports it,
so the set the build warms and the set startup verifies cannot drift.

mpl_configdir reads MPLCONFIGDIR rather than the literal /tmp/matplotlib
the spec names: containerization moved it, and a check against a path the
process does not use tests nothing.

timed() converts a raising check into a failing one. A probe handler its
own diagnostics can take down is worse than no probe."
```

---

### Task 4: The startup smoke render

**Kind:** refactor

**Files:**
- Create: `service/src/radar_service/fixtures/__init__.py`
- Create: `service/src/radar_service/fixtures/PROVENANCE.md`
- Move: `service/tests/fixtures/TLX_N0B.nids` → `service/src/radar_service/fixtures/smoke_l3.nids`
- Modify: `service/tests/test_level3.py`, `test_matrix.py`, `test_png.py`, `test_min_dbz.py`, `test_geojson.py`
- Modify: `service/tests/fixtures/README.md`
- Modify: `service/src/radar_service/readiness/checks.py`
- Test: `service/tests/test_readiness_smoke.py`

**Why the file moves.** `.dockerignore:18` excludes `service/tests/`, so a fixture there is not in the build context and cannot ship in the image. `smoke_render` must run inside the container. In the package, hatchling includes it in the wheel automatically (unlike `sites.json`, which needs `force-include` only because it lives outside `service/`). One copy, not two.

**Each file names the fixture differently — this is verified, do not guess:**

| File | Current expression | Occurrences |
|---|---|---|
| `test_level3.py:13` | `FIXTURE = Path(__file__).parent / "fixtures" / "TLX_N0B.nids"` | the constant, read at lines 96, 100, 106 and 110 (once each); only the line-13 definition is edited |
| `test_matrix.py:58` | `(FIXTURES / "TLX_N0B.nids").read_bytes()` | 1 |
| `test_png.py:50` | `(FIXTURES / "TLX_N0B.nids").read_bytes()` | 1 |
| `test_min_dbz.py:146` | `(FIXTURES / "TLX_N0B.nids").read_bytes()` | 1 |
| `test_geojson.py:42` | `(FIXTURES / "TLX_N0B.nids").read_bytes()` | 1 |

- [ ] **Step 1: Move the file and record its provenance**

Run:
```bash
mkdir -p service/src/radar_service/fixtures
git mv service/tests/fixtures/TLX_N0B.nids service/src/radar_service/fixtures/smoke_l3.nids
```
Expected: no output; `git status` shows the rename staged.

Copy the provenance block out of `service/tests/fixtures/README.md` (the `TLX_N0B.nids` entry, which records the S3 URI, fetch time, VCP and product code) into a new `service/src/radar_service/fixtures/PROVENANCE.md`, retitled for the new filename. **Do not paraphrase it** — the origin of a committed binary is not reconstructible once lost.

- [ ] **Step 2: Add the accessor**

Create `service/src/radar_service/fixtures/__init__.py`:

```python
"""Committed sample data that ships inside the wheel.

It lives here rather than under tests/ because .dockerignore excludes
service/tests/ from the build context, and the smoke_render readiness check
has to run inside the container. Tests read the same file: one copy, so a
fixture the tests trust and a fixture the image ships cannot diverge.
See PROVENANCE.md for where the data came from.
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

- [ ] **Step 3: Repoint `test_level3.py`**

This file uses a constant named `FIXTURE`, not the `FIXTURES / "..."` expression the other four use. Replace line 13:

```python
FIXTURE = Path(__file__).parent / "fixtures" / "TLX_N0B.nids"
```

with:

```python
FIXTURE = smoke_fixture_path()
```

and add to the imports:

```python
from radar_service.fixtures import smoke_fixture_path
```

`from pathlib import Path` on line 2 is now unused — **delete it**, or `ruff` F401 fails the lint gate.

- [ ] **Step 4: Repoint the other four**

In `test_matrix.py`, `test_png.py`, `test_min_dbz.py` and `test_geojson.py`, add the import:

```python
from radar_service.fixtures import smoke_fixture_path
```

and replace the single occurrence of

```python
(FIXTURES / "TLX_N0B.nids").read_bytes()
```

with

```python
smoke_fixture_path().read_bytes()
```

Then, in each file, check whether `FIXTURES` and `Path` are still referenced. `test_matrix.py`, `test_png.py` and `test_geojson.py` also read `KATX_test.ar2v.gz` through `FIXTURES`, so both stay. In `test_min_dbz.py` the fixture constant becomes unused — delete `FIXTURES` and, if nothing else uses it, `from pathlib import Path`.

Run: `cd service && uv run ruff check --fix tests/ && uv run ruff check tests/`
Expected: `All checks passed!`. The `--fix` pass settles import placement
(`I001`) so you never have to reason about it; the second pass is the gate and
is authoritative for unused **imports** (`F401`). It does NOT flag an unused module-level constant, so `FIXTURES = Path(...)` in `test_min_dbz.py` has to be removed by hand, as named above; ruff will then flag the now-unused `Path` import.

- [ ] **Step 5: Update the tests' README**

In `service/tests/fixtures/README.md`, replace the `TLX_N0B.nids` entry with the
bullet below. If that entry is an `## ` heading rather than a list item, keep
the heading and put the bullet under it — do not leave a floating list item
between two headings:

```markdown
- `TLX_N0B.nids` moved to `src/radar_service/fixtures/smoke_l3.nids`, with its
  provenance, because it ships in the wheel so the `smoke_render` readiness
  check can run inside the container, where `.dockerignore` excludes this
  directory. Read it through `radar_service.fixtures.smoke_fixture_path()`.
```

- [ ] **Step 6: Confirm the move broke nothing**

Run: `cd service && uv run pytest -q`
Expected: PASS — **322 passed**, unchanged from Task 3, because this step moves a file without adding tests. A `FileNotFoundError` naming `TLX_N0B.nids` means a reference was missed; find it with `grep -rn 'TLX_N0B' tests/ src/`.

- [ ] **Step 7: Write the failing test**

Create `service/tests/test_readiness_smoke.py`:

```python
"""The startup smoke render.

Its failure class: cartopy compiled from source records no DT_NEEDED for
libstdc++ while requiring a C++ symbol from it, so the image builds, starts
green, and fails only at first render. Rendering once at startup converts
that into a boot-time failure a readiness probe can see.
"""

from __future__ import annotations

import pytest

from radar_service.config import Config
from radar_service.readiness.checks import check_smoke_render


def test_smoke_render_passes_and_names_both_formats() -> None:
    r = check_smoke_render(Config())
    assert r.status == "pass", r.detail
    assert (r.name, r.kind, r.required) == ("smoke_render", "startup", True)
    assert "png" in r.detail and "geojson" in r.detail


def test_smoke_render_reports_a_real_latency() -> None:
    """A PNG render is seconds, not microseconds; a zero would mean it no-opped."""
    assert check_smoke_render(Config()).latency_ms > 1.0


def test_smoke_render_fails_closed_when_the_fixture_is_missing(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    import radar_service.readiness.checks as mod

    def missing() -> object:
        raise FileNotFoundError("smoke fixture missing from the package")

    monkeypatch.setattr(mod, "smoke_fixture_path", missing)
    r = check_smoke_render(Config())
    assert r.status == "fail"
    assert "smoke fixture missing" in r.detail
```

- [ ] **Step 8: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_smoke.py -q`
Expected: FAIL — `ImportError: cannot import name 'check_smoke_render'`.

- [ ] **Step 9: Implement the check**

In `service/src/radar_service/readiness/checks.py`, add to the imports:

```python
from typing import TYPE_CHECKING

from radar_service.fixtures import smoke_fixture_path

if TYPE_CHECKING:
    from radar_service.config import Config
```

and add this function above the `STATIC_CHECKS` tuple:

```python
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
```

- [ ] **Step 10: Run it and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_smoke.py -q`
Expected: PASS — 3 passed. This renders a real PNG, so it takes 10–20 seconds.

- [ ] **Step 11: Confirm the fixture ships in the wheel**

Run:
```bash
cd service && uv build --wheel --out-dir "${TMPDIR:-/tmp}/radar-wheel" 2>&1 | tail -2
uvx python -c "import zipfile,glob,os; z=zipfile.ZipFile(sorted(glob.glob(os.environ.get('TMPDIR','/tmp')+'/radar-wheel/*.whl'))[-1]); print([n for n in z.namelist() if 'fixtures' in n or 'sites.json' in n])"
```
Expected: a list containing `radar_service/fixtures/smoke_l3.nids` and `radar_service/sites.json`.

**If `smoke_l3.nids` is absent**, add to `service/pyproject.toml` under `[tool.hatch.build.targets.wheel]`:

```toml
artifacts = ["src/radar_service/fixtures/*.nids"]
```

and re-run this step. Record which branch fired in the task report.

- [ ] **Step 12: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, **325 passed**.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 13: Commit**

```bash
git add -A service/src/radar_service service/tests service/pyproject.toml
git commit -m "feat(readiness): startup smoke render, from a fixture that ships

Renders both a PNG and a GeoJSON from a committed Level III product at
startup and latches the result. The failure class is specific: cartopy
compiled from source records no DT_NEEDED for libstdc++ while requiring a
C++ symbol from it, so the image builds, starts green, and fails only at
first render. Rendering once at boot makes that visible to a probe.

The fixture moves from tests/ into the package because .dockerignore
excludes service/tests/ from the build context, so a fixture under tests/
cannot ship in the image. Its provenance moves with it. Tests read the
same file through smoke_fixture_path(): one copy, so what the tests trust
and what the image ships cannot drift apart.

The check applies clip_to_range exactly as service.py does, so it
exercises the production render path rather than a shorter one."
```

---

### Task 5: The monitor — network checks, the refresher, and static retry

**Kind:** additive

**Files:**
- Modify: `service/src/radar_service/readiness/checks.py`
- Create: `service/src/radar_service/readiness/monitor.py`
- Modify: `service/src/radar_service/readiness/__init__.py`
- Test: `service/tests/test_readiness_monitor.py`

**Interfaces:**
- Consumes: Tasks 2–4; `boto3`, `botocore`.
- Produces:
  - `checks.check_bucket(name, bucket, region, required, client=None) -> CheckResult` — kind `network`
  - `monitor.ReadinessMonitor(config, queue, clock=time.monotonic)` with `.bootstrap()`, `.start()`, `.stop()`, `.snapshot()`, `.refresh()`

**Three rules this task must not violate.**
1. **No I/O on a probe request.** `snapshot()` reads latched state only.
2. **Staleness is measured on a MONOTONIC clock** (Global Constraint 12), through the injected `clock` seam, so tests drive it deterministically and an NTP step cannot extend a TTL. `checked_at` stays a wall-clock `datetime` because it is *reported*, not compared.
3. **A failed `static` check is retried by the refresher** (§7.2: "so a fixed permission recovers without a restart"). A *passing* static check is never re-run — `check_cartopy_cache` reads ~72,000 records and nothing it tests changes without a restart.

**`start()` does not block.** §7.4: "Py-ART and cartopy imports plus the smoke render take tens of seconds, deployments need a **startup probe** on `/ready` with a generous failure threshold." So `start()` spawns the thread and returns; the thread runs `bootstrap()` first, then the refresh loop.

**The bootstrap window is explicit state, not an absence.** `main.run()` assigns
`app.state.readiness` *before* the thread has latched anything, so for the whole
window — measured at ~25 s natively and roughly 60–75 s under `linux/amd64`
emulation — the handler holds a real, un-bootstrapped monitor. Relying on "the
snapshot is empty, so the verdict is false" fails twice over: `all()` over an
empty selection is True (Task 2 now guards that), and after Task 6 the snapshot
is never empty anyway, because `snapshot()` appends a *passing* `render_queue`
check an idle queue always satisfies. A `/ready` that answers `200` here is the
worst possible answer: the startup probe clears on its first poll, the replica
joins the Service, and traffic arrives while Py-ART is still importing — the
exact failure class §7.2's `smoke_render` check exists to prevent.

So the monitor carries a `_bootstrapped` flag, and while it is false `snapshot()`
prepends one failing `bootstrap` check. That makes `is_ready()` false for a
stated reason an operator can read off the document, and the entry disappears
once the real checks latch, so §7.2's steady-state document order is unchanged.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_monitor.py`:

```python
"""The refresher, the snapshot, staleness, and static retry."""

from __future__ import annotations

from datetime import UTC, datetime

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
    assert (r.status, r.kind) == ("pass", "network")
    assert BUCKET in r.detail


def test_bucket_check_fails_and_names_the_bucket(s3) -> None:
    r = check_bucket("s3_l2", "no-such-bucket-here", "us-east-1", True, client=s3)
    assert r.status == "fail"
    assert "no-such-bucket-here" in r.detail


class _Clock:
    """A monotonic clock the test advances by hand."""

    def __init__(self) -> None:
        self.t = 1000.0

    def __call__(self) -> float:
        return self.t


def _monitor(config: Config, clock=None) -> ReadinessMonitor:
    return ReadinessMonitor(
        config=config,
        queue=RenderQueue(workers=1, depth=1, timeout=1.0),
        clock=clock or _Clock(),
    )


def _result(name: str, kind: str = "network", status: str = "pass") -> CheckResult:
    return CheckResult(
        name=name,
        kind=kind,
        required=True,
        status=status,
        detail="ok",
        latency_ms=1.0,
        checked_at=datetime.now(UTC),
    )


def test_snapshot_performs_no_io(monkeypatch: pytest.MonkeyPatch) -> None:
    """The probe path must never call a check. Any call here is the bug."""
    mon = _monitor(Config())
    mon._put(_result("sites_table", kind="static"))

    import radar_service.readiness.checks as chk

    def forbidden(*a, **k):
        raise AssertionError("a check ran on the probe path")

    # Every path snapshot() could take, not just two: STATIC_CHECKS covers the
    # four static checks, and these are the remaining callables in the module
    # anything on this path could reach.
    monkeypatch.setattr(chk, "STATIC_CHECKS", (("sites_table", forbidden),))
    monkeypatch.setattr(chk, "check_bucket", forbidden)
    monkeypatch.setattr(chk, "check_smoke_render", forbidden)

    # "bootstrap" leads because this monitor has not bootstrapped; the point
    # of the test is that building the document ran no check at all. Only the
    # first two entries are pinned: Task 6 appends a live render_queue check
    # to every document, and this test must keep passing after it does.
    names = [c["name"] for c in mon.snapshot().to_dict("test")["checks"]]
    assert names[:2] == ["bootstrap", "sites_table"]


def test_a_network_result_older_than_three_ttls_is_stale_and_fails() -> None:
    clock = _Clock()
    mon = _monitor(Config(ready_cache_seconds=10), clock=clock)
    mon._put(_result("s3_l2"))
    # Bootstrapped, so the verdict turns on staleness alone rather than on
    # the `bootstrap` entry an un-bootstrapped monitor also reports.
    mon._bootstrapped = True
    clock.t += 31  # > 3 * 10
    reported = next(c for c in mon.snapshot().checks if c.name == "s3_l2")
    assert reported.stale is True
    assert mon.snapshot().is_ready() is False


def test_a_fresh_network_result_is_not_stale() -> None:
    clock = _Clock()
    mon = _monitor(Config(ready_cache_seconds=10), clock=clock)
    mon._put(_result("s3_l2"))
    clock.t += 29
    assert next(c for c in mon.snapshot().checks if c.name == "s3_l2").stale is False


def test_staleness_uses_the_monotonic_clock_not_the_wall_clock() -> None:
    """An NTP step backwards must not extend a TTL (service.py:76-80)."""
    clock = _Clock()
    mon = _monitor(Config(ready_cache_seconds=10), clock=clock)
    stamped_in_the_past = CheckResult(
        name="s3_l2",
        kind="network",
        required=True,
        status="pass",
        detail="ok",
        latency_ms=1.0,
        checked_at=datetime(2001, 1, 1, tzinfo=UTC),
    )
    mon._put(stamped_in_the_past)
    # Wall clock says 25 years old; the monotonic clock has not moved.
    assert next(c for c in mon.snapshot().checks if c.name == "s3_l2").stale is False


def test_require_sources_controls_which_bucket_checks_gate(s3) -> None:
    """§7.3: a Level III outage must not unready a Level II-only deployment."""
    mon = _monitor(Config(ready_require_sources=frozenset({"l2"})))
    mon.refresh(client=s3)
    by_name = {c.name: c for c in mon.snapshot().checks}
    assert by_name["s3_l2"].required is True
    assert by_name["s3_l3"].required is False
    assert {"s3_l2", "s3_l3"} <= set(by_name)


def test_refresh_retries_a_failed_static_check(monkeypatch: pytest.MonkeyPatch, s3) -> None:
    """§7.2: a fixed permission must recover without a restart."""
    mon = _monitor(Config())
    mon._put(_result("mpl_configdir", kind="static", status="fail"))

    import radar_service.readiness.checks as chk

    calls: list[str] = []

    def recovered() -> CheckResult:
        calls.append("mpl_configdir")
        return _result("mpl_configdir", kind="static", status="pass")

    # The entry carries the result name; refresh() looks it up from the
    # tuple, never from recovered.__name__.
    monkeypatch.setattr(chk, "STATIC_CHECKS", (("mpl_configdir", recovered),))
    mon.refresh(client=s3)

    assert calls, "the refresher never retried the failed static check"
    assert next(c for c in mon.snapshot().checks if c.name == "mpl_configdir").status == "pass"


def test_refresh_does_not_rerun_a_passing_static_check(monkeypatch: pytest.MonkeyPatch, s3) -> None:
    """cartopy_cache reads ~72k records; re-running it every 30s is waste."""
    mon = _monitor(Config())
    mon._put(_result("cartopy_cache", kind="static", status="pass"))

    import radar_service.readiness.checks as chk

    calls: list[str] = []

    def spy() -> CheckResult:
        calls.append("cartopy_cache")
        return _result("cartopy_cache", kind="static", status="pass")

    monkeypatch.setattr(chk, "STATIC_CHECKS", (("cartopy_cache", spy),))
    mon.refresh(client=s3)

    assert calls == [], "a passing static check was re-run"


def test_an_unbootstrapped_monitor_is_not_ready_and_says_why() -> None:
    """THE regression this guard exists for.

    main.run() assigns app.state.readiness BEFORE the thread latches
    anything, so the handler holds a real, un-bootstrapped monitor for tens
    of seconds. is_ready() must be False for a reason that is in the
    document, not by the accident of an empty checks list -- which is not
    even empty once Task 6 appends a passing render_queue entry.
    """
    mon = _monitor(Config())
    doc = mon.snapshot().to_dict("1.4.0")
    assert doc["status"] == "not_ready"
    assert doc["checks"][0]["name"] == "bootstrap"
    assert doc["checks"][0]["status"] == "fail"


def test_the_bootstrap_entry_disappears_once_bootstrapped() -> None:
    """§7.2's steady-state document must not carry an extra check."""
    mon = _monitor(Config())
    mon._put(_result("s3_l2"))
    mon._bootstrapped = True
    names = [c.name for c in mon.snapshot().checks]
    assert "bootstrap" not in names
    assert names[0] == "s3_l2"


def test_the_last_passing_timestamp_is_retained_across_a_failure() -> None:
    """§7.4's last_success answers "how long has this been down?".

    Reading it off the current result drops the series at exactly the moment
    it matters; the design's own example shows it beside dependency_up 0.
    """
    mon = _monitor(Config())
    passed = _result("s3_l2")
    mon._put(passed)
    mon._put(_result("s3_l2", status="fail"))
    assert mon.last_pass()["s3_l2"] == passed.checked_at


def test_stop_is_safe_before_start() -> None:
    _monitor(Config()).stop()
```

- [ ] **Step 2: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_monitor.py -q`
Expected: FAIL — `ImportError: cannot import name 'check_bucket'`.

- [ ] **Step 3: Add the bucket check**

Append to `service/src/radar_service/readiness/checks.py`, above `STATIC_CHECKS`.
First add `Any` to the `typing` import. Task 4 Step 9 already added
`from typing import TYPE_CHECKING` to this file, so **merge the two names into
that one line** rather than adding a second `from typing import ...` — two
import lines from the same module is itself a `ruff` `I001` failure, and
`I001` is in the enabled set (Global Constraint 9):

```python
from typing import TYPE_CHECKING, Any
```

Then the function:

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
        import boto3  # type: ignore[import-untyped]
        from botocore import UNSIGNED  # type: ignore[import-untyped]
        from botocore.config import Config as BotocoreConfig  # type: ignore[import-untyped]

        s3 = client
        if s3 is None:
            # 2.5s each, one attempt: connect + read cannot exceed §7.2's
            # 5-second budget. This runs on the refresher, never on a probe,
            # but an unbounded connect would wedge the refresher and stale
            # every result.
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
```

- [ ] **Step 4: Write the monitor**

Create `service/src/radar_service/readiness/monitor.py`:

```python
"""Owns every check result and the thread that refreshes them.

The division of labour is §7.2's: static and startup checks are evaluated
once at boot and latched; failed static checks are retried by the refresher
so a fixed permission recovers without a restart; network checks are
refreshed on a background thread; and exactly one check -- render_queue --
is evaluated inline (Task 6).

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
# intervals tolerates two consecutive misses before the probe reacts, which
# absorbs one slow pass without flapping.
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
        # Monotonic mark per check, for age. checked_at is a wall clock and is
        # REPORTED; it must never be compared (service.py:76-80).
        self._latched_at: dict[str, float] = {}
        # The last wall-clock time each check PASSED, retained across
        # failures. §7.4's last_success gauge is asked "how long has this
        # dependency been down?", which only a retained timestamp answers;
        # reading it off the current result would drop the series at exactly
        # the moment it matters (design §7.4 shows it beside dependency_up 0).
        self._last_pass: dict[str, datetime] = {}
        # False until bootstrap() finishes. start() returns immediately, so
        # the handler holds a live monitor for tens of seconds before any
        # check has run; without this the document is "ready" by vacuity.
        self._bootstrapped = False
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None

    # --------------------------------------------------------------- boot
    def bootstrap(self) -> None:
        """Every once-only check, then one network pass. Seconds, not ms."""
        for _name, fn in chk.STATIC_CHECKS:
            self._put(fn())
        self._put(chk.check_smoke_render(self._config))
        self.refresh()
        # Last: every check has a result, so the document stands on its own.
        with self._lock:
            self._bootstrapped = True
        _LOG.info("readiness bootstrap complete: %d checks latched", len(self._latched))

    def start(self) -> None:
        """Spawn the thread and RETURN. Bootstrap happens on it.

        Deliberately non-blocking: §7.4 notes that imports plus the smoke
        render take tens of seconds and prescribes a startup probe on /ready
        for exactly that. Blocking here would delay the listener bind, which
        no probe can observe -- an unready service that answers is strictly
        better than one that does not answer at all.

        Until bootstrap() finishes, snapshot() reports a failing `bootstrap`
        check, so /ready answers 503 not_ready for a stated reason rather
        than 200 by vacuity.
        """
        self._thread = threading.Thread(target=self._loop, name="radar-readiness", daemon=True)
        self._thread.start()

    def stop(self) -> None:
        """Signal and join. Safe before start()."""
        self._stop.set()
        thread = self._thread
        if thread is not None:
            # Bounded: a refresher wedged in a socket must not hold shutdown
            # open. The thread is a daemon, so the process can still exit.
            thread.join(timeout=10.0)

    # ------------------------------------------------------------ refresh
    def refresh(self, client: Any | None = None) -> None:
        """One pass: both buckets, plus any static check that is failing.

        Passing static checks are NOT re-run. cartopy_cache reads ~72,000
        shapefile records and nothing it tests can change without a restart;
        re-reading it every 30 seconds would be pure waste.
        """
        required = self._config.ready_require_sources
        self._put(
            chk.check_bucket(
                "s3_l2",
                self._config.s3_bucket_l2,
                self._config.aws_region,
                "l2" in required,
                client=client,
            )
        )
        self._put(
            chk.check_bucket(
                "s3_l3",
                self._config.s3_bucket_l3,
                self._config.aws_region,
                "l3" in required,
                client=client,
            )
        )
        # Each STATIC_CHECKS entry is (result name, function). The name is
        # carried, not derived from fn.__name__: a wrapped or substituted
        # check would miss the lookup and be re-run every pass -- or, worse,
        # never retried after it failed.
        for name, fn in chk.STATIC_CHECKS:
            with self._lock:
                previous = self._latched.get(name)
            if previous is not None and previous.status == "pass":
                continue
            self._put(fn())

    def _loop(self) -> None:
        try:
            # Belt and braces: every call inside bootstrap() goes through
            # timed(), which cannot raise, so this should be unreachable. It
            # stays because the thread dying silently would leave /ready
            # stuck on the bootstrap check forever with nothing in the log.
            self.bootstrap()
        except Exception:
            _LOG.exception("readiness bootstrap failed")
        interval = float(self._config.ready_cache_seconds)
        # wait() rather than sleep(): stop() returns promptly instead of
        # waiting out a full interval.
        while not self._stop.wait(interval):
            try:
                self.refresh()
            except Exception:
                # Never let the refresher die: if it does, every network
                # result goes stale and the probe fails closed -- correct,
                # but the log has to say why.
                _LOG.exception("readiness refresh failed")

    # ----------------------------------------------------------- snapshot
    def snapshot(self) -> ReadinessSnapshot:
        """The document. Performs no I/O.

        Not a pure read: the appended render_queue check advances the
        hysteresis latch (see _render_queue_check). That is safe -- the latch
        is a function of (previous verdict, the queue's monotonic marks, now),
        so an extra evaluation can only let a transition fire at the earliest
        instant its condition already holds -- but a caller scraping this in a
        loop should know it moves probe state, and should call it as FEW times
        per scrape as it can -- register_observables takes two, one per gauge
        that needs the check list, not one per metric.
        """
        with self._lock:
            latched = [(name, r, self._latched_at[name]) for name, r in self._latched.items()]
            bootstrapped = self._bootstrapped

        now = self._clock()
        stale_after = self._config.ready_cache_seconds * _STALE_TTL_MULTIPLE
        results: list[CheckResult] = []
        if not bootstrapped:
            # FIRST, so an operator reading the startup probe's 503 sees the
            # reason before the partial results that produced it. Required, so
            # it alone makes the verdict not_ready. It disappears the moment
            # bootstrap() latches, leaving §7.2's document order untouched.
            results.append(
                CheckResult(
                    name="bootstrap",
                    kind="startup",
                    required=True,
                    status="fail",
                    detail="startup checks have not completed",
                    latency_ms=0.0,
                    checked_at=datetime.now(UTC),
                )
            )
        for _name, result, marked in latched:
            age = now - marked
            if result.kind == "network" and age > stale_after:
                result = CheckResult(
                    name=result.name,
                    kind=result.kind,
                    required=result.required,
                    status=result.status,
                    detail=f"{result.detail} (stale: {age:.0f}s old)",
                    latency_ms=result.latency_ms,
                    checked_at=result.checked_at,
                    stale=True,
                )
            results.append(result)
        return ReadinessSnapshot(checks=tuple(results))

    # --------------------------------------------------------------- util
    def _put(self, result: CheckResult) -> None:
        with self._lock:
            self._latched[result.name] = result
            self._latched_at[result.name] = self._clock()
            if result.status == "pass":
                self._last_pass[result.name] = result.checked_at

    def last_pass(self) -> dict[str, datetime]:
        """Each check's most recent PASSING checked_at, retained.

        Read by §7.4's last_success gauge. Returned as a copy so a scrape
        never iterates the live map while the refresher writes it.
        """
        with self._lock:
            return dict(self._last_pass)
```

- [ ] **Step 5: Export the monitor**

Replace `service/src/radar_service/readiness/__init__.py`'s imports and `__all__`:

```python
from radar_service.readiness.model import CheckResult, ReadinessSnapshot
from radar_service.readiness.monitor import ReadinessMonitor

__all__ = ["CheckResult", "ReadinessMonitor", "ReadinessSnapshot"]
```

- [ ] **Step 6: Run it and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_monitor.py -q`
Expected: PASS — 13 passed.

- [ ] **Step 7: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, **338 passed**.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 8: Commit**

```bash
git add service/src/radar_service/readiness service/tests/test_readiness_monitor.py
git commit -m "feat(readiness): network checks, the refresher, and static retry

Per-bucket anonymous list with MaxKeys=1 and a 2.5s connect+read budget, one
check each for l2 and l3 because the buckets fail independently and each
gates a different source. READY_REQUIRE_SOURCES decides which is required;
both always run and are always reported (§7.3).

A FAILED static check is retried by the refresher, so a fixed permission
recovers without a restart (§7.2). A passing one is never re-run:
cartopy_cache reads ~72k records and nothing it tests changes without a
restart.

Staleness is measured on a monotonic clock through an injected seam, not on
checked_at: a wall clock must never drive a TTL, because an NTP step
backwards would extend every entry (service.py:76-80). checked_at stays a
wall clock because it is reported, not compared.

start() spawns the thread and returns rather than blocking on a bootstrap
that takes tens of seconds. §7.4 prescribes a startup probe on /ready for
exactly this: a service that answers not_ready is strictly better than one
that has not bound its listener yet.

snapshot() performs no I/O, asserted by a test that makes every check raise
if the probe path calls it."
```

---

### Task 6: The live `render_queue` check and its symmetric hysteresis

**Kind:** refactor (modifies `snapshot()` from Task 5)

**Files:**
- Modify: `service/src/radar_service/readiness/monitor.py`
- Test: `service/tests/test_readiness_queue.py`

**Why this one is evaluated inline.** §2.5's condition is 15 seconds of *continuous* saturation, and the refresher samples every 30 s. A 30-second sampler cannot observe a 15-second window: the flip would lag up to 45 s, and an episode that satisfied the condition but ended between samples would never be seen. So this check compares monotonic marks the queue already maintains. Two comparisons — no I/O, no lock held by a render.

**Why the verdict must be LATCHED, and this is the crux of the task.** §2.5 requires hysteresis *in both directions*: not_ready after continuously full for the window, **and ready again only after continuously below full for the same window**. `RenderQueue._on_release()` sets `_saturated_since = None` the instant the queue drops below capacity (`renderqueue.py:143-148`). So a check that reads only `saturated_since` recovers *immediately* — it implements the flip and not the recovery, which is precisely the oscillation §2.5 exists to prevent. The recovery half is unexpressible without remembering the previous verdict, so the monitor holds one boolean and both transitions consult it.

**Interfaces:**
- Consumes: `RenderQueue.capacity`, `.depth`, `.busy`, `.saturated_since`, `.unsaturated_since` (all already public — **do not modify `renderqueue.py`**); `Config.ready_fail_on_queue_full`, `.ready_queue_saturated_seconds`.
- Produces: `ReadinessMonitor._render_queue_check() -> CheckResult` and the `_queue_failing: bool` latch; `snapshot()` now appends the live check last.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_queue.py`:

```python
"""Symmetric hysteresis on queue saturation -- in BOTH directions."""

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

    def saturate(self, at: float) -> None:
        """What _on_admit does when the queue fills."""
        self.depth = self.capacity
        self.saturated_since = at
        self.unsaturated_since = None

    def drain(self, at: float) -> None:
        """What _on_release does the instant it drops below capacity."""
        self.depth = self.capacity - 1
        self.saturated_since = None
        self.unsaturated_since = at


class _Clock:
    def __init__(self, t: float = 100.0) -> None:
        self.t = t

    def __call__(self) -> float:
        return self.t


def _monitor(queue, clock, **cfg) -> ReadinessMonitor:
    return ReadinessMonitor(config=Config(**cfg), queue=queue, clock=clock)


def test_an_idle_queue_passes() -> None:
    r = _monitor(FakeQueue(), _Clock())._render_queue_check()
    assert (r.status, r.name, r.kind) == ("pass", "render_queue", "live")


def test_the_detail_reports_depth_and_workers() -> None:
    r = _monitor(FakeQueue(capacity=8, depth=3, busy=4), _Clock())._render_queue_check()
    assert "3/8" in r.detail and "4" in r.detail


def test_brief_saturation_does_not_flip_it() -> None:
    """Full for 5s against a 15s window."""
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=95.0)
    assert _monitor(q, clock)._render_queue_check().status == "pass"


def test_sustained_saturation_flips_it() -> None:
    """Full for 20s against a 15s window."""
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=80.0)
    r = _monitor(q, clock)._render_queue_check()
    assert r.status == "fail"
    assert "saturated" in r.detail.lower()


def test_recovery_requires_the_full_window_below_capacity() -> None:
    """THE regression this task exists for.

    saturated_since is cleared the instant the queue drains, so a check that
    reads only that mark snaps back to pass immediately -- the oscillation
    §2.5 forbids. Below full for 5s of a 15s window must still read fail.
    """
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=80.0)
    mon = _monitor(q, clock)
    assert mon._render_queue_check().status == "fail"  # flipped

    clock.t = 105.0
    q.drain(at=105.0)
    clock.t = 110.0  # only 5s below full
    assert mon._render_queue_check().status == "fail", "recovered without the window"


def test_recovery_completes_after_the_full_window() -> None:
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=80.0)
    mon = _monitor(q, clock)
    assert mon._render_queue_check().status == "fail"

    q.drain(at=105.0)
    clock.t = 121.0  # 16s below full, past the 15s window
    assert mon._render_queue_check().status == "pass"


def test_a_saturation_blip_during_recovery_restarts_the_window() -> None:
    """unsaturated_since is reset by the queue on every re-fill."""
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=80.0)
    mon = _monitor(q, clock)
    assert mon._render_queue_check().status == "fail"

    q.drain(at=105.0)
    clock.t = 115.0
    q.saturate(at=115.0)  # blip
    q.drain(at=116.0)  # window restarts here
    clock.t = 125.0  # only 9s since the restart
    assert mon._render_queue_check().status == "fail"


def test_fail_on_queue_full_false_never_flips_it() -> None:
    """Single-replica deploys have no sibling to shed to (§2.5)."""
    clock = _Clock(1000.0)
    q = FakeQueue()
    q.saturate(at=0.0)
    r = _monitor(q, clock, ready_fail_on_queue_full=False)._render_queue_check()
    assert r.status == "pass"
    assert r.required is False


def test_a_zero_window_flips_immediately() -> None:
    clock = _Clock(100.0)
    q = FakeQueue()
    q.saturate(at=100.0)
    r = _monitor(q, clock, ready_queue_saturated_seconds=0.0)._render_queue_check()
    assert r.status == "fail"


def test_it_works_against_a_real_queue() -> None:
    """The five properties the check reads must exist on the real class."""
    mon = ReadinessMonitor(
        config=Config(), queue=RenderQueue(workers=1, depth=1, timeout=1.0), clock=_Clock()
    )
    assert mon._render_queue_check().status == "pass"


def test_the_live_check_is_the_last_entry_in_the_document() -> None:
    """§7.2's example body ends with render_queue."""
    mon = ReadinessMonitor(
        config=Config(), queue=RenderQueue(workers=1, depth=1, timeout=1.0), clock=_Clock()
    )
    assert mon.snapshot().checks[-1].name == "render_queue"
```

- [ ] **Step 2: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_queue.py -q`
Expected: FAIL — `AttributeError: 'ReadinessMonitor' object has no attribute '_render_queue_check'`.

- [ ] **Step 3: Add the latch**

In `ReadinessMonitor.__init__`, after `self._latched_at: dict[str, float] = {}`:

```python
        # The PREVIOUS verdict, because §2.5's hysteresis is symmetric and
        # the recovery half cannot be derived from the queue's marks alone:
        # _on_release clears saturated_since the instant the queue drains.
        self._queue_failing = False
```

- [ ] **Step 4: Implement the check**

Add to `ReadinessMonitor`, after `snapshot()`:

```python
    def _render_queue_check(self) -> CheckResult:
        """Saturation with hysteresis in both directions, from monotonic marks.

        Evaluated INLINE, unlike every other check, and §7.2 calls this out so
        nobody "fixes" it into the 30-second snapshot: a 30-second sampler
        cannot observe a 15-second continuity window.

        The verdict is latched. Flipping reads saturated_since; RECOVERING
        reads unsaturated_since, which the queue resets on every re-fill, so a
        blip during recovery restarts the window rather than shortening it.
        """
        queue = self._queue
        window = self._config.ready_queue_saturated_seconds
        enabled = self._config.ready_fail_on_queue_full
        now = self._clock()

        depth, capacity, busy = queue.depth, queue.capacity, queue.busy
        saturated_since = queue.saturated_since
        unsaturated_since = queue.unsaturated_since

        failing = False
        if enabled:
            with self._lock:
                if self._queue_failing:
                    # Recover only after continuously BELOW full for the window.
                    recovered = (
                        saturated_since is None
                        and unsaturated_since is not None
                        and (now - unsaturated_since) >= window
                    )
                    if recovered:
                        self._queue_failing = False
                elif saturated_since is not None and (now - saturated_since) >= window:
                    self._queue_failing = True
                failing = self._queue_failing

        if failing:
            held = now - saturated_since if saturated_since is not None else window
            detail = (
                f"saturated for {held:.0f}s (>= {window:.0f}s window); "
                f"{depth}/{capacity} queued, {busy} workers busy"
            )
        else:
            detail = f"{depth}/{capacity} queued, {busy} workers busy"

        return CheckResult(
            name="render_queue",
            kind="live",
            # required=False when the operator disabled the behaviour: still
            # REPORTED, but it cannot flip the verdict (§2.5).
            required=enabled,
            status="fail" if failing else "pass",
            detail=detail,
            latency_ms=0.0,
            checked_at=datetime.now(UTC),
        )
```

`monitor.py` already imports `UTC` and `datetime` (Task 5 uses them for the
`bootstrap` check), so no import change is needed here.

- [ ] **Step 5: Append it to the document**

In `snapshot()`, immediately before `return ReadinessSnapshot(...)`:

```python
        # Last, matching §7.2's example body order.
        results.append(self._render_queue_check())
```

- [ ] **Step 6: Run it and watch it pass**

Run: `cd service && uv run pytest tests/test_readiness_queue.py -q`
Expected: PASS — 11 passed.

- [ ] **Step 7: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, **349 passed** — the running total from the
header's table (338 after Task 5, plus the 11 tests added here). No test is
lost or replaced: `snapshot()` now appends a `render_queue` entry, and Task
5's assertions all select by name (`next(c for c in ... if c.name == ...)`)
or read `checks[0]`, both of which still hold. If an assertion does break on
the new entry, fix the *test*, not the order — §7.2 fixes the order.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 8: Commit**

```bash
git add service/src/radar_service/readiness/monitor.py service/tests/test_readiness_queue.py
git commit -m "feat(readiness): render_queue check with hysteresis in both directions

Flips /ready to not_ready only after the queue has been continuously full
for READY_QUEUE_SATURATED_SECONDS, and recovers only after it has been
below full for the same duration.

The verdict is LATCHED, and it has to be: _on_release clears
saturated_since the instant the queue drops below capacity, so a check
reading only that mark implements the flip and not the recovery -- it
snaps back to pass immediately, which is exactly the oscillation §2.5
exists to prevent. Recovery reads unsaturated_since, which the queue
resets on every re-fill, so a blip during recovery restarts the window
rather than shortening it.

Evaluated inline rather than from the 30-second refresher snapshot, and
§7.2 says why: a 30-second sampler cannot observe a 15-second continuity
window.

READY_FAIL_ON_QUEUE_FULL=false makes the check required=false: still
reported, never flips the verdict. Single-replica deploys have no sibling
to shed to."
```

---

### Task 7: `GET /ready`

**Kind:** additive (a new route; no existing handler is rewritten)

**Files:**
- Modify: `service/src/radar_service/app.py`
- Test: `service/tests/test_ready_route.py`

This task does **not** touch `service.py`; the queue property it needs is added in Task 9, which is where its first consumer lives.

**Interfaces:**
- Consumes: `ReadinessMonitor` from Tasks 5–6; `VERSION`.
- Produces: `GET /ready` → `200` `{"status":"ready",...}` or `503` `{"status":"not_ready",...}`; `app.state.readiness`, initialised to `None` in `build_app`.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_ready_route.py`:

```python
"""/ready over HTTP: status codes, the document, and the no-cache header."""

from __future__ import annotations

from datetime import UTC, datetime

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
                    name="sites_table",
                    kind="static",
                    required=True,
                    status="pass" if self._ready else "fail",
                    detail="163 sites loaded",
                    latency_ms=0.1,
                    checked_at=datetime.now(UTC),
                ),
            )
        )


def _client(monitor: object) -> TestClient:
    app = build_app(config=Config(), service=FakeService())
    app.state.readiness = monitor
    return TestClient(app)


def test_ready_returns_200_and_the_document() -> None:
    resp = _client(FakeMonitor(ready=True)).get("/ready")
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
    assert _client(FakeMonitor()).get("/ready").headers["cache-control"] == "no-store"


def test_ready_asks_the_monitor_every_time() -> None:
    mon = FakeMonitor()
    client = _client(mon)
    client.get("/ready")
    client.get("/ready")
    assert mon.snapshot_calls == 2


def test_ready_answers_503_when_no_monitor_is_wired() -> None:
    """Fail closed on the None branch -- an app built without a monitor.

    This is NOT the bootstrap-window case: main.run() assigns
    app.state.readiness immediately, so production leaves this branch within
    microseconds. The window itself is covered by
    test_an_unbootstrapped_monitor_is_not_ready_and_says_why in Task 5,
    against a real monitor.
    """
    app = build_app(config=Config(), service=FakeService())
    resp = TestClient(app).get("/ready")
    assert resp.status_code == 503
    assert resp.json()["status"] == "not_ready"
    assert resp.json()["checks"] == []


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

In `service/src/radar_service/app.py`, immediately after the `health()` handler:

```python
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
```

- [ ] **Step 4: Run it and watch it pass**

Run: `cd service && uv run pytest tests/test_ready_route.py -q`
Expected: PASS — 6 passed.

- [ ] **Step 5: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, **355 passed**.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/app.py service/tests/test_ready_route.py
git commit -m "feat(api): GET /ready

200 when every required check passes, 503 otherwise, with a body naming
exactly which check failed and why. The 503 body is a readiness document,
not the six-code error envelope: a probe reads status and checks.

Cache-Control: no-store -- a cached readiness answer is worse than none,
because a probe would act on a verdict the service has already
contradicted.

A monitor that has not finished bootstrapping answers not_ready — it reports
a failing `bootstrap` check until every real check has latched, because
app.state.readiness is live long before the thread has run anything — rather
than 500: a service still importing pyart is genuinely not ready, and
failing closed is the only safe reading."
```

---

### Task 8: `GET /metrics`

**Kind:** additive

**Files:**
- Modify: `service/pyproject.toml`
- Create: `service/src/radar_service/metrics.py`
- Modify: `service/src/radar_service/app.py`
- Modify: `docs/running-the-container.md`
- Test: `service/tests/test_metrics.py`

**Interfaces:**
- Produces:
  - `build_meter_provider() -> tuple[MeterProvider, Callable[[], bytes]]` — a FRESH provider and its renderer, for tests
  - `shared_metrics() -> tuple[MeterProvider, Callable[[], bytes], Instruments]` — the process-wide singleton, for `build_app`
  - `Instruments` with `.requests_total`, `.render_duration`
  - `GET /metrics` → `200`, `text/plain; version=0.0.4; charset=utf-8`

**Three conditions from §8.2, each of which bites silently:** an explicit registry (the default is `prometheus_client`'s global `REGISTRY`, which carries the process/platform/GC collectors DRAS excludes); the exporter is Beta; single uvicorn worker permanently (no multiprocessing support, upstream #3747).

**Names are generated, not asserted.** The exporter mangles names. Step 7 captures the authoritative table from real output.

- [ ] **Step 1: Add the dependencies, pinned in one step**

Resolve and pin together so `pyproject.toml` and `uv.lock` cannot disagree.

Run: `cd service && uv add opentelemetry-api opentelemetry-sdk opentelemetry-exporter-prometheus prometheus-client`
Expected: resolution succeeds and `uv.lock` is updated.

Then run: `cd service && uv pip list | grep -Ei "opentelemetry-api|opentelemetry-sdk|opentelemetry-exporter-prometheus|prometheus-client"`
Expected: four versions printed. Edit `service/pyproject.toml` so each of the four uses `==<that version>`, matching the file's existing style, then run `cd service && uv sync`.

Expected: `Audited N packages` with **no `+` or `-` lines** — nothing installed
or removed. **`uv.lock` IS expected to change**, and that is not a failure:
tightening `>=1.44.0` to `==1.44.0` rewrites the `requires-dist` metadata.
Confirm with `git diff service/uv.lock` that the only changes are specifier
strings for those four packages — no version bumps, no hash changes, no other
package touched. Anything else IS a stop.

All four are **direct** dependencies, not transitive: `metrics.py` imports `CollectorRegistry` and `generate_latest` from `prometheus_client`, and Task 9 imports `CallbackOptions` and `Observation` from `opentelemetry.metrics`, which `opentelemetry-api` ships (the SDK does not). The run contract lists all four.

Record the four resolved versions in the task report. **If resolution fails for `>=3.12,<3.13`, report BLOCKED** — do not substitute `prometheus_client` alone as the backend.

- [ ] **Step 2: Confirm the reader accepts an explicit registry**

Run: `cd service && uv run python -c "import inspect; from opentelemetry.exporter.prometheus import PrometheusMetricReader as R; print(inspect.signature(R.__init__))"`
Expected: a signature containing `registry`. At `0.65b0` it is `(self, disable_target_info=False, prefix='', scope_info_enabled=True, *, registry: CollectorRegistry = REGISTRY)`.

**If `registry` is absent from the signature, report BLOCKED** and stop. Without it the reader writes to `prometheus_client`'s global registry, and §8.2's first condition — excluding the `python_*` collectors — cannot be met by construction. Do not work around it by unregistering global collectors; that is a different contract and needs a ruling.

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


def test_recorded_values_appear_in_the_exposition() -> None:
    provider, render = build_meter_provider()
    inst = build_instruments(provider)
    inst.requests_total.add(1, {"source": "l2", "format": "png", "outcome": "ok"})
    body = render().decode()
    assert "radar_requests" in body
    assert 'source="l2"' in body, body[:3000]


def test_default_python_collectors_are_absent() -> None:
    """DRAS excludes these deliberately; the global registry reintroduces them."""
    _provider, render = build_meter_provider()
    body = render().decode()
    assert "python_gc_objects_collected_total" not in body
    assert "python_info" not in body


def test_render_duration_buckets_cover_a_real_render() -> None:
    """A render is 10-16s native and ~40s under Rosetta. OTel's default
    boundaries top out around 10 seconds' worth of millisecond-shaped
    buckets, which would put every render in one bucket."""
    provider, render = build_meter_provider()
    inst = build_instruments(provider)
    inst.render_duration.record(14.0, {"format": "png"})
    body = render().decode()
    assert 'le="15.0"' in body or 'le="15"' in body, body[:3000]


def test_metrics_endpoint_serves_the_exposition() -> None:
    resp = TestClient(build_app(config=Config(), service=FakeService())).get("/metrics")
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

Create `service/src/radar_service/metrics.py`:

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

import threading
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from opentelemetry.exporter.prometheus import PrometheusMetricReader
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

    requests_total: Any
    render_duration: Any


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
```

- [ ] **Step 6: Add the route**

In `service/src/radar_service/app.py`, after the `/ready` handler, with `from radar_service.metrics import shared_metrics` at the top:

```python
    _provider, render_metrics, instruments = shared_metrics()
    app.state.metrics = instruments

    # /health, /ready and /metrics are registered BEFORE /v1/scan/{site} and
    # must stay that way: §7.6 mechanism 5 requires the probe routes to be
    # ahead of, and exempt from, any middleware on the render path. There is
    # no such middleware today, which is exactly why this comment exists --
    # the first one added would otherwise silently make the probes wait behind
    # a 40-second render.
    @app.get("/metrics")
    async def metrics() -> Response:
        """Prometheus text exposition. Requires nothing external."""
        return Response(
            content=render_metrics(),
            media_type="text/plain; version=0.0.4; charset=utf-8",
            headers={"Cache-Control": "no-store"},
        )
```

- [ ] **Step 7: Run it, then capture the authoritative name table**

Run: `cd service && uv run pytest tests/test_metrics.py -q`
Expected: PASS — 5 passed.

Run:
```bash
cd service && uv run python -c "
from radar_service.metrics import build_meter_provider, build_instruments
p, render = build_meter_provider()
i = build_instruments(p)
i.requests_total.add(1, {'source':'l2','format':'png','outcome':'ok'})
i.requests_total.add(1, {'source':'l2','format':'png','outcome':'internal'})
i.render_duration.record(14.0, {'source':'l2','format':'png'})
print(render().decode())
"
```
Expected: Prometheus text.

Add it to `docs/running-the-container.md` as a new section numbered **`## 6.`**,
placed immediately before the existing `## 6. Tear down` (which Task 9 Step 11
renumbers to `## 8.`). Use exactly this skeleton — only the **values** in the
table come from the run above:

````markdown
## 6. Exported metric names

Generated from real `/metrics` output, not copied from the design. The
exporter mangles names (`_resolve_metric_name` → prefix + `sanitize_full_name`,
`map_unit()`, `_populate_counter_family` appending `_total`), so every
`radar_*` name in the design is intent, not contract.

Every series also carries `otel_scope_name="radar"`, `otel_scope_schema_url=""`
and `otel_scope_version=""`, and the exposition opens with a `target_info`
series whose `service_instance_id` is random per process. Both are
`PrometheusMetricReader` defaults (`scope_info_enabled=True`,
`disable_target_info=False`) and both will appear in your dashboards.

| Exported name | Type | Labels beyond `otel_scope_*` |
|---|---|---|
| `target_info` | gauge | `service_instance_id`, `service_name`, `service_version`, `telemetry_sdk_*` |
| `radar_requests_total` | counter | `source`, `format`, `outcome` |
| `radar_render_duration_seconds_bucket` / `_count` / `_sum` | histogram | `source`, `format`, `le` |
| `radar_dependency_up` | gauge | `name`, `kind` |
| `radar_dependency_check_duration_seconds` | gauge | `name` |
| `radar_dependency_last_success_timestamp_seconds` | gauge | `name` |
| `radar_render_queue_depth` | gauge | — |
| `radar_render_queue_capacity` | gauge | — |
| `radar_render_workers_busy` | gauge | — |

`radar_render_duration_seconds` measures **the whole request**, not just the
render: it is recorded around `service.serve()`, so a cache hit lands in the
0.5s bucket beside a 14s cold render. Expect a bimodal distribution and do not
read p99 as render cost.

`radar_dependency_up{kind="startup",name="bootstrap"}` exists only during the
~60s after a restart and then disappears. Prometheus holds a vanished gauge's
last value for 5 minutes, so write alerts as
`radar_dependency_up{kind!="startup"} == 0` rather than matching every series.
````

**If the captured names differ from the table**, the table is wrong and the
run is right: correct the table and note it in the report.

- [ ] **Step 8: Full suite and linters**

Run: `task test`
Expected: PASS, 0 warnings, **360 passed**. If the new dependency emits an import-time warning, add a `filterwarnings` entry scoped to that exact message with a comment naming the upstream cause — never a bare `ignore`.

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`. If `mypy --strict` flags the OTel imports as untyped, add `# type: ignore[import-untyped]` on those lines only (Global Constraint 11). `prometheus_client` ships `py.typed` and must not get one.

- [ ] **Step 9: Commit**

```bash
git add service/pyproject.toml service/uv.lock service/src/radar_service/metrics.py service/src/radar_service/app.py service/tests/test_metrics.py docs/running-the-container.md
git commit -m "feat(api): GET /metrics via one OTel MeterProvider

Prometheus text exposition from a single MeterProvider with one
PrometheusMetricReader attached. Instruments are defined exactly once, so
adding the OTLP reader later is one more argument rather than a second
definition of every counter.

An explicit CollectorRegistry, never prometheus_client's global REGISTRY,
which carries the process, platform and GC collectors this service
deliberately excludes.

No s3_errors counter. DRAS exported renderer_s3_errors_total, but the
request path cannot tell an S3 failure from any other -- a failed listing
or download raises internal, and so does an oversized payload, while
no_recent_scan means discovery succeeded and the radar was quiet. Counting
those would page on quiet weather and stay silent through a bucket outage.
radar_requests{source,outcome} carries the same knowledge honestly.

Render duration uses explicit second-shaped buckets. The SDK's defaults are
millisecond-shaped and top out near 10s, so every 10-16s render would land
in one bucket and the histogram would say nothing.

One process-wide provider rather than one per build_app(): each registers
an atexit hook that keeps it alive, so per-app construction both
contradicts §8.2 and accumulates across a test session.

Exported names are generated from real output into the deployment docs: the
exporter mangles names, so the design's radar_* names are intent."
```

---

### Task 9: Wire it into the process, export §7.4's metrics, and smoke it

**Kind:** refactor (rewrites `main.run()` and the `scan` handler's error path)

**Files:**
- Modify: `service/src/radar_service/service.py`, `main.py`, `app.py`, `metrics.py`
- Modify: `taskfile.yml`, `.claude/CLAUDE.md`, `docs/running-the-container.md`
- Test: `service/tests/test_readiness_wiring.py`

**Interfaces:**
- Consumes: everything from Tasks 1–8.
- Produces: `RadarService.queue -> RenderQueue`; `metrics.register_observables(provider, monitor, queue)`; a started monitor on `app.state.readiness`.

**§7.4's metrics are observable, not recorded.** `radar_dependency_up`, `radar_dependency_check_duration_seconds`, `radar_dependency_last_success_timestamp_seconds`, `radar_render_queue_depth`, `radar_render_queue_capacity` and `radar_render_workers_busy` are all *derived from state that already exists* — the monitor's snapshot and the queue's counters. Recording them from the request path would duplicate that state; an OTel observable gauge reads it at scrape time instead. `snapshot()` performs no I/O, so a scrape stays cheap.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_readiness_wiring.py`:

```python
"""The queue reaches the monitor, §7.4's gauges export, and the request path counts."""

from __future__ import annotations

from datetime import UTC, datetime

from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.metrics import build_instruments, build_meter_provider, register_observables
from radar_service.readiness.model import CheckResult, ReadinessSnapshot
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService

from .test_app import FakeService
from .test_service import FakeRenderer, FakeSource


def test_service_exposes_its_queue() -> None:
    """The monitor needs the LIVE queue; a second one would report nothing."""
    queue = RenderQueue(workers=1, depth=1, timeout=1.0)
    svc = RadarService(
        config=Config(),
        sources={"l2": FakeSource()},
        cache=PayloadCache(max_bytes=1000, max_entries=4),
        queue=queue,
        renderer_factory=lambda name: FakeRenderer(),
    )
    assert svc.queue is queue


class _StubMonitor:
    """A monitor whose one check is FAILING but which has succeeded before.

    That combination is the interesting one: dependency_up must read 0 and
    last_success must still carry a timestamp.
    """

    def snapshot(self) -> ReadinessSnapshot:
        return ReadinessSnapshot(
            checks=(
                CheckResult(
                    name="s3_l2",
                    kind="network",
                    required=True,
                    status="fail",
                    detail="connect timeout",
                    latency_ms=5001.0,
                    checked_at=datetime.now(UTC),
                ),
            )
        )

    def last_pass(self) -> dict[str, datetime]:
        return {"s3_l2": datetime(2026, 9, 21, 12, 0, tzinfo=UTC)}


def test_dependency_gauges_export_every_check() -> None:
    """§7.4: every check is exported so failures are visible before a probe flips."""
    provider, render = build_meter_provider()
    register_observables(provider, _StubMonitor(), RenderQueue(workers=2, depth=2, timeout=1.0))
    body = render().decode()
    assert "radar_dependency_up" in body
    assert 'name="s3_l2"' in body
    assert "radar_dependency_check_duration_seconds" in body
    # Retained: s3_l2 is FAILING and its last success must still be exported,
    # because "how long has it been down?" is the question this answers.
    assert "radar_dependency_last_success_timestamp_seconds" in body, body[:3000]


def test_queue_gauges_export() -> None:
    provider, render = build_meter_provider()
    register_observables(provider, _StubMonitor(), RenderQueue(workers=2, depth=2, timeout=1.0))
    body = render().decode()
    assert "radar_render_queue_depth" in body
    assert "radar_render_queue_capacity" in body
    assert "radar_render_workers_busy" in body


def test_the_request_path_counts_a_successful_scan() -> None:
    """Exercises the ROUTE, not the instrument: this is what Task 9 changes."""
    provider, render = build_meter_provider()
    app = build_app(config=Config(), service=FakeService())
    app.state.metrics = build_instruments(provider)

    assert TestClient(app).get("/v1/scan/ATX", params={"format": "png"}).status_code == 200

    body = render().decode()
    assert 'outcome="ok"' in body, body[:3000]
    assert 'source="l2"' in body, body[:3000]


def test_the_request_path_labels_a_failure_with_its_error_code() -> None:
    """A saturated service must be distinguishable from a failing one."""
    provider, render = build_meter_provider()
    svc = FakeService()
    svc.error = ServiceError("queue_full", "render queue is saturated")
    app = build_app(config=Config(), service=svc)
    app.state.metrics = build_instruments(provider)

    assert TestClient(app).get("/v1/scan/ATX", params={"format": "png"}).status_code == 503

    assert 'outcome="queue_full"' in render().decode()
```

- [ ] **Step 2: Run it and watch it fail**

Run: `cd service && uv run pytest tests/test_readiness_wiring.py -q`
Expected: FAIL — `ImportError: cannot import name 'register_observables'`. All five fail.

- [ ] **Step 3: Expose the queue**

In `service/src/radar_service/service.py`, inside `class RadarService`, directly after `__init__`:

```python
    @property
    def queue(self) -> RenderQueue:
        """The live render queue.

        Public because the readiness monitor evaluates saturation from THIS
        queue's monotonic marks; a second queue would report one nothing
        runs on.
        """
        return self._queue
```

- [ ] **Step 4: Add §7.4's observable gauges**

Append to `service/src/radar_service/metrics.py`. Two import edits first, both
exactly as written — `metrics.py` already has `from collections.abc import
Callable` and a block of `opentelemetry` imports, and adding either name on a
fresh line is a `ruff` `I001` failure (enabled, Global Constraint 9).

Merge `Iterable` into the existing `collections.abc` line:

```python
from collections.abc import Callable, Iterable
```

and add the `opentelemetry.metrics` line **between** `...exporter.prometheus`
and `...sdk.metrics`, which is where alphabetical order puts it:

```python
from opentelemetry.exporter.prometheus import PrometheusMetricReader
from opentelemetry.metrics import CallbackOptions, Observation
from opentelemetry.sdk.metrics import MeterProvider
```

`Iterable[Observation]` return annotations are **required**, not optional:
`mypy --strict` rejects a nested `def` that annotates its parameter and not
its return (`no-untyped-def`), and `ruff --fix` cannot add one. The three
one-line `lambda`s below need no annotation — mypy exempts lambdas and infers
their type from `callbacks`.

```python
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
```

- [ ] **Step 5: Record on the request path**

In `service/src/radar_service/app.py`'s `scan` handler, replace the `try` block around `service.serve` with the following. `time` is already imported at the top of the module (line 14) — do not re-import it.

```python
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
```

`app.state.metrics` is always set by `build_app` (Task 8 Step 6), so no `getattr` guard is needed; a missing attribute would be a wiring bug worth surfacing loudly.

- [ ] **Step 6: Start the monitor in the entry point**

In `service/src/radar_service/main.py`, after the existing startup-footprint log and before `uvicorn.run(...)`, replacing `build_app(config)`'s inline use:

```python
    app = build_app(config)
    # start() spawns a thread and returns: the static and startup checks take
    # tens of seconds, and §7.4 prescribes a startup probe on /ready for
    # exactly that. Blocking here would delay the listener bind, which no
    # probe can observe.
    monitor = ReadinessMonitor(config=config, queue=app.state.service.queue)
    monitor.start()
    app.state.readiness = monitor
    register_observables(shared_metrics()[0], monitor, app.state.service.queue)
    # The one real caller of stop(); the thread is a daemon, so this only
    # shortens shutdown rather than enabling it.
    atexit.register(monitor.stop)

    uvicorn.run(
        app,
        host="0.0.0.0",  # noqa: S104 - container-facing listener
        port=config.port,
        workers=1,
        limit_concurrency=512,
    )
```

with these added to the imports:

```python
import atexit

from radar_service.metrics import register_observables, shared_metrics
from radar_service.readiness import ReadinessMonitor
```

Then `cd service && uv run ruff check --fix src/radar_service/main.py` to settle
their placement. Expected: `All checks passed!`.

- [ ] **Step 7: Run the tests**

Run: `cd service && uv run pytest tests/test_readiness_wiring.py -q`
Expected: PASS — 5 passed.

Run: `task test`
Expected: PASS, 0 warnings, **365 passed**.

- [ ] **Step 8: Extend the smoke test**

In `taskfile.yml`, inside `smoke:wire`, insert these commands **immediately
after the `/health` line and before the `--max-time 180` PNG render**, not at
the end of the block.

**Position is load-bearing.** `smoke:up` waits only on `/health`, so before M2
nothing else ran at container start. Now the readiness thread is importing
Py-ART, reading 71,806 shapefile records and rendering its own PNG+GeoJSON. Put
the wire render first and the two compete for CPU under emulation, and the
render's own `--max-time 180` becomes the timeout most likely to blow — failing
as what looks like a render regression. Draining the bootstrap first removes the
contention entirely and costs nothing: the poll breaks on its first success.

**The budget is 180 seconds.** Bootstrap measures ~17 s natively (`pyart_import`
~2 s, `cartopy_cache` ~2 s, `smoke_render` ~13 s, S3 ~1 s). Under the
`linux/amd64` emulation this image runs on, `.claude/CLAUDE.md`'s own 10–16 s →
~40 s ratio puts that near 60 s. 180 s leaves room for a constrained runner
without ever being reached on a healthy service.

**Every check is a hard gate — `X && echo ok` is not one.** `set -e` does not
abort on a failing left operand of `&&`; that is explicit in both bash and
POSIX `sh`, and `sh -c 'set -e; false | grep -q x && echo NO; echo REACHED'`
prints `REACHED`. So a check written that way prints one fewer `ok` line in a
40-line log and **exits 0**. Nobody reads a missing line. Every new check below
uses `|| { echo FAIL...; exit 1; }`.

```yaml
        for i in $(seq 1 180); do
          curl -sf http://localhost:{{.PORT}}/ready | grep -q '"status":"ready"' && break
          [ "$i" = "180" ] && { echo "  FAIL /ready never became ready"; curl -s http://localhost:{{.PORT}}/ready; exit 1; }
          sleep 1
        done
        echo "  ok  /ready reports ready"
        curl -sf http://localhost:{{.PORT}}/ready | grep -q '"name":"smoke_render"' \
          || { echo "  FAIL /ready does not enumerate smoke_render"; exit 1; }
        echo "  ok  /ready enumerates its dependencies"
        curl -sf http://localhost:{{.PORT}}/metrics | grep -q 'radar_dependency_up' \
          || { echo "  FAIL /metrics does not export radar_dependency_up"; exit 1; }
        echo "  ok  /metrics exports dependency gauges"
```

The `/metrics` assertion targets `radar_dependency_up`, which an observable
gauge reports on every scrape, rather than a request counter that only exists
once a scan has been served — so the check does not depend on a scan having run.

**Note for a restricted network:** with the default `READY_REQUIRE_SOURCES=l2,l3`
the poll needs **both** NOAA buckets listable, even though the wire checks below
exercise only `source=l2`. If the poll times out, the printed document names the
failing bucket; a `s3_l3` failure is an environment problem, not a code one.

- [ ] **Step 9: Make the four existing wire checks gate too**

The same `X && echo ok` shape is already on `taskfile.yml:92, 94, 95, 96` —
`/health`, `real PNG`, `error envelope` and `min_dbz rejected` all print one
fewer line and exit 0 on failure. Step 10 is about to write "Ten checks, **all
of which must pass**" into `.claude/CLAUDE.md`, which is the repo's own argument
that `task smoke` is the thing a green unit suite cannot replace. Shipping that
sentence over four checks that cannot fail is worse than not writing it.

Rewrite each of the four in the same shape as the new ones — the `&&` becomes
`||` with a `FAIL` message and `exit 1`, and the `ok` line moves to its own
command:

```yaml
        curl -sf http://localhost:{{.PORT}}/health | grep -q '"status":"ok"' \
          || { echo "  FAIL /health"; exit 1; }
        echo "  ok  /health"
```

and likewise for `file /tmp/smoke.png | grep -q 'PNG image data'`,
`grep -q '"error":"unknown_site"'` and `grep -q '"error":"unsupported"'`. The
`bad config exits non-zero` check on lines 97-99 already gates correctly and is
not touched.

Run: `task smoke`
Expected: the same eight `ok` lines under `== wire ==` as before this step.

- [ ] **Step 10: Update `.claude/CLAUDE.md`**

**Replace the whole numbered list** (currently eight items, under a sentence
saying "Ten") with the ten below, and the two sentences around it. The list is
rewritten rather than appended to for three reasons, all of which are wrong in
the file today: it was never in run order, it claims a GeoJSON check that
`smoke:wire` does not perform, and its count did not match its own length.

Replace line 79, `It builds the image, starts the container, runs five
wire-level checks and`, with:

```markdown
It builds the image, starts the container, runs eight wire-level checks and
```

Replace the list, and the sentence introducing it on line 81, with exactly
this — in the order the checks actually run:

```markdown
everything down even when a check fails. Ten checks, in run order, all of
which must pass:

1. `/health` returns 200
2. **`/ready` reports `ready`** once the monitor has bootstrapped
3. **`/ready` enumerates every dependency by name**, including `smoke_render`
4. **`/metrics` exports the dependency gauges**
5. A **real PNG** comes back for `format=png`
6. An **error path** returns the envelope with a code from the closed set
7. `?min_dbz=` is rejected on `format=png` rather than silently ignored
8. A **bad env value exits non-zero** rather than starting — Global Constraint
   9, and the one Blocking finding of the M1 whole-branch review
9. The viewer loads every frame with no page error
10. **At least 500 pixels are painted onto the map**
```

Then replace the paragraph beginning "Check 8 is the one that matters" with:

```markdown
Check 10 is the one that matters, and the reason `tools/viewer` exists: 1–9
all pass on a response that is valid and still renders blank. A valid PNG of
a blank map is still a broken render.
```

The GeoJSON item is **deleted, not reinstated.** `smoke:wire` has never
checked GeoJSON, and adding that check is not in M2's scope; a contract
document that lists a check nobody runs is worse than one that lists eight.

And one edit outside that file: `taskfile.yml:63`'s comment "Five wire-level
checks, then the viewer" → "Eight wire-level checks, then the viewer".

In the "Not yet built" section, replace the contents with:

```markdown
The Go client module (`github.com/jacaudi/radar/client`) that both parents
import, OTLP metric push and traces (§8.2 Sink 1, §8.3), and the archiving
subsystem (`ARCHIVE_URI`, and the `archive_dest` readiness check that appears
only when it is set).
```

- [ ] **Step 11: Document both routes**

Add this section to `docs/running-the-container.md` as **`## 7.`**, directly
after the `## 6. Exported metric names` section Task 8 Step 7 added, then
renumber the existing `## 6. Tear down` heading to `## 8. Tear down`. The file
numbers every section `## 0.` through `## 6.`; leaving the two new ones
unnumbered would break that. It is otherwise literal; do not paraphrase it.

````markdown
## Probes: `/health`, `/ready`, and `/metrics`

`/health` is **liveness**: it touches no dependency, performs no I/O, and
answers in milliseconds. The image's `HEALTHCHECK` uses it.

`/ready` is **readiness**: `200` when every required check passes, `503`
otherwise, with a body naming each dependency and why it failed.

```bash
curl -s http://localhost:8080/ready | jq '.status, (.checks[] | {name, status, detail})'
```

**Do not wire a container healthcheck or a restart policy to `/ready`.** It
reports `not_ready` on sustained queue saturation by design — that is load
shedding, so a Kubernetes readiness probe withdraws the replica and siblings
absorb the traffic. A restart policy would instead kill a merely-busy
container, destroying every in-flight render and making the next pod's
overload worse.

Py-ART and cartopy imports plus the startup smoke render take tens of
seconds, so deployments need a **startup probe** on `/ready` with a generous
failure threshold. The other two are specified rather than left to kubelet
defaults, which would silently break the designed 15-second hysteresis — at
`periodSeconds: 10, failureThreshold: 3` withdrawal lags to ~45 s and
restoration to ~25 s:

```yaml
startupProbe:
  httpGet: { path: /ready, port: 8080 }
  periodSeconds: 5
  failureThreshold: 30          # ~2.5 min for imports + smoke render
livenessProbe:
  httpGet: { path: /health, port: 8080 }
  periodSeconds: 10
  timeoutSeconds: 5
  failureThreshold: 6           # ~1 min before a restart means something
readinessProbe:
  httpGet: { path: /ready, port: 8080 }
  periodSeconds: 5
  failureThreshold: 2
  successThreshold: 1
```

### Readiness configuration

| Variable | Default | Meaning |
|---|---|---|
| `READY_REQUIRE_SOURCES` | `l2,l3` | Which source checks gate readiness. DRAS uses only Level II and Stormglass only Level III, so a Level III outage should not withdraw a DRAS-only deployment. A non-required check still runs and is still reported. |
| `READY_CACHE_SECONDS` | `30` | Refresher interval for network checks. A result older than 3× this is reported `stale` and counts as failing. |
| `READY_FAIL_ON_QUEUE_FULL` | `true` | Whether sustained saturation flips readiness. |
| `READY_QUEUE_SATURATED_SECONDS` | `15` | Hysteresis window, in **both** directions. |

**On the `render_queue` denominator.** The check's detail reads
`"<depth>/<capacity> queued"`, and `capacity` is `RENDER_WORKERS +
RENDER_QUEUE_DEPTH` — total admitted work in flight, not the queue depth
alone. At the defaults that is `12`, not `8`. `radar_render_queue_capacity`
carries the same number, so an alert written against `RENDER_QUEUE_DEPTH`
would be wrong by the worker count.

**Single-replica deployments must set `READY_FAIL_ON_QUEUE_FULL=false`.**
There is no sibling to shed to, so withdrawing the only endpoint turns a
slowdown into a hard outage. Raise the replica count and the default becomes
correct again.

`/metrics` serves Prometheus text exposition and requires nothing external.
````

- [ ] **Step 12: Run the full smoke test**

Run: `task smoke`
Expected: exit 0, with the three new `ok` lines. This builds the image, so it also exercises the fixture shipping in the wheel (Task 4) and the monitor starting in the real process.

**If `/ready` never becomes ready**, read the printed document: it names the failing check. A `cartopy_cache` or `mpl_configdir` failure inside the container but not on the host is a real packaging bug and the point of the check — report it rather than loosening the poll.

- [ ] **Step 13: Linters and commit**

Run: `task lint`
Expected: `All checks passed!` and `Success: no issues found`.

```bash
git add service/src/radar_service/service.py service/src/radar_service/metrics.py \
        service/src/radar_service/app.py service/src/radar_service/main.py \
        service/tests/test_readiness_wiring.py \
        taskfile.yml .claude/CLAUDE.md docs/running-the-container.md
git commit -m "feat(readiness): start the monitor, export §7.4's metrics, smoke both

RadarService exposes its queue so the monitor evaluates saturation from the
queue work actually runs on. The monitor starts on a background thread and
main.run() proceeds straight to the bind: startup checks take tens of
seconds, and §7.4 prescribes a startup probe on /ready for exactly that.

§7.4's dependency and queue gauges are OBSERVABLE, read at scrape time from
the monitor's snapshot and the queue's counters, because every value is
derived from state that already exists -- recording them from the request
path would keep the same numbers in two places. The queue gauges make
saturation alertable well before it would flip a probe, which is the
outcome readiness shedding is usually reached for.

The request path counts outcomes with the error code as the label, so a
saturated service is distinguishable from a failing one on a dashboard, and
carries source as a second label so an S3 failure (outcome="internal") is
attributable to the bucket it came from. There is no separate s3_errors
counter: the handler cannot distinguish an S3 failure from any other
"internal", and no_recent_scan means discovery succeeded against a quiet
radar.

task smoke polls /ready rather than reading it once: the bootstrap runs on
a thread and a PNG render takes ~40s under emulation. The /metrics
assertion targets an observable gauge, so it does not depend on a scan
having been served earlier in the block.

The container HEALTHCHECK still uses /health."
```

---

## Self-review

**1. Spec coverage.**

| Spec element | Task |
|---|---|
| §7.2's nine checks | 3 (four static), 4 (smoke_render), 5 (two network), 6 (render_queue) |
| §7.2 check kinds, and static retry by the refresher | 5 |
| §7.2 staleness at 3 × TTL, reported and failing, on a monotonic clock | 5 |
| §7.3 `READY_REQUIRE_SOURCES` | 1 (parse), 5 (applies it) |
| §2.5 symmetric hysteresis, both directions, from monotonic marks | 6 |
| §2.5 `READY_FAIL_ON_QUEUE_FULL=false` reports but never flips | 6 |
| §7.4 every check exported to Prometheus; queue depth/capacity/busy | 9 |
| §7.4 startup + liveness + readiness probe wiring | 9 (literal YAML, values from §7.6) |
| §8.2 one MeterProvider, Prometheus reader, explicit registry, single worker | 8 |
| §8.2 generated name table | 8 step 7 |
| §8.2 OTLP push, §8.3 traces | Out of scope (run contract); the reader list is the extension point |
| §7.6 under-load probe test | Out of scope, ruled in the header: it belongs to §9's test plan and needs a load harness this branch does not build |
| `archive_dest` | Out of scope, ruled: `ARCHIVE_URI` does not exist and §7.2 makes the check conditional on it |

**2. Placeholder scan.** No "TBD", no "add error handling", no "similar to Task N". Two steps have runtime-dependent outcomes — Task 8 Step 2 (reader signature) and Task 4 Step 11 (wheel contents) — and each names every branch, including a BLOCKED outcome where no safe default exists.

**3. Type consistency.** `CheckResult` field names are identical across Tasks 2–6 and 9. `ReadinessMonitor(config=, queue=, clock=)` is constructed identically in Tasks 5, 6 and 9. `_render_queue_check` is introduced once, in Task 6, returning `CheckResult` — Task 5 never declares a placeholder, so there is no optional-return scaffolding to clean up. `STATIC_CHECKS` is `(name, function)` pairs in Task 3 and is destructured that
way in Task 5's `bootstrap()`, `refresh()` and both static-retry tests.
`Instruments` attribute names in Task 8 match every recording site in Task 9,
and neither declares an `s3_errors_total`. `smoke_fixture_path()` is defined in Task 4 and used in Tasks 4 and 9.

**4. Test counts.** Recounted from this document: every "tests added" figure
is the number of `def test_` in that task's test block (10, 8, 10, 3, 13, 11,
6, 5, 5), and every running total in a task's `Expected:` line is copied from
the header table rather than derived again. Three tasks grew against the
previous revision, each for a defect this plan now guards: Task 2's empty
document (`all()` over nothing is True), Task 3's cold cartopy cache (a check
that downloads what it cannot find), Task 5's un-bootstrapped monitor, its
vanishing `bootstrap` entry, and its retained last-pass timestamp, and Task
1's `_VALID_SOURCES` drift guard.
