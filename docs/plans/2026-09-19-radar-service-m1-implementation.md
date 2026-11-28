# radar M1 — Walking Skeleton Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A running `radar` service that serves real NEXRAD scans across the full 2×2 matrix (Level II and Level III sources × PNG and GeoJSON outputs) over the v1 wire contract, with the byte-budgeted cache and the bounded render queue in place.

**Architecture:** One FastAPI service. Two protocols with two implementors each — `Source` (`level2`, `level3`) owns where bytes come from, `Renderer` (`png`, `geojson`) owns what goes on the wire — joined by a source-agnostic `DecodedScan`. A request flows: validate → `source.latest()` (TTL-cached discovery) → cache lookup → bounded render queue → download → decode → render. Adding a third source or renderer is a new file plus a registry entry, never an edit to an existing sibling.

**Tech Stack:** Python 3.12, FastAPI, uvicorn, Py-ART 2.2.5, matplotlib 3.11.1 (Agg), cartopy 0.24.1, geojsoncontour, boto3 (anonymous), numpy 2.1.3. Managed with `uv` + hatchling, `src/` layout. Tests: pytest + moto[s3]. Task runner: go-task (`taskfile.yml`).

**Spec:** `docs/designs/2026-09-18-radar-service-design.md`

**Milestone scope.** This plan is M1 of three. **In scope:** everything above plus `/health` (liveness only). **Explicitly out of scope, do not build:** the raw archive (§2.6), `/ready` and its seven dependency checks (§7), `/metrics` and all observability (§8), the Go client (§4), the Dockerfile, CI, and deployment manifests (§11), and the parent-repo migrations (§10 Phases 2–4). A task that seems to need one of these is wrong; build the smallest thing that satisfies its own `Expected:` values.

**Run contract:**
- Integration when the branch is done: **(a) merge locally into the base branch**, then remove the worktree.
- Base branch: **`main`**.
- Remote and forge: **none** — this repository has no `origin`. Option (b) push/PR is not available and must not be attempted.
- Is this a repository the user owns: **N/A** — no remote exists. Creating one is out of scope for this run.
- Direct push to the base branch: **never**. The base branch changes only through the local merge above.
- Branch name: **`feat/radar-service-m1`**; worktree at `<repo>/.worktrees/feat/radar-service-m1`.
- Sanctioned test command: **`task test`** (created by Task 1; before Task 1 completes there is no test command).
- Sanctioned environment: **host toolchain** — there is no `.devcontainer/`. `task`, `uv`, `go`, `docker`, `gh` are installed.
- New dependencies: allowed only with a present requirement, pinned to an exact version, and named in the builder's report.
- Boundaries: 8 hours wall clock; dispatch cap `6 × tasks + 6`; pause after 2 hours with no task completing.
- Worktree after the merge: **remove it**.

---

## Global Constraints

Every task's requirements implicitly include this section. Values are copied verbatim from the spec.

1. **Python 3.12**, pinned. Not 3.13, not 3.14. `requires-python = ">=3.12,<3.13"`.
2. **Py-ART pinned to `arm-pyart==2.2.5`.** DRAS's renderer runs 1.19.5; every ported behavior must be re-verified against 2.2.5 rather than assumed.
3. **`MPLBACKEND=Agg`** set before any matplotlib import, in process and in tests.
4. **All S3 reads are anonymous** (`botocore.UNSIGNED`). No credentials are read or required anywhere in M1.
5. **Error codes are exactly these six**, with these statuses: `unknown_site` 400, `unsupported` 400, `no_recent_scan` 404, `decode_failed` 502, `queue_full` 503, `internal` 500. Error bodies are always `{"error": "<code>", "detail": "<short human string>"}` and never contain S3 keys, bucket names, or tracebacks.
6. **`vcp` is a non-null `int` on both source paths.** Level III exposes it at `NEXRADLevel3File.prod_descr["vcp"]`.
7. **Never assume Py-ART sorts Level II sweeps by elevation.** It returns VCP order. Use the explicit selection rule in Task 6.
8. **`{site}` accepts the 3-char code or the 4-char ICAO, case-insensitively.** Level II keys on ICAO, Level III on the 3-char code.
9. **Config is environment-only, validated at startup.** A misconfigured service must fail to start, never start degraded.
10. **Type checking is strict.** `mypy --strict` passes on `src/`. Third-party *imports* without stubs use `# type: ignore[import-untyped]` at the import line. A narrow `# type: ignore[<code>]` on a call site is also allowed where a dependency is unannotated (numpy's `np.ma.filled` is the known case) — always with the specific error code, never a bare `# type: ignore`. If mypy reports an ignore as *unused*, delete it rather than adding another.
11. **Lint:** ruff with the rule set in Task 1. `task lint` passes at the end of EVERY task. When `ruff check` or `ruff format --check` fails, run `task fmt` and re-run `task lint`; that clears formatting and safe fixes. A violation that survives `task fmt` is unsafe-fix-only and must be fixed by hand — do not add a blanket `# noqa`, and delete any `# noqa` ruff reports as unused (RUF100).
12. **TDD is mandatory.** Every task writes a failing test first and shows the failure output before implementing. A report without failing-test-first evidence is incomplete.
13. **Commit at the end of every task**, with the task number in the message.
14. **The suite is slow by nature, and that is not a hang.** A PNG render is
    10–16 seconds; Level II discovery fans out 1000 `list_objects_v2` calls.
    Expect Tasks 6, 9, and 13 to run for minutes. Never shorten a timeout or
    delete a render test to make the suite faster.

---

## File Structure

```
radar/
  sites.json                          # Task 2 — 163 sites, code + icao + coords (16 non-K)
  taskfile.yml                        # Task 1 — test / lint / fmt
  service/
    pyproject.toml                    # Task 1 — deps, ruff, mypy, pytest config
    src/radar_service/
      __init__.py                     # Task 1
      version.py                      # Task 1 — VERSION
      errors.py                       # Task 3 — ServiceError + the six codes
      config.py                       # Task 3 — env Config, startup validation
      sites.py                        # Task 2 — load/normalize/validate/nearest
      model.py                        # Task 4 — ScanRef, DecodedScan, RenderOptions, Metadata
      cache.py                        # Task 10 — one byte-budgeted LRU (payload + metadata)
      renderqueue.py                  # Task 11 — bounded executor + saturation marks
      service.py                      # Task 12 — orchestration
      app.py                          # Task 13 — FastAPI routes
      main.py                         # Task 13 — process entry point
      sources/
        __init__.py                   # Task 5 — registry
        base.py                       # Task 5 — Source protocol
        level3.py                     # Task 5
        level2.py                     # Task 6
      renderers/
        __init__.py                   # Task 7 — registry
        base.py                       # Task 7 — Renderer protocol
        geojson.py                    # Task 7
        basemap.py                    # Task 8 — ported from DRAS
        furniture.py                  # Task 8 — ported from DRAS
        views.py                      # Task 8 — ported from DRAS station_views.py
        style.py                      # Task 8 — deployment-wide PNG styling
        png.py                        # Task 9 — ported from DRAS render.py
    tests/
      __init__.py                     # Task 1
      fixtures/
        __init__.py                   # Task 1
        KATX_test.ar2v.gz             # Task 1 — copied from dras
        TLX_N0B.nids                  # Task 1 — copied from stormglass
        README.md                      # Task 1 — provenance for both
      test_version.py                 # Task 1
      test_sites.py                   # Task 2
      test_errors.py test_config.py   # Task 3
      test_model.py                   # Task 4
      test_level3.py                  # Task 5
      test_level2.py                  # Task 6
      test_geojson.py                 # Task 7
      test_renderer_support.py        # Task 8 — style, views, colormap, peaks
      test_png.py                     # Task 9
      test_cache.py                   # Task 10
      test_renderqueue.py             # Task 11
      test_service.py                 # Task 12
      test_app.py                     # Task 13 — routes, encodings, error mapping
      test_matrix.py                  # Task 13 — the 2×2 matrix end to end
```

**Reference sources for the port tasks** (read-only; never modify these repos):
- DRAS renderer: `/Users/acaudill/Projects/github/dras/renderer/src/dras_renderer/`
- DRAS fixture: `/Users/acaudill/Projects/github/dras/renderer/tests/fixtures/KATX_test.ar2v.gz`
- Stormglass sidecar: `/Users/acaudill/Projects/github/stormglass/radar/`
- Stormglass fixture: `/Users/acaudill/Projects/github/stormglass/radar/tests/fixtures/TLX_N0B.nids`
- Stormglass site table: `/Users/acaudill/Projects/github/stormglass/internal/radar/sites.go`

---

### Task 1: Project scaffolding, test harness, and fixtures

**Files:**
- Create: `service/pyproject.toml`
- Create: `taskfile.yml`
- Create: `service/src/radar_service/__init__.py`
- Create: `service/src/radar_service/version.py`
- Create: `service/tests/__init__.py`
- Create: `service/tests/fixtures/__init__.py`
- Create: `service/tests/fixtures/README.md`
- Copy: `service/tests/fixtures/KATX_test.ar2v.gz`, `service/tests/fixtures/TLX_N0B.nids`
- Test: `service/tests/test_version.py`

**Interfaces:**
- Consumes: nothing.
- Produces: `radar_service.version.VERSION: str`. The `task test`, `task lint`, and `task fmt` commands every later task runs.

- [ ] **Step 1: Create the package layout and `pyproject.toml`**

Create `service/pyproject.toml` with exactly this content:

```toml
[project]
name = "radar-service"
version = "0.0.0"  # real version is injected at build time from the git tag
requires-python = ">=3.12,<3.13"
description = "Unified NEXRAD Level II / Level III rendering service"
readme = "README.md"
license = { text = "MIT" }
dependencies = [
    "fastapi==0.141.1",
    "uvicorn[standard]==0.52.4",
    "arm-pyart==2.2.5",
    "boto3==1.43.46",
    "botocore==1.43.46",
    "geojsoncontour==0.5.1",
    "matplotlib==3.11.1",
    "cartopy==0.24.1",
    "adjustText==1.3.0",
    "numpy==2.1.3",
]

[project.scripts]
radar-service = "radar_service.main:run"

[build-system]
requires = ["hatchling"]
build-backend = "hatchling.build"

[tool.hatch.build.targets.wheel]
packages = ["src/radar_service"]
# NOTE: the wheel force-include of ../sites.json is added by Task 2, together
# with sites.json itself. Hatchling validates forced includes on every build,
# including the editable install `uv sync` performs, so declaring it here --
# before Task 2 generates the file -- makes `uv sync`, `task test` and
# `task lint` fail with FileNotFoundError for the whole of Task 1.

[dependency-groups]
dev = [
    "pytest>=8.3",
    "pytest-asyncio>=0.24",
    "httpx>=0.27",
    "moto[s3]>=5.0",
    "ruff>=0.7",
    "mypy>=1.13",
    "pillow>=11",
]

[tool.pytest.ini_options]
testpaths = ["tests"]
asyncio_mode = "auto"
# Py-ART 2.2.5 emits a module-level deprecation notice steering callers to
# xradar on every read_nexrad_archive call. It is a forward-looking notice,
# not behavioural drift, and this suite's convention is pristine output --
# four recurring lines would mask the next real warning. Scoped to that one
# message so every other warning still surfaces.
filterwarnings = [
    "ignore:.*NEXRAD Level 2 module is deprecated.*:UserWarning",
]

[tool.ruff]
line-length = 100
target-version = "py312"

[tool.ruff.lint]
select = ["E", "W", "F", "I", "B", "C4", "UP", "S", "RUF"]
ignore = ["E501"]

[tool.ruff.lint.per-file-ignores]
"tests/**" = ["S101", "S105", "S106"]

[tool.ruff.format]
quote-style = "double"
indent-style = "space"

[tool.mypy]
strict = true
python_version = "3.12"
mypy_path = "src"
```

`MPLBACKEND` is set in `conftest.py` (Step 3) rather than via a pytest plugin, so no `env` entry appears above.

- [ ] **Step 2: Create `README.md` and the package `__init__.py` files**

Create `service/README.md`:

```markdown
# radar-service

Unified NEXRAD Level II / Level III rendering service. See
`../docs/designs/2026-09-18-radar-service-design.md`.
```

Create `service/src/radar_service/__init__.py` containing exactly one line:

```python
"""Unified NEXRAD Level II / Level III rendering service."""

import os

# The ONE place the process sets its matplotlib backend. Python imports a
# parent package before any submodule, so this runs before pyart, cartopy or
# matplotlib can be imported through any radar_service module -- which is
# what Global Constraint 3 requires. Repeating it in each source and renderer
# module is a contract copy-pasted across siblings: the next sibling either
# duplicates the line or silently depends on an import order nobody stated.
# conftest.py keeps its own copy, because pytest imports it before this.
os.environ.setdefault("MPLBACKEND", "Agg")
```

Create empty files `service/tests/__init__.py` and `service/tests/fixtures/__init__.py` (zero bytes).

- [ ] **Step 3: Create `service/tests/conftest.py`**

```python
"""Test-suite-wide setup.

MPLBACKEND must be set before any matplotlib import anywhere in the process,
so it is set here at import time rather than in a fixture.
"""

import os

os.environ.setdefault("MPLBACKEND", "Agg")
```

- [ ] **Step 4: Write the failing test**

Create `service/tests/test_version.py`:

```python
from radar_service.version import VERSION


def test_version_defaults_to_development() -> None:
    assert VERSION == "development"


def test_version_is_a_string() -> None:
    assert isinstance(VERSION, str)
    assert VERSION
```

- [ ] **Step 5: Install dependencies and run the test to verify it fails**

Run:
```bash
cd service && uv sync
uv run pytest tests/test_version.py -v
```
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.version'`.

- [ ] **Step 6: Write the minimal implementation**

Create `service/src/radar_service/version.py`:

```python
"""Service version, injected at build time."""

import os

VERSION: str = os.environ.get("RADAR_SERVICE_VERSION", "development")
```

- [ ] **Step 7: Run the test to verify it passes**

Run: `cd service && uv run pytest tests/test_version.py -v`
Expected: PASS — 2 passed.

- [ ] **Step 8: Copy both fixtures and write their provenance**

Run:
```bash
mkdir -p service/tests/fixtures
cp /Users/acaudill/Projects/github/dras/renderer/tests/fixtures/KATX_test.ar2v.gz service/tests/fixtures/
cp /Users/acaudill/Projects/github/stormglass/radar/tests/fixtures/TLX_N0B.nids service/tests/fixtures/
ls -l service/tests/fixtures/
```
Expected: both files present. `KATX_test.ar2v.gz` is **~8.1 MB** (it decompresses to 8,486,850 bytes) and `TLX_N0B.nids` is **~227 KB**.

Create `service/tests/fixtures/README.md`:

```markdown
# Test fixtures

## KATX_test.ar2v.gz

NEXRAD Level II archive volume, station KATX (Seattle/Everett, WA).
Copied from `jacaudi/dras` at `renderer/tests/fixtures/KATX_test.ar2v.gz`.
Decompresses to ~8.5 MB. VCP 35. A quiet scan: ~220,000 finite reflectivity
gates in the lowest sweep.

Note: this volume has four sweeps at the lowest elevation (0.48 deg), which is
why the sweep-selection rule in `sources/level2.py` is explicit rather than
`index 0`.

## TLX_N0B.nids

NEXRAD Level III N0B (Super Resolution Base Reflectivity, product code 153),
site TLX (Oklahoma City, OK). Copied from `jacaudi/stormglass` at
`radar/tests/fixtures/TLX_N0B.nids`, which records:

    source: s3://unidata-nexrad-level3/TLX_N0B_2026_07_20_16_30_55
    fetched: 2026-07-20T16:36:04Z

VCP 35, product_code 153, elevation_num 1.
```

- [ ] **Step 9: Create `taskfile.yml` at the repository root**

```yaml
version: "3"

vars:
  SERVICE_DIR: service

tasks:
  default:
    cmds:
      - task --list-all
    silent: true

  test:
    desc: Run the Python test suite
    dir: "{{.SERVICE_DIR}}"
    cmds:
      - uv run pytest -v

  lint:
    desc: Lint and type-check
    dir: "{{.SERVICE_DIR}}"
    cmds:
      - uv run ruff check .
      - uv run ruff format --check .
      - uv run mypy src

  fmt:
    desc: Format
    dir: "{{.SERVICE_DIR}}"
    cmds:
      - uv run ruff format .
      - uv run ruff check --fix .

  sync:
    desc: Install/refresh dependencies
    dir: "{{.SERVICE_DIR}}"
    cmds:
      - uv sync
```

- [ ] **Step 10: Verify the sanctioned test and lint commands work from the repo root**

Run:
```bash
task test
```
Expected: PASS — 2 passed. The command must be run from the repository root and must succeed; this is the sanctioned test command every later task uses.

Run:
```bash
task lint
```
Expected: ruff check passes, ruff format check passes, `mypy src` reports `Success: no issues found`.

If `ruff format --check` fails, run `task fmt` and re-run `task lint`.

- [ ] **Step 11: Create `.gitignore`**

```gitignore
__pycache__/
*.py[cod]
.venv/
# uv.lock IS committed -- it is the reproducible dependency set. Listed here
# only to say so explicitly, since it is generated by `uv sync`.
.pytest_cache/
.ruff_cache/
.mypy_cache/
*.egg-info/
dist/
build/
```

- [ ] **Step 12: Commit**

```bash
git add taskfile.yml .gitignore service/ service/uv.lock
git commit -m "feat(task-1): project scaffolding, test harness, and fixtures"
```

---

### Task 2: Site table — `sites.json` and `sites.py`

The Level II chunks bucket is keyed on the 4-char ICAO (`KATX/…`) and Level III on the 3-char code (`TLX_N0B_…`). The 3-char form is lossy: most sites are `K` + code, but sixteen are not, and no rule derives them. `sites.json` therefore carries both columns explicitly.

**Files:**
- Create: `sites.json` (repository root)
- Create: `service/scripts/build_sites.py`
- Create: `service/src/radar_service/sites.py`
- Modify: `service/pyproject.toml` (add the wheel force-include deferred from Task 1)
- Test: `service/tests/test_sites.py`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `radar_service.sites.Site` — frozen dataclass with fields `code: str`, `icao: str`, `lat: float`, `lon: float`.
  - `radar_service.sites.resolve(value: str) -> Site | None` — accepts either form, any case; returns `None` for unknown.
  - `radar_service.sites.is_valid(value: str) -> bool`.
  - `radar_service.sites.nearest(lat: float, lon: float) -> tuple[Site, float]` — returns the site and the great-circle distance in km.
  - `radar_service.sites.all_sites() -> tuple[Site, ...]`.

- [ ] **Step 1: Write the generator script**

Create `service/scripts/build_sites.py`. It reads Go source and emits JSON; it fails loudly rather than guessing an ICAO.

```python
"""Generate sites.json from stormglass's internal/radar/sites.go.

The Go table stores "the ICAO identifier with the leading character dropped",
which is lossy: 147 sites are K + code, but sixteen have two-character ICAO
prefixes and cannot be derived. Those are enumerated below. Any site not
covered by the K rule and not in the exception table is a hard failure --
emitting a wrong ICAO would silently break Level II for that site.

Usage:
    uv run python scripts/build_sites.py <path-to-sites.go> <output-json>
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

# Sites whose ICAO is not "K" + code. Verified against the WSR-88D network:
# PA** Alaska, PH** Hawaii, PGUA Guam, TJUA Puerto Rico, RK** South Korea,
# RODN Okinawa.
#
# The "K" + code fallback below cannot detect a WRONG guess: it produces a
# syntactically valid 4-char ICAO for any 3-char code, so a missing entry here
# is silently served as a nonexistent site rather than failing loudly. The
# three overseas DoD sites were caught exactly that way -- KJK/KSG/ODN were
# emitted as KKJK/KKSG/KODN, which are not real. Verification method, for
# anyone adding a site: list the code's prefix in the Level II chunks bucket
# anonymously and confirm objects exist --
#   aws s3 ls --no-sign-request s3://unidata-nexrad-level2-chunks/RKJK/
# RKJK and RKSG return live volumes; KKJK and KKSG are empty. RODN is empty in
# that bucket at the time of writing (Kadena reports Level III but not Level II
# chunks), and is entered here from its published ICAO rather than from bucket
# evidence.
ICAO_EXCEPTIONS: dict[str, str] = {
    "ABC": "PABC",
    "ACG": "PACG",
    "AEC": "PAEC",
    "AHG": "PAHG",
    "AIH": "PAIH",
    "AKC": "PAKC",
    "APD": "PAPD",
    "GUA": "PGUA",
    "HKI": "PHKI",
    "HKM": "PHKM",
    "HMO": "PHMO",
    "HWA": "PHWA",
    "JUA": "TJUA",
    "KJK": "RKJK",
    "KSG": "RKSG",
    "ODN": "RODN",
}

_ROW = re.compile(
    r'^\s*\{"(?P<code>[A-Z]{3})",\s*(?P<lat>-?\d+(?:\.\d+)?),\s*(?P<lon>-?\d+(?:\.\d+)?)\s*\},?\s*$'
)


def icao_for(code: str) -> str:
    """Return the 4-char ICAO for a 3-char site code."""
    if code in ICAO_EXCEPTIONS:
        return ICAO_EXCEPTIONS[code]
    return "K" + code


def parse(go_source: str) -> list[dict[str, object]]:
    sites: list[dict[str, object]] = []
    for line in go_source.splitlines():
        m = _ROW.match(line)
        if m is None:
            continue
        code = m.group("code")
        sites.append(
            {
                "code": code,
                "icao": icao_for(code),
                "lat": float(m.group("lat")),
                "lon": float(m.group("lon")),
            }
        )
    return sites


def main(argv: list[str]) -> int:
    if len(argv) != 3:
        print(__doc__, file=sys.stderr)
        return 2
    go_path, out_path = Path(argv[1]), Path(argv[2])
    sites = parse(go_path.read_text(encoding="utf-8"))

    if not sites:
        raise SystemExit(f"no site rows parsed from {go_path}")
    codes = [str(s["code"]) for s in sites]
    if len(set(codes)) != len(codes):
        raise SystemExit("duplicate site codes in source table")
    for s in sites:
        icao = str(s["icao"])
        if len(icao) != 4:
            raise SystemExit(f"site {s['code']}: derived ICAO {icao!r} is not 4 characters")
    icaos = [str(s["icao"]) for s in sites]
    if len(set(icaos)) != len(icaos):
        raise SystemExit("duplicate ICAOs in generated table -- two sites would collide")
    unused = sorted(set(ICAO_EXCEPTIONS) - set(codes))
    if unused:
        raise SystemExit(f"ICAO_EXCEPTIONS entries not present in source: {unused}")

    sites.sort(key=lambda s: str(s["code"]))
    out_path.write_text(json.dumps(sites, indent=2) + "\n", encoding="utf-8")
    non_k = sum(1 for s in sites if not str(s["icao"]).startswith("K"))
    print(f"wrote {out_path}: {len(sites)} sites, {non_k} non-K ICAOs")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
```

- [ ] **Step 2: Generate `sites.json`**

Run:
```bash
cd service && uv run python scripts/build_sites.py \
  /Users/acaudill/Projects/github/stormglass/internal/radar/sites.go \
  ../sites.json
```
Expected: `wrote ../sites.json: 163 sites, 16 non-K ICAOs`

If the count is not 163, stop: the regex did not match every row. Inspect `sites.go` for a row whose formatting differs and widen `_ROW` accordingly; do not hand-edit `sites.json`.

- [ ] **Step 3: Spot-check the generated file**

Run:
```bash
cd service && uv run python -c "
import json;d=json.load(open('../sites.json'))
print(len(d))
print([s for s in d if s['code'] in ('ATX','TLX','JUA','GUA','HWA','KJK','ODN')])
print(sum(1 for s in d if not s['icao'].startswith('K')))
"
```
Expected: `163`; the seven named sites show ICAOs `KATX`, `KTLX`, `TJUA`, `PGUA`, `PHWA`, `RKJK`, `RODN`; the non-K count is `16`.

- [ ] **Step 3b: Add the wheel force-include deferred from Task 1**

`sites.json` now exists, so the packaging rule that depends on it can finally be
declared. Task 1 left a `NOTE:` comment in its place. In `service/pyproject.toml`,
replace the six-line `# NOTE: the wheel force-include ...` comment block under
`[tool.hatch.build.targets.wheel]` with:

```toml
# sites.json lives at the repo root so a Go consumer can go:embed it. Ship a
# copy inside the package too, or an installed wheel has no site table.
[tool.hatch.build.targets.wheel.force-include]
"../sites.json" = "radar_service/sites.json"
```

Run: `uv sync --project service`
Expected: succeeds. Hatchling resolves `../sites.json` because Step 2 created it.

- [ ] **Step 4: Write the failing test**

Create `service/tests/test_sites.py`:

```python
import math

import pytest

from radar_service import sites


def test_table_has_163_sites() -> None:
    assert len(sites.all_sites()) == 163


def test_every_site_has_a_four_char_icao() -> None:
    for s in sites.all_sites():
        assert len(s.icao) == 4, s
        assert len(s.code) == 3, s


def test_exactly_sixteen_sites_are_not_k_prefixed() -> None:
    non_k = [s for s in sites.all_sites() if not s.icao.startswith("K")]
    assert len(non_k) == 16
    assert {s.icao for s in non_k} == {
        "PABC", "PACG", "PAEC", "PAHG", "PAIH", "PAKC", "PAPD",
        "PGUA", "PHKI", "PHKM", "PHMO", "PHWA", "TJUA",
        "RKJK", "RKSG", "RODN",
    }


@pytest.mark.parametrize(
    ("value", "expected_code", "expected_icao"),
    [
        ("TLX", "TLX", "KTLX"),
        ("tlx", "TLX", "KTLX"),
        ("KTLX", "TLX", "KTLX"),
        ("ktlx", "TLX", "KTLX"),
        ("ATX", "ATX", "KATX"),
        ("KATX", "ATX", "KATX"),
        ("JUA", "JUA", "TJUA"),
        ("TJUA", "JUA", "TJUA"),
        ("GUA", "GUA", "PGUA"),
        ("PGUA", "GUA", "PGUA"),
        ("HWA", "HWA", "PHWA"),
        ("PHWA", "HWA", "PHWA"),
        ("KJK", "KJK", "RKJK"),
        ("RKJK", "KJK", "RKJK"),
        ("rkjk", "KJK", "RKJK"),
        ("ODN", "ODN", "RODN"),
        ("RODN", "ODN", "RODN"),
    ],
)
def test_resolve_accepts_either_form_any_case(
    value: str, expected_code: str, expected_icao: str
) -> None:
    site = sites.resolve(value)
    assert site is not None
    assert site.code == expected_code
    assert site.icao == expected_icao


@pytest.mark.parametrize("value", ["", "XX", "ZZZZ", "NOPE", "../etc/passwd", "TLX/../x"])
def test_resolve_rejects_unknown(value: str) -> None:
    assert sites.resolve(value) is None
    assert sites.is_valid(value) is False


def test_is_valid_accepts_both_forms() -> None:
    assert sites.is_valid("TLX") is True
    assert sites.is_valid("KTLX") is True


def test_nearest_finds_the_closest_site_not_the_famous_one() -> None:
    """Oklahoma City has THREE radars inside 27 km, and KTLX is not the
    closest. Measured against the generated table from (35.47, -97.52):

        CRI (KCRI, the ROC test radar)   26.329 km
        OUN (KOUN)                       26.533 km
        TLX (KTLX)                       26.700 km

    Asserting TLX here would be asserting a plausible-sounding wrong answer.
    """
    site, distance_km = sites.nearest(35.47, -97.52)
    assert site.code == "CRI"
    assert 26.0 < distance_km < 27.0


def test_nearest_is_unambiguous_where_a_radar_stands_alone() -> None:
    """KATX on Puget Sound has no neighbour within 100 km."""
    site, distance_km = sites.nearest(48.0, -122.3)
    assert site.code == "ATX"
    assert distance_km < 50.0


def test_nearest_returns_zero_distance_at_a_site() -> None:
    tlx = sites.resolve("TLX")
    assert tlx is not None
    site, distance_km = sites.nearest(tlx.lat, tlx.lon)
    assert site.code == "TLX"
    assert math.isclose(distance_km, 0.0, abs_tol=1e-6)
```

- [ ] **Step 5: Run the test to verify it fails**

Run: `task test -- tests/test_sites.py`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.sites'`.

(If `task test -- <path>` does not forward arguments in your go-task version, run `cd service && uv run pytest tests/test_sites.py -v` instead. Both are acceptable for per-file runs; the full-suite gate is always `task test`.)

- [ ] **Step 6: Write the implementation**

Create `service/src/radar_service/sites.py`:

```python
"""WSR-88D site table: the single source of truth for site identity.

Level II is keyed on the 4-char ICAO ("KATX/..."), Level III on the 3-char
code ("TLX_N0B_..."), and the 3-char form is lossy -- sixteen sites have
two-character ICAO prefixes. sites.json carries both columns, and every
lookup here accepts either form.
"""

from __future__ import annotations

import json
import math
from dataclasses import dataclass
from functools import lru_cache
from pathlib import Path

# Earth radius in km, for the haversine distance. Only relative ordering
# matters for nearest(), so the exact value does not affect which site wins.
_EARTH_RADIUS_KM = 6371.0


@dataclass(frozen=True)
class Site:
    """A WSR-88D radar site under both of its identifiers."""

    code: str  # 3-char, e.g. "TLX"
    icao: str  # 4-char, e.g. "KTLX"
    lat: float
    lon: float


def _sites_json_path() -> Path:
    """Locate sites.json.

    In a source checkout it lives at the repository root, so a Go consumer can
    go:embed it. In an installed wheel it is beside this module (see pyproject's
    force-include). Check the packaged location first, then walk up -- otherwise
    an installed service has no site table.
    """
    here = Path(__file__).resolve()
    packaged = here.parent / "sites.json"
    if packaged.is_file():
        return packaged
    for parent in here.parents:
        candidate = parent / "sites.json"
        if candidate.is_file():
            return candidate
    raise FileNotFoundError("sites.json not found in any parent of " + str(here))


@lru_cache(maxsize=1)
def _load() -> tuple[tuple[Site, ...], dict[str, Site]]:
    raw = json.loads(_sites_json_path().read_text(encoding="utf-8"))
    sites = tuple(
        Site(code=r["code"], icao=r["icao"], lat=float(r["lat"]), lon=float(r["lon"]))
        for r in raw
    )
    if not sites:
        raise ValueError("sites.json is empty")
    index: dict[str, Site] = {}
    for s in sites:
        index[s.code] = s
        index[s.icao] = s
    return sites, index


def all_sites() -> tuple[Site, ...]:
    """Every known site, ordered by 3-char code."""
    return _load()[0]


def resolve(value: str) -> Site | None:
    """Resolve either identifier form, case-insensitively.

    Returns None for anything not in the table. This is the allowlist guard:
    it must run before any value reaches an S3 key builder.
    """
    if not value:
        return None
    return _load()[1].get(value.strip().upper())


def is_valid(value: str) -> bool:
    """Whether value names a known site, in either form."""
    return resolve(value) is not None


def nearest(lat: float, lon: float) -> tuple[Site, float]:
    """The site closest to (lat, lon), with the great-circle distance in km."""
    sites = all_sites()
    best = sites[0]
    best_distance = _haversine_km(lat, lon, best.lat, best.lon)
    for site in sites[1:]:
        distance = _haversine_km(lat, lon, site.lat, site.lon)
        if distance < best_distance:
            best, best_distance = site, distance
    return best, best_distance


def _haversine_km(lat1: float, lon1: float, lat2: float, lon2: float) -> float:
    phi1, phi2 = math.radians(lat1), math.radians(lat2)
    d_phi = math.radians(lat2 - lat1)
    d_lambda = math.radians(lon2 - lon1)
    a = (
        math.sin(d_phi / 2) ** 2
        + math.cos(phi1) * math.cos(phi2) * math.sin(d_lambda / 2) ** 2
    )
    return 2 * _EARTH_RADIUS_KM * math.asin(math.sqrt(a))
```

- [ ] **Step 7: Run the test to verify it passes**

Run: `task test`
Expected: PASS — all tests in `test_version.py` and `test_sites.py` pass.

- [ ] **Step 8: Lint and type-check**

Run: `task lint`
Expected: ruff clean, `mypy src` reports `Success: no issues found`.

- [ ] **Step 9: Commit**

```bash
git add sites.json service/scripts/build_sites.py service/src/radar_service/sites.py service/pyproject.toml service/tests/test_sites.py
git commit -m "feat(task-2): site table with both ICAO and 3-char code forms"
```

---

### Task 3: Errors and configuration

**Files:**
- Create: `service/src/radar_service/errors.py`
- Create: `service/src/radar_service/config.py`
- Test: `service/tests/test_errors.py`, `service/tests/test_config.py`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `radar_service.errors.ServiceError(code: str, detail: str)` with attributes `.code` and `.detail`.
  - `radar_service.errors.STATUS_FOR_CODE: dict[str, int]` mapping all six codes to statuses.
  - `radar_service.config.Config` — frozen dataclass; `Config.from_env() -> Config` raises `ValueError` on invalid input.

- [ ] **Step 1: Write the failing test for errors**

Create `service/tests/test_errors.py`:

```python
import pytest

from radar_service.errors import STATUS_FOR_CODE, ServiceError


def test_all_six_codes_have_statuses() -> None:
    assert STATUS_FOR_CODE == {
        "unknown_site": 400,
        "unsupported": 400,
        "no_recent_scan": 404,
        "decode_failed": 502,
        "queue_full": 503,
        "internal": 500,
    }


def test_service_error_carries_code_and_detail() -> None:
    err = ServiceError("no_recent_scan", "no Level II volume for KATX")
    assert err.code == "no_recent_scan"
    assert err.detail == "no Level II volume for KATX"


def test_service_error_str_includes_both() -> None:
    err = ServiceError("decode_failed", "bad bytes")
    assert "decode_failed" in str(err)
    assert "bad bytes" in str(err)


def test_service_error_is_an_exception() -> None:
    with pytest.raises(ServiceError):
        raise ServiceError("internal", "boom")


def test_unknown_code_is_rejected() -> None:
    with pytest.raises(ValueError, match="unknown error code"):
        ServiceError("not_a_real_code", "x")
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_errors.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.errors'`.

- [ ] **Step 3: Implement `errors.py`**

```python
"""Domain errors with stable codes, and their HTTP status mapping.

The code set is closed: every failure the service reports is one of these six.
Error bodies are always {"error": <code>, "detail": <short human string>} and
never carry S3 keys, bucket names, or tracebacks -- the underlying exception is
logged server-side instead.
"""

from __future__ import annotations

from collections.abc import Mapping
from types import MappingProxyType
from typing import Final

# Closed set. Statuses are chosen so that a deterministic failure is never in
# the Go client's retryable set: no_recent_scan is 404 rather than 503
# precisely so a permanently-absent object is not retried four times.
#
# A read-only proxy, not a plain dict: ten modules import this, and "closed"
# has to be enforced rather than asserted in a docstring. A seventh code can
# only be added by editing this literal.
STATUS_FOR_CODE: Final[Mapping[str, int]] = MappingProxyType({
    "unknown_site": 400,
    "unsupported": 400,
    "no_recent_scan": 404,
    "decode_failed": 502,
    "queue_full": 503,
    "internal": 500,
})


class ServiceError(Exception):
    """A failure with a stable code the HTTP layer maps to a status."""

    def __init__(self, code: str, detail: str) -> None:
        if code not in STATUS_FOR_CODE:
            raise ValueError(f"unknown error code: {code!r}")
        # str(self) is the LOG form. The wire body is built from .code and
        # .detail separately -- never from str(self), which would ship the
        # concatenation as the detail.
        super().__init__(f"{code}: {detail}")
        self.code = code
        self.detail = detail

    @property
    def status(self) -> int:
        """The HTTP status for this error's code."""
        return STATUS_FOR_CODE[self.code]
```

- [ ] **Step 4: Run it to verify it passes**

Run: `cd service && uv run pytest tests/test_errors.py -v`
Expected: PASS — 5 passed.

- [ ] **Step 5: Write the failing test for config**

Create `service/tests/test_config.py`:

```python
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
    assert cfg.geojson_dbz_levels == (5, 80, 5)
    assert cfg.render_workers >= 1
    assert cfg.render_queue_depth == 2 * cfg.render_workers
    assert cfg.render_queue_timeout == 10.0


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
    assert cfg.dbz_level_values() == [5, 10, 15, 20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75]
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
```

- [ ] **Step 6: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_config.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.config'`.

- [ ] **Step 7: Implement `config.py`**

```python
"""Runtime configuration, read from the environment and validated at startup.

Twelve-factor: a misconfigured service must fail to start rather than start
degraded. Every parser below raises ValueError naming the variable, and
from_env() is called during application construction.

One rule for the empty string, applied to every key: UNSET falls back to the
default, SET-BUT-BLANK is an error. A rendered-but-empty Helm value produces
S3_BUCKET_L2="", and accepting it would start a service that passes its
readiness probe and then fails every S3 call -- exactly the degraded start
this module exists to prevent.
"""

from __future__ import annotations

import math
import os
from dataclasses import dataclass
from typing import ClassVar, NoReturn

_VALID_LOG_LEVELS = frozenset({"DEBUG", "INFO", "WARNING", "ERROR", "CRITICAL"})

# Every default lives here once. A dataclass field default and the matching
# from_env() argument would otherwise be the same knowledge in two places, and
# from_env() passes every field explicitly -- so editing only the field default
# changes the documentation and Config() while leaving the running service on
# the old value, with no test to catch it.
_DEFAULT_PORT = 8080
_DEFAULT_LOG_LEVEL = "INFO"
_DEFAULT_BUCKET_L2 = "unidata-nexrad-level2-chunks"
_DEFAULT_BUCKET_L3 = "unidata-nexrad-level3"
_DEFAULT_AWS_REGION = "us-east-1"
_DEFAULT_DISCOVERY_TTL_SECONDS = 30
_DEFAULT_MAX_PAYLOAD_BYTES = 64 * 1024 * 1024
_DEFAULT_CACHE_MAX_BYTES = 256 * 1024 * 1024
_DEFAULT_CACHE_MAX_ENTRIES = 256
_DEFAULT_GEOJSON_DECIMATE = 1
_DEFAULT_GEOJSON_DBZ_LEVELS = (5, 80, 5)
_DEFAULT_RENDER_QUEUE_TIMEOUT = 10.0
_MAX_RENDER_WORKERS = 4


def _cpu_quota() -> int:
    """Usable CPU count, honoring a cgroup v2 CFS quota.

    os.cpu_count() reports the host's cores and ignores the container's quota,
    so on a 64-core node with limits.cpu=2 it would start far too many render
    threads and cause CPU throttling -- the same throttling that adds
    event-loop jitter and trips the liveness probe. os.process_cpu_count()
    would be ideal but is 3.13+, and this service pins 3.12.
    """
    # getattr, not a direct call: typeshed declares os.sched_getaffinity only
    # under sys.platform == "linux", so a direct call is an [attr-defined]
    # error under mypy --strict on macOS even though the runtime guard is
    # correct. The sanctioned dev environment is the host toolchain (Darwin).
    sched_getaffinity = getattr(os, "sched_getaffinity", None)
    if sched_getaffinity is not None:
        affinity = len(sched_getaffinity(0))
    else:
        affinity = os.cpu_count() or 1

    try:
        with open("/sys/fs/cgroup/cpu.max", encoding="utf-8") as fh:
            quota_str, period_str = fh.read().split()
        if quota_str != "max":
            quota = max(1, int(float(quota_str) / float(period_str)))
            return min(affinity, quota)
    except (OSError, ValueError, ZeroDivisionError):
        # ZeroDivisionError: a cpu.max period of 0 is not something the kernel
        # writes, but an unhandled one here would crash startup instead of
        # falling back to affinity.
        pass
    return max(1, affinity)


def _blank(key: str) -> NoReturn:
    """Reject a variable that is set to a blank string.

    NoReturn, not None: every caller writes this as a bare statement with
    fall-through code after it, and NoReturn is what makes mypy agree the
    fall-through is unreachable rather than a path that returns a blank.
    """
    raise ValueError(f"{key} is set but empty; unset it to use the default")


def _str_env(key: str, default: str) -> str:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    return raw


def _int_env(key: str, default: int, *, minimum: int) -> int:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    try:
        value = int(raw)
    except ValueError as exc:
        raise ValueError(f"{key} must be an integer, got {raw!r}") from exc
    if value < minimum:
        raise ValueError(f"{key} must be >= {minimum}, got {value}")
    return value


def _float_env(key: str, default: float, *, minimum: float) -> float:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    try:
        value = float(raw)
    except ValueError as exc:
        raise ValueError(f"{key} must be a number, got {raw!r}") from exc
    # float() parses "nan" and "inf", and nan compares False against every
    # bound below, so an unguarded NaN would land in the render queue timeout.
    if not math.isfinite(value):
        raise ValueError(f"{key} must be finite, got {raw!r}")
    if value < minimum:
        raise ValueError(f"{key} must be >= {minimum}, got {value}")
    return value


def _levels_env(key: str, default: tuple[int, int, int]) -> tuple[int, int, int]:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    parts = raw.split(":")
    if len(parts) != 3:
        raise ValueError(f"{key} must be start:stop:step, got {raw!r}")
    try:
        start, stop, step = (int(p) for p in parts)
    except ValueError as exc:
        raise ValueError(f"{key} components must be integers, got {raw!r}") from exc
    if step <= 0:
        raise ValueError(f"{key} step must be > 0, got {step}")
    if stop <= start:
        raise ValueError(f"{key} stop must be > start, got {raw!r}")
    return start, stop, step


@dataclass(frozen=True)
class Config:
    """Process configuration. Construct with Config.from_env()."""

    port: int = _DEFAULT_PORT
    log_level: str = _DEFAULT_LOG_LEVEL
    s3_bucket_l2: str = _DEFAULT_BUCKET_L2
    s3_bucket_l3: str = _DEFAULT_BUCKET_L3
    aws_region: str = _DEFAULT_AWS_REGION
    discovery_ttl_seconds: int = _DEFAULT_DISCOVERY_TTL_SECONDS
    max_payload_bytes: int = _DEFAULT_MAX_PAYLOAD_BYTES
    cache_max_bytes: int = _DEFAULT_CACHE_MAX_BYTES
    cache_max_entries: int = _DEFAULT_CACHE_MAX_ENTRIES
    geojson_decimate: int = _DEFAULT_GEOJSON_DECIMATE
    # start:stop:step in dBZ. stop is EXCLUSIVE, matching range(), so the
    # default's top band is 75, not 80.
    geojson_dbz_levels: tuple[int, int, int] = _DEFAULT_GEOJSON_DBZ_LEVELS
    # These two are COMPUTED in from_env() -- min(4, cpu quota) and twice the
    # worker count. The values here are only what a bare Config() would get.
    render_workers: int = _MAX_RENDER_WORKERS
    render_queue_depth: int = 2 * _MAX_RENDER_WORKERS
    render_queue_timeout: float = _DEFAULT_RENDER_QUEUE_TIMEOUT

    # ClassVar: this is the key registry, not a field. As a plain field it
    # would be the 15th __init__ parameter, would appear in __eq__ and
    # __repr__, and Config(..., ENV_KEYS=()) would construct an instance
    # carrying a different key set.
    ENV_KEYS: ClassVar[tuple[str, ...]] = (
        "PORT",
        "LOG_LEVEL",
        "S3_BUCKET_L2",
        "S3_BUCKET_L3",
        "AWS_REGION",
        "DISCOVERY_TTL_SECONDS",
        "MAX_PAYLOAD_BYTES",
        "CACHE_MAX_BYTES",
        "CACHE_MAX_ENTRIES",
        "GEOJSON_DECIMATE",
        "GEOJSON_DBZ_LEVELS",
        "RENDER_WORKERS",
        "RENDER_QUEUE_DEPTH",
        "RENDER_QUEUE_TIMEOUT",
    )

    @classmethod
    def from_env(cls) -> Config:
        port = _int_env("PORT", _DEFAULT_PORT, minimum=1)
        if port > 65535:
            raise ValueError(f"PORT must be <= 65535, got {port}")

        log_level = _str_env("LOG_LEVEL", _DEFAULT_LOG_LEVEL).upper()
        if log_level not in _VALID_LOG_LEVELS:
            raise ValueError(
                f"LOG_LEVEL must be one of {sorted(_VALID_LOG_LEVELS)}, got {log_level!r}"
            )

        workers = _int_env(
            "RENDER_WORKERS", min(_MAX_RENDER_WORKERS, _cpu_quota()), minimum=1
        )
        queue_depth = _int_env("RENDER_QUEUE_DEPTH", 2 * workers, minimum=1)

        return cls(
            port=port,
            log_level=log_level,
            s3_bucket_l2=_str_env("S3_BUCKET_L2", _DEFAULT_BUCKET_L2),
            s3_bucket_l3=_str_env("S3_BUCKET_L3", _DEFAULT_BUCKET_L3),
            aws_region=_str_env("AWS_REGION", _DEFAULT_AWS_REGION),
            discovery_ttl_seconds=_int_env(
                "DISCOVERY_TTL_SECONDS", _DEFAULT_DISCOVERY_TTL_SECONDS, minimum=0
            ),
            max_payload_bytes=_int_env(
                "MAX_PAYLOAD_BYTES", _DEFAULT_MAX_PAYLOAD_BYTES, minimum=1
            ),
            cache_max_bytes=_int_env("CACHE_MAX_BYTES", _DEFAULT_CACHE_MAX_BYTES, minimum=1),
            cache_max_entries=_int_env(
                "CACHE_MAX_ENTRIES", _DEFAULT_CACHE_MAX_ENTRIES, minimum=1
            ),
            geojson_decimate=_int_env("GEOJSON_DECIMATE", _DEFAULT_GEOJSON_DECIMATE, minimum=1),
            geojson_dbz_levels=_levels_env(
                "GEOJSON_DBZ_LEVELS", _DEFAULT_GEOJSON_DBZ_LEVELS
            ),
            render_workers=workers,
            render_queue_depth=queue_depth,
            render_queue_timeout=_float_env(
                "RENDER_QUEUE_TIMEOUT", _DEFAULT_RENDER_QUEUE_TIMEOUT, minimum=0.1
            ),
        )

    def dbz_level_values(self) -> list[int]:
        """The contour levels, as a list. stop is exclusive."""
        start, stop, step = self.geojson_dbz_levels
        return list(range(start, stop, step))
```

- [ ] **Step 8: Run both test files to verify they pass**

Run: `cd service && uv run pytest tests/test_errors.py tests/test_config.py -v`
Expected: PASS — all tests pass.

- [ ] **Step 9: Full suite, lint, and type-check**

Run: `task test && task lint`
Expected: all tests pass; ruff clean; `mypy src` reports `Success: no issues found`.

- [ ] **Step 10: Commit**

```bash
git add service/src/radar_service/errors.py service/src/radar_service/config.py service/tests/test_errors.py service/tests/test_config.py
git commit -m "feat(task-3): error code set and environment configuration"
```

---

### Task 4: Domain model

The source-agnostic types every source produces and every renderer consumes. Getting `DecodedScan` genuinely source-agnostic is what makes the 2×2 matrix possible.

**Files:**
- Create: `service/src/radar_service/model.py`
- Test: `service/tests/test_model.py`

**Interfaces:**
- Consumes: `radar_service.sites.Site`.
- Produces:
  - `ScanRef` — frozen dataclass: `source: str`, `site: Site`, `product: str`, `requested_product: str`, `identity: str`, `scan_time: datetime`, `uploaded_at: datetime`, `complete: bool`, `locator: tuple[str, ...]`.
  - `DecodedScan` — frozen dataclass: `radar: Any`, `site: Site`, `source: str`, `product: str`, `requested_product: str`, `scan_time: datetime`, `elevation_deg: float`, `vcp: int`, `field_name: str`, `complete: bool`, `uploaded_at: datetime`.
  - `RenderOptions` — frozen dataclass, defaults below.
  - `Metadata` — frozen dataclass with `to_dict() -> dict[str, Any]` and `to_header() -> str`.
  - `Metadata.from_scan(scan, fmt, bbox, data_age_seconds, service_version) -> Metadata`.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_model.py`:

```python
import json
from dataclasses import FrozenInstanceError
from datetime import UTC, datetime, timedelta, timezone

import pytest

from radar_service.model import DecodedScan, Metadata, RenderOptions, ScanRef
from radar_service.sites import resolve

TLX = resolve("TLX")
assert TLX is not None
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


def _scan(scan_time: datetime = WHEN) -> DecodedScan:
    return DecodedScan(
        radar=object(),
        site=TLX,
        source="l2",
        product="base_reflectivity",
        requested_product="base_reflectivity",
        scan_time=scan_time,
        elevation_deg=0.48,
        vcp=35,
        field_name="reflectivity",
        complete=True,
        uploaded_at=WHEN,
    )


def test_render_options_defaults() -> None:
    opts = RenderOptions()
    assert opts.width == 1000
    assert opts.height == 1100
    assert opts.range_km == 150.0
    assert opts.center_lat is None
    assert opts.center_lon is None
    assert opts.view is None


def test_scan_ref_is_hashable_and_frozen() -> None:
    ref = ScanRef(
        source="l3",
        site=TLX,
        product="N0B",
        requested_product="N0B",
        identity="TLX_N0B_2026_09_18_14_32_07",
        scan_time=WHEN,
        uploaded_at=WHEN,
        complete=True,
        locator=("TLX_N0B_2026_09_18_14_32_07",),
    )
    # Assert hashability by using the hash. `hash(ref) is not None` can
    # never be false, so it asserted nothing.
    assert {ref, ref} == {ref}
    assert ref.locator == ("TLX_N0B_2026_09_18_14_32_07",)
    with pytest.raises(FrozenInstanceError):
        ref.source = "l2"  # type: ignore[misc]


def test_metadata_carries_both_site_forms() -> None:
    meta = Metadata.from_scan(
        _scan(), fmt="png", bbox=[-99.1, 34.3, -96.2, 36.5],
        data_age_seconds=74.2, service_version="1.4.0",
    )
    d = meta.to_dict()
    assert d["site"] == "TLX"
    assert d["icao"] == "KTLX"


def test_metadata_vcp_is_a_plain_int() -> None:
    meta = Metadata.from_scan(
        _scan(), fmt="png", bbox=None, data_age_seconds=0.0, service_version="x"
    )
    assert meta.to_dict()["vcp"] == 35
    assert isinstance(meta.to_dict()["vcp"], int)


def test_metadata_reports_the_served_product_and_the_requested_one() -> None:
    scan = DecodedScan(
        radar=object(), site=TLX, source="l3",
        product="N0Q", requested_product="N0B",
        scan_time=WHEN, elevation_deg=0.5, vcp=35,
        field_name="reflectivity", complete=True, uploaded_at=WHEN,
    )
    d = Metadata.from_scan(
        scan, fmt="geojson", bbox=None, data_age_seconds=1.0, service_version="x"
    ).to_dict()
    assert d["product"] == "N0Q"
    assert d["requested_product"] == "N0B"


def test_header_is_single_line_compact_json() -> None:
    meta = Metadata.from_scan(
        _scan(), fmt="png", bbox=[-99.1, 34.3, -96.2, 36.5],
        data_age_seconds=74.25, service_version="1.4.0",
    )
    header = meta.to_header()
    assert "\n" not in header
    assert ", " not in header  # compact separators
    parsed = json.loads(header)
    assert parsed["scan_time"] == "2026-09-18T14:32:07Z"
    assert parsed["format"] == "png"
    assert parsed["data_age_seconds"] == 74.25
    assert parsed["complete"] is True


def test_scan_time_serializes_with_a_z_suffix_not_plus_00_00() -> None:
    meta = Metadata.from_scan(
        _scan(), fmt="png", bbox=None, data_age_seconds=0.0, service_version="x"
    )
    assert meta.to_dict()["scan_time"].endswith("Z")
    assert "+00:00" not in meta.to_dict()["scan_time"]


def test_naive_datetime_is_refused() -> None:
    """A naive datetime must not be stamped Z and shipped as authoritative."""
    naive = datetime(2026, 9, 18, 14, 32, 7)
    meta = Metadata.from_scan(
        _scan(scan_time=naive),
        fmt="png",
        bbox=None,
        data_age_seconds=0.0,
        service_version="x",
    )
    with pytest.raises(ValueError, match="naive datetime"):
        meta.to_dict()


def test_non_utc_datetime_is_converted_not_relabelled() -> None:
    """A UTC-5 time must shift to UTC, not keep its wall clock and gain a Z."""
    minus_five = timezone(timedelta(hours=-5))
    aware = datetime(2026, 9, 18, 9, 32, 7, tzinfo=minus_five)
    meta = Metadata.from_scan(
        _scan(scan_time=aware),
        fmt="png",
        bbox=None,
        data_age_seconds=0.0,
        service_version="x",
    )
    assert meta.to_dict()["scan_time"] == "2026-09-18T14:32:07Z"


def test_to_dict_bbox_is_a_copy() -> None:
    """A caller must not be able to mutate a frozen Metadata's bbox."""
    original = [-99.1, 34.3, -96.2, 36.5]
    meta = Metadata.from_scan(
        _scan(),
        fmt="png",
        bbox=original,
        data_age_seconds=0.0,
        service_version="x",
    )
    d = meta.to_dict()
    d["bbox"][0] = 0.0
    assert meta.bbox is not None
    assert meta.bbox[0] == -99.1


def test_bbox_is_omitted_when_absent() -> None:
    d = Metadata.from_scan(
        _scan(), fmt="png", bbox=None, data_age_seconds=0.0, service_version="x"
    ).to_dict()
    assert d["bbox"] is None
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_model.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.model'`.

- [ ] **Step 3: Implement `model.py`**

```python
"""Source-agnostic domain types.

DecodedScan is the hinge of the 2x2 matrix: both sources produce it and both
renderers consume it, so neither renderer needs to know which source it came
from. Anything genuinely source-specific stays inside the source module.
"""

from __future__ import annotations

import json
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Any

from radar_service.sites import Site

# Render defaults, carried over from DRAS's renderer so PNG output is
# unchanged for existing callers.
DEFAULT_WIDTH = 1000
DEFAULT_HEIGHT = 1100
DEFAULT_RANGE_KM = 150.0
DEFAULT_RANGE_MIN_KM = 10.0
DEFAULT_RANGE_MAX_KM = 460.0


@dataclass(frozen=True)
class ScanRef:
    """A pointer to one scan in object storage, before it is downloaded.

    ``identity`` uniquely names the scan snapshot and is what the cache key
    folds in: the volume start timestamp for Level II, the object key for
    Level III. ``locator`` is what the source needs to fetch the bytes --
    one key for Level III, every chunk key for Level II.
    """

    source: str
    site: Site
    product: str  # what will actually be served (post-fallback)
    requested_product: str  # what the caller asked for
    identity: str
    scan_time: datetime
    uploaded_at: datetime
    complete: bool
    locator: tuple[str, ...]


@dataclass(frozen=True)
class DecodedScan:
    """A decoded scan plus the metadata the response envelope needs.

    ``radar`` is a pyart.core.Radar, typed Any so callers do not pay the
    heavy import. It is always reduced to a single sweep before it gets here.
    """

    radar: Any
    site: Site
    source: str
    product: str
    requested_product: str
    scan_time: datetime
    elevation_deg: float
    vcp: int
    field_name: str
    complete: bool
    uploaded_at: datetime


@dataclass(frozen=True)
class RenderOptions:
    """Per-request render options. PNG-only; GeoJSON rejects all of these."""

    width: int = DEFAULT_WIDTH
    height: int = DEFAULT_HEIGHT
    range_km: float = DEFAULT_RANGE_KM
    center_lat: float | None = None
    center_lon: float | None = None
    # Named preset, e.g. view=metro. When set it overrides center and range;
    # resolution happens in service.py so the cache key sees resolved values.
    view: str | None = None


def iso_z(value: datetime) -> str:
    """RFC3339 with a Z suffix rather than +00:00.

    The Z is an ASSERTION that the value is UTC, so this is the one place
    that checks it. strftime formats wall-clock fields and ignores tzinfo
    entirely, so stamping Z unconditionally turns a naive datetime into an
    ambiguous timestamp and a non-UTC aware one into a timestamp wrong by
    its offset -- emitted as an authoritative observation time with no
    error anywhere downstream. Both decoders (pyart's volume start,
    NEXRADLevel3File's product times) are exactly the kind of library
    surface that can hand back a naive datetime, and this is the single
    funnel every datetime in the envelope passes through.
    """
    if value.tzinfo is None or value.utcoffset() is None:
        raise ValueError(f"naive datetime reached Metadata serialization: {value!r}")
    return value.astimezone(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


@dataclass(frozen=True)
class Metadata:
    """The X-Radar-Metadata envelope, shared by both formats."""

    site: str
    icao: str
    source: str
    product: str
    requested_product: str
    fmt: str
    scan_time: datetime
    elevation_deg: float
    vcp: int
    bbox: list[float] | None
    data_age_seconds: float
    complete: bool
    service_version: str

    @classmethod
    def from_scan(
        cls,
        scan: DecodedScan,
        *,
        fmt: str,
        bbox: list[float] | None,
        data_age_seconds: float,
        service_version: str,
    ) -> Metadata:
        return cls(
            site=scan.site.code,
            icao=scan.site.icao,
            source=scan.source,
            product=scan.product,
            requested_product=scan.requested_product,
            fmt=fmt,
            scan_time=scan.scan_time,
            elevation_deg=scan.elevation_deg,
            vcp=scan.vcp,
            bbox=bbox,
            data_age_seconds=data_age_seconds,
            complete=scan.complete,
            service_version=service_version,
        )

    def to_dict(self) -> dict[str, Any]:
        return {
            "site": self.site,
            "icao": self.icao,
            "source": self.source,
            "product": self.product,
            "requested_product": self.requested_product,
            "format": self.fmt,
            "scan_time": iso_z(self.scan_time),
            "elevation_deg": self.elevation_deg,
            "vcp": self.vcp,
            # A copy: bbox is the one mutable field on a frozen dataclass,
            # and returning it by reference would let a caller mutate a
            # "frozen" Metadata after the fact.
            "bbox": None if self.bbox is None else list(self.bbox),
            "data_age_seconds": self.data_age_seconds,
            "complete": self.complete,
            "service_version": self.service_version,
        }

    def to_header(self) -> str:
        """Compact single-line JSON for the X-Radar-Metadata header."""
        return json.dumps(self.to_dict(), separators=(",", ":"))
```

- [ ] **Step 4: Run it to verify it passes**

Run: `cd service && uv run pytest tests/test_model.py -v`
Expected: PASS — 11 passed.

- [ ] **Step 5: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/model.py service/tests/test_model.py
git commit -m "feat(task-4): source-agnostic domain model"
```

---

### Task 5: `Source` protocol and the Level III source

Level III is the simpler source, so it defines the protocol both sources satisfy. Keys are flat and real-time only: `SSS_PPP_YYYY_MM_DD_HH_MM_SS`, with no reverse-listing API, so discovery scans today's UTC date prefix and falls back to yesterday's across the day boundary.

**Files:**
- Create: `service/src/radar_service/sources/__init__.py`
- Create: `service/src/radar_service/sources/base.py`
- Create: `service/src/radar_service/sources/level3.py`
- Test: `service/tests/test_level3.py`

**Interfaces:**
- Consumes: `model.ScanRef`, `model.DecodedScan`, `sites.Site`, `errors.ServiceError`, `config.Config`.
- Produces:
  - `sources.base.Source` — Protocol with `name: str`, `products: frozenset[str]`, `default_product: str`, `latest(site, product) -> ScanRef | None`, `download(ref) -> bytes`, `decode(raw, ref) -> DecodedScan`.
  - `sources.level3.Level3Source(bucket: str, region: str, client: Any | None = None)`.
  - `sources.build_sources(config) -> dict[str, Source]`, `sources.validate_source_name(name) -> str`, `sources.SOURCE_NAMES: tuple[str, ...]`, `sources.DEFAULT_SOURCE: str`.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_level3.py`:

```python
from datetime import UTC, datetime, timedelta
from pathlib import Path

import boto3
import pytest
from botocore.exceptions import ClientError, EndpointConnectionError
from moto import mock_aws

from radar_service.errors import ServiceError
from radar_service.sites import resolve

BUCKET = "unidata-nexrad-level3"
FIXTURE = Path(__file__).parent / "fixtures" / "TLX_N0B.nids"
TLX = resolve("TLX")
assert TLX is not None


def _key_for(product: str, when: datetime) -> str:
    return f"TLX_{product}_{when:%Y_%m_%d_%H_%M_%S}"


@pytest.fixture
def s3_bucket():
    with mock_aws():
        client = boto3.client("s3", region_name="us-east-1")
        client.create_bucket(Bucket=BUCKET)
        yield client


def _source(client):
    from radar_service.sources.level3 import Level3Source

    return Level3Source(bucket=BUCKET, region="us-east-1", client=client)


def test_latest_returns_none_when_bucket_is_empty(s3_bucket) -> None:
    assert _source(s3_bucket).latest(TLX, "N0B") is None


def test_latest_picks_the_newest_key_for_today(s3_bucket) -> None:
    now = datetime.now(UTC)
    older = _key_for("N0B", now.replace(hour=1, minute=0, second=0))
    newer = _key_for("N0B", now.replace(hour=1, minute=6, second=0))
    for key in (older, newer):
        s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=b"x")
    ref = _source(s3_bucket).latest(TLX, "N0B")
    assert ref is not None
    assert ref.locator == (newer,)
    assert ref.identity == newer
    assert ref.complete is True
    assert ref.product == "N0B"


def test_latest_falls_back_to_yesterday_across_the_utc_boundary(s3_bucket) -> None:
    yesterday = datetime.now(UTC) - timedelta(days=1)
    key = _key_for("N0B", yesterday.replace(hour=23, minute=58, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=b"x")
    ref = _source(s3_bucket).latest(TLX, "N0B")
    assert ref is not None
    assert ref.locator == (key,)


def test_n0b_falls_back_to_n0q_and_reports_what_it_served(s3_bucket) -> None:
    now = datetime.now(UTC)
    key = _key_for("N0Q", now.replace(hour=2, minute=0, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=b"x")
    ref = _source(s3_bucket).latest(TLX, "N0B")
    assert ref is not None
    assert ref.product == "N0Q"
    assert ref.requested_product == "N0B"
    assert ref.locator == (key,)


def test_n0q_never_falls_back_further(s3_bucket) -> None:
    # An N0B object MUST be present, or this asserts nothing: against an
    # empty bucket the result is None whether or not the no-further-fallback
    # guard exists, which is the same scenario as the empty-bucket test.
    now = datetime.now(UTC)
    s3_bucket.put_object(
        Bucket=BUCKET,
        Key=_key_for("N0B", now.replace(hour=2, minute=0, second=0)),
        Body=b"x",
    )
    assert _source(s3_bucket).latest(TLX, "N0Q") is None


def test_unsupported_product_raises(s3_bucket) -> None:
    with pytest.raises(ServiceError) as exc:
        _source(s3_bucket).latest(TLX, "NOPE")
    assert exc.value.code == "unsupported"


def test_download_returns_the_object_bytes(s3_bucket) -> None:
    now = datetime.now(UTC)
    key = _key_for("N0B", now.replace(hour=3, minute=0, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=FIXTURE.read_bytes())
    src = _source(s3_bucket)
    ref = src.latest(TLX, "N0B")
    assert ref is not None
    assert src.download(ref) == FIXTURE.read_bytes()


def test_decode_the_committed_fixture(s3_bucket) -> None:
    now = datetime.now(UTC)
    key = _key_for("N0B", now.replace(hour=4, minute=0, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=FIXTURE.read_bytes())
    src = _source(s3_bucket)
    ref = src.latest(TLX, "N0B")
    assert ref is not None
    scan = src.decode(FIXTURE.read_bytes(), ref)

    assert scan.site.code == "TLX"
    assert scan.source == "l3"
    assert scan.product == "N0B"
    assert scan.field_name == "reflectivity"
    assert scan.complete is True
    # VCP is exposed on the Level III path via the Product Description Block.
    assert scan.vcp == 35
    assert isinstance(scan.scan_time, datetime)
    assert scan.scan_time.tzinfo is not None
    assert scan.elevation_deg >= 0.0
    assert "reflectivity" in scan.radar.fields


def test_decode_rejects_garbage(s3_bucket) -> None:
    now = datetime.now(UTC)
    key = _key_for("N0B", now.replace(hour=5, minute=0, second=0))
    s3_bucket.put_object(Bucket=BUCKET, Key=key, Body=b"not a nids file")
    src = _source(s3_bucket)
    ref = src.latest(TLX, "N0B")
    assert ref is not None
    with pytest.raises(ServiceError) as exc:
        src.decode(b"not a nids file", ref)
    assert exc.value.code == "decode_failed"


def test_registry_exposes_both_names() -> None:
    from radar_service import sources

    # The wire contract Task 13 validates against. It does not change when
    # Task 6 adds the "l2" builder, so assert it exactly.
    assert sources.SOURCE_NAMES == ("l2", "l3")
    assert sources.DEFAULT_SOURCE == "l2"


def test_default_client_is_anonymous() -> None:
    """Constraint 4 is otherwise verified by reading only.

    Every other test injects a moto client, so dropping the UNSIGNED config
    from the default path would pass the whole suite. boto3.client() makes
    no network call, so constructing one here is safe.
    """
    from botocore import UNSIGNED

    from radar_service.sources.level3 import Level3Source

    source = Level3Source(bucket=BUCKET, region="us-east-1")
    assert source._client.meta.config.signature_version is UNSIGNED


@pytest.mark.parametrize(
    "exc",
    [
        EndpointConnectionError(endpoint_url=f"https://{BUCKET}.s3.amazonaws.com/"),
        ClientError(
            {"Error": {"Code": "AccessDenied", "Message": "Access Denied"}},
            "ListObjectsV2",
        ),
    ],
    ids=["botocore", "client"],
)
def test_s3_failure_becomes_internal_without_leaking_the_bucket(exc) -> None:
    """An S3 failure must not be swallowed into None, and must not leak.

    EndpointConnectionError is the case that matters: it derives from
    BotoCoreError rather than ClientError, and its str() carries the bucket,
    the region and the prefix.
    """

    class _Failing:
        def get_paginator(self, _name: str) -> object:
            raise exc

    from radar_service.sources.level3 import Level3Source

    source = Level3Source(bucket=BUCKET, region="us-east-1", client=_Failing())
    with pytest.raises(ServiceError) as caught:
        source.latest(TLX, "N0B")
    assert caught.value.code == "internal"
    assert BUCKET not in caught.value.detail
    assert "TLX" not in caught.value.detail
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_level3.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.sources'`.

- [ ] **Step 3: Implement `sources/base.py`**

```python
"""The Source protocol: everything about where scan bytes come from.

Two implementors exist on day one (level2, level3), which is what makes this
abstraction earned rather than speculative. A third source is a new file plus
a registry entry, never an edit to an existing sibling.
"""

from __future__ import annotations

from typing import Protocol, runtime_checkable

from radar_service.model import DecodedScan, ScanRef
from radar_service.sites import Site


@runtime_checkable
class Source(Protocol):
    """Discovery, download, and decode for one NEXRAD product level."""

    name: str
    products: frozenset[str]
    default_product: str

    def latest(self, site: Site, product: str) -> ScanRef | None:
        """The freshest scan for site+product, or None if there is none.

        Raises ServiceError("unsupported") for a product outside this
        source's catalog, and ServiceError("internal") on an S3 failure.
        """
        ...

    def download(self, ref: ScanRef) -> bytes:
        """Fetch the raw bytes ref points at."""
        ...

    def decode(self, raw: bytes, ref: ScanRef) -> DecodedScan:
        """Decode raw bytes into a single-sweep DecodedScan.

        Raises ServiceError("decode_failed") if the bytes cannot be read.
        """
        ...
```

- [ ] **Step 4: Implement `sources/level3.py`**

```python
"""NEXRAD Level III (NIDS) source.

Keys are flat and real-time only -- ``SSS_PPP_YYYY_MM_DD_HH_MM_SS`` with no
reverse-listing API -- so discovery scans today's UTC date prefix and falls
back to yesterday's rather than paginating the bucket's whole history.

N0B -> N0Q fallback lives here, not in a client: it is a Level III
product-selection rule. When it fires, the ScanRef reports N0Q as the served
product and N0B as the requested one, so no caller is ever told it received
N0B data that it did not.
"""

from __future__ import annotations

import datetime as dt
import tempfile
from typing import Any

import boto3  # type: ignore[import-untyped]
import pyart  # type: ignore[import-untyped]
from botocore import UNSIGNED  # type: ignore[import-untyped]
from botocore.config import Config as BotocoreConfig  # type: ignore[import-untyped]
from botocore.exceptions import (  # type: ignore[import-untyped]
    BotoCoreError,
    ClientError,
)
from pyart.io.nexrad_level3 import NEXRADLevel3File  # type: ignore[import-untyped]

from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, ScanRef
from radar_service.sites import Site

_PRODUCTS = frozenset({"N0B", "N0Q"})
_DEFAULT_PRODUCT = "N0B"
_FALLBACK_FROM = "N0B"
_FALLBACK_TO = "N0Q"


class Level3Source:
    """Discovery, download, and decode for Level III NIDS products."""

    name = "l3"
    products = _PRODUCTS
    default_product = _DEFAULT_PRODUCT

    def __init__(self, *, bucket: str, region: str, client: Any | None = None) -> None:
        self.bucket = bucket
        self.region = region
        self._client = client if client is not None else boto3.client(
            "s3", region_name=region, config=BotocoreConfig(signature_version=UNSIGNED)
        )

    def latest(self, site: Site, product: str) -> ScanRef | None:
        if product not in self.products:
            raise ServiceError(
                "unsupported", f"product {product!r} is not a Level III product"
            )

        ref = self._latest_for(site, product, requested=product)
        if ref is None and product == _FALLBACK_FROM:
            # Level III product-selection rule, not a client concern.
            ref = self._latest_for(site, _FALLBACK_TO, requested=_FALLBACK_FROM)
        return ref

    def _latest_for(self, site: Site, product: str, *, requested: str) -> ScanRef | None:
        now = dt.datetime.now(dt.UTC)
        for day in (now, now - dt.timedelta(days=1)):
            prefix = f"{site.code}_{product}_{day:%Y_%m_%d}"
            entries = self._list(prefix)
            if not entries:
                continue
            # Keys embed the scan timestamp, zero-padded, so lexical max is
            # chronological max within a day prefix.
            key, uploaded_at = max(entries, key=lambda kv: kv[0])
            return ScanRef(
                source=self.name,
                site=site,
                product=product,
                requested_product=requested,
                identity=key,
                scan_time=_scan_time_from_key(key, fallback=uploaded_at),
                uploaded_at=uploaded_at,
                complete=True,  # a NIDS object is whole or absent
                locator=(key,),
            )
        return None

    def _list(self, prefix: str) -> list[tuple[str, dt.datetime]]:
        entries: list[tuple[str, dt.datetime]] = []
        try:
            paginator = self._client.get_paginator("list_objects_v2")
            for page in paginator.paginate(Bucket=self.bucket, Prefix=prefix):
                for item in page.get("Contents", []):
                    entries.append((item["Key"], item["LastModified"]))
        # BotoCoreError too, not just ClientError: EndpointConnectionError,
        # ConnectTimeoutError, ReadTimeoutError and friends derive from it,
        # and their str() carries the bucket, region and prefix. Catching
        # only ClientError lets those propagate around every careful detail
        # string in this file.
        except (BotoCoreError, ClientError) as exc:
            raise ServiceError("internal", "object listing failed") from exc
        return entries

    def download(self, ref: ScanRef) -> bytes:
        try:
            body = self._client.get_object(Bucket=self.bucket, Key=ref.locator[0])["Body"]
            data: bytes = body.read()
            return data
        except (BotoCoreError, ClientError) as exc:
            raise ServiceError("internal", "object download failed") from exc

    def decode(self, raw: bytes, ref: ScanRef) -> DecodedScan:
        with tempfile.NamedTemporaryFile(suffix=".nids") as tmp:
            tmp.write(raw)
            tmp.flush()
            try:
                radar = pyart.io.read_nexrad_level3(tmp.name)
            except Exception as exc:
                raise ServiceError("decode_failed", "could not read NIDS bytes") from exc
            try:
                vcp = _read_vcp(tmp.name)
            except Exception as exc:
                raise ServiceError("decode_failed", "could not read NIDS header") from exc

        try:
            field_name = _reflectivity_field(radar)
            scan_time = _as_datetime(pyart.util.datetime_from_radar(radar))
            elevation = float(radar.fixed_angle["data"][0])
        except Exception as exc:
            raise ServiceError("decode_failed", "NIDS scan is missing expected fields") from exc

        return DecodedScan(
            radar=radar,
            site=ref.site,
            source=self.name,
            product=ref.product,
            requested_product=ref.requested_product,
            scan_time=scan_time,
            elevation_deg=elevation,
            vcp=vcp,
            field_name=field_name,
            complete=True,
            uploaded_at=ref.uploaded_at,
        )


def _as_datetime(value: Any) -> dt.datetime:
    """Coerce Py-ART's scan time to a tz-aware stdlib datetime.

    Py-ART 2.2.5's datetime_from_radar returns a cftime.DatetimeGregorian,
    NOT a datetime: isinstance(value, datetime) is False and .replace(tzinfo=)
    raises TypeError. Calling .replace(tzinfo=...) on it -- as an earlier draft
    did -- makes every Level III decode fail with decode_failed.
    """
    if isinstance(value, dt.datetime):
        return value if value.tzinfo is not None else value.replace(tzinfo=dt.UTC)
    # Index the tuple rather than star-unpacking it: mypy cannot prove a
    # star-unpack yields exactly six positional arguments and reports
    # 'datetime gets multiple values for keyword argument "tzinfo"'.
    t = value.timetuple()
    return dt.datetime(
        t.tm_year, t.tm_mon, t.tm_mday, t.tm_hour, t.tm_min, t.tm_sec, tzinfo=dt.UTC
    )


def _read_vcp(path: str) -> int:
    """Read the VCP from the NIDS Product Description Block.

    read_nexrad_level3 does not copy vcp into radar.metadata, but the value is
    right there in prod_descr -- pyart/io/nexrad_level3.py declares
    ("vcp", INT2) in the PDB layout. Opening the file directly is cheap and is
    what the Level III path already did to read the site code.
    """
    nfile = NEXRADLevel3File(path)
    try:
        return int(nfile.prod_descr["vcp"])
    finally:
        nfile.close()


def _reflectivity_field(radar: Any) -> str:
    """The field both renderers read.

    N0B (code 153) and N0Q (code 94) both map to "reflectivity" in Py-ART's
    default config, the same name Level II uses, which is what lets one
    renderer consume either source.
    """
    if "reflectivity" in radar.fields:
        return "reflectivity"
    return str(next(iter(radar.fields)))


def _scan_time_from_key(key: str, *, fallback: dt.datetime) -> dt.datetime:
    """Parse SSS_PPP_YYYY_MM_DD_HH_MM_SS; fall back to S3 LastModified."""
    parts = key.rsplit("_", 6)
    if len(parts) == 7:
        try:
            return dt.datetime.strptime("_".join(parts[1:]), "%Y_%m_%d_%H_%M_%S").replace(
                tzinfo=dt.UTC
            )
        except ValueError:
            pass
    return fallback
```

- [ ] **Step 5: Implement the source registry**

Create `service/src/radar_service/sources/__init__.py`:

```python
"""Source registry. A new source is a new module plus one entry here."""

from __future__ import annotations

from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.sources.base import Source
from radar_service.sources.level3 import Level3Source

SOURCE_NAMES: tuple[str, ...] = ("l2", "l3")
DEFAULT_SOURCE = "l2"


def build_sources(config: Config) -> dict[str, Source]:
    """Construct every source from configuration.

    Task 6 adds the "l2" entry along with level2.py. Until then this builds
    the sources that exist: a forward import of a module the next task
    creates would make this function raise ImportError on every call, and
    would need a type: ignore that someone has to remember to delete.
    SOURCE_NAMES still advertises both, because it is the wire contract the
    HTTP layer validates against and it does not change between tasks.
    """
    return {
        "l3": Level3Source(bucket=config.s3_bucket_l3, region=config.aws_region),
    }


def validate_source_name(name: str) -> str:
    if name not in SOURCE_NAMES:
        raise ServiceError("unsupported", f"source must be one of {list(SOURCE_NAMES)}")
    return name


__all__ = [
    "DEFAULT_SOURCE",
    "SOURCE_NAMES",
    "Source",
    "build_sources",
    "validate_source_name",
]
```

**Note:** `build_sources` builds only the sources that exist. Task 6 adds the `l2` entry along with `level2.py` (its Step 3b). `SOURCE_NAMES` and `DEFAULT_SOURCE` already advertise both, because they are the wire contract Task 13 validates against and must not change between tasks. `test_build_sources_builds_only_what_exists` asserts the registry is exactly `["l3"]` today, so it fails in Task 6 and forces that builder to update it — which is the point.

- [ ] **Step 6: Run the test to verify it passes**

Run: `cd service && uv run pytest tests/test_level3.py -v`
Expected: PASS — 14 passed. That is 13 test functions, one of which (the S3-failure case) is parametrized over two exception hierarchies.

If `test_decode_the_committed_fixture` fails on `scan.vcp == 35`, print `NEXRADLevel3File(path).prod_descr` and confirm the key name under Py-ART 2.2.5 before changing the assertion — the spec's measurement was taken on 1.19.5 and this is one of the version-sensitive behaviors Task 5 exists to verify.

- [ ] **Step 7: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 8: Commit**

```bash
git add service/src/radar_service/sources/ service/tests/test_level3.py
git commit -m "feat(task-5): Source protocol and the Level III source"
```

---

### Task 6: The Level II source

Keyed on the **4-char ICAO**, not the 3-char code. Volumes cycle through slot directories 0–999; the freshest is the slot whose newest chunk filename has the largest `YYYYMMDD-HHMMSS` prefix. Chunk keys are `{ICAO}/{slot}/{YYYYMMDD-HHMMSS}-{NNN}-{TYPE}` where `TYPE` is `S` (start), `I` (intermediate), or `E` (end).

**Files:**
- Create: `service/src/radar_service/sources/level2.py`
- Modify: `service/src/radar_service/sources/__init__.py` (register the source; Task 5 deferred the entry)

**Declaring the protocol's data members:** `Source` declares `name`, `products` and `default_product` as plain instance attributes, so a `ClassVar[str]` or `Final` declaration in `level2.py` is a `mypy --strict` error. Use bare class-body assignments, as `level3.py` does.
- Test: `service/tests/test_level2.py`

**Interfaces:**
- Consumes: `model.ScanRef`, `model.DecodedScan`, `sites.Site`, `errors.ServiceError`.
- Produces: `sources.level2.Level2Source(bucket: str, region: str, client: Any | None = None)` satisfying `Source`. Also `sources.level2.select_sweep(radar) -> int`, exported so its rule is independently testable.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_level2.py`:

```python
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
        s3_bucket, slot=3, stamp="20260918-150000",
        chunks=[("002-I", b"second"), ("001-S", b"first"), ("003-E", b"third")],
    )
    src = _source(s3_bucket)
    ref = src.latest(ATX, "base_reflectivity")
    assert ref is not None
    assert src.download(ref) == b"firstsecondthird"


def test_complete_is_true_only_when_an_end_chunk_is_present(s3_bucket) -> None:
    _put_volume(s3_bucket, slot=4, stamp="20260918-160000",
                chunks=[("001-S", b"a"), ("002-I", b"b")])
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


def test_unsupported_product_raises(s3_bucket) -> None:
    with pytest.raises(ServiceError) as exc:
        _source(s3_bucket).latest(ATX, "N0B")
    assert exc.value.code == "unsupported"


def test_decode_the_committed_fixture(s3_bucket) -> None:
    from radar_service.model import ScanRef

    raw = gzip.decompress(FIXTURE.read_bytes())
    ref = ScanRef(
        source="l2", site=ATX, product="base_reflectivity",
        requested_product="base_reflectivity", identity="20260918-143000",
        scan_time=datetime(2026, 9, 18, 14, 30, tzinfo=UTC),
        uploaded_at=datetime(2026, 9, 18, 14, 31, tzinfo=UTC),
        complete=True, locator=("KATX/1/20260918-143000-001-S",),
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
        source="l2", site=ATX, product="base_reflectivity",
        requested_product="base_reflectivity", identity="x",
        scan_time=datetime(2026, 9, 18, tzinfo=UTC),
        uploaded_at=datetime(2026, 9, 18, tzinfo=UTC),
        complete=True, locator=("KATX/1/x",),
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
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_level2.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.sources.level2'`.

- [ ] **Step 3: Implement `sources/level2.py`**

```python
"""NEXRAD Level II source, reading the real-time chunks bucket.

Keyed on the 4-char ICAO. Volumes cycle through slot directories 0-999, and
the freshest volume is the slot whose newest chunk filename carries the
largest YYYYMMDD-HHMMSS prefix. Discovery fans out one LIST per slot, which
is what DRAS's renderer does today.

Chunk keys are {ICAO}/{slot}/{YYYYMMDD-HHMMSS}-{NNN}-{TYPE} with TYPE in
{S, I, E}. An in-progress volume (no E chunk) is still served -- rendering
whatever chunks exist is correct -- but it is marked incomplete, which M2's
archive uses to avoid permanently storing a truncated volume.
"""

from __future__ import annotations

import datetime as dt
import io
from concurrent.futures import ThreadPoolExecutor
from typing import Any

import boto3  # type: ignore[import-untyped]
import numpy as np
import pyart  # type: ignore[import-untyped]
from botocore import UNSIGNED  # type: ignore[import-untyped]
from botocore.config import Config as BotocoreConfig  # type: ignore[import-untyped]
from botocore.exceptions import (  # type: ignore[import-untyped]
    BotoCoreError,
    ClientError,
)

from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, ScanRef
from radar_service.sites import Site

VOLUME_SLOTS = range(1000)
_PRODUCTS = frozenset({"base_reflectivity"})
_DEFAULT_PRODUCT = "base_reflectivity"
_STAMP_LEN = 15  # len("YYYYMMDD-HHMMSS")

# Tolerance when grouping sweeps by "lowest tilt". The fixture's lowest
# elevation is 0.48 degrees, not 0.50, so exact matching fails.
_ELEVATION_TOLERANCE_DEG = 0.15


class Level2Source:
    """Discovery, download, and decode for Level II volumes."""

    name = "l2"
    products = _PRODUCTS
    default_product = _DEFAULT_PRODUCT

    def __init__(
        self,
        *,
        bucket: str,
        region: str,
        client: Any | None = None,
        list_workers: int = 64,
    ) -> None:
        self.bucket = bucket
        self.region = region
        self.list_workers = list_workers
        self._client = client if client is not None else boto3.client(
            "s3",
            region_name=region,
            # Derived, not hardcoded: a caller raising list_workers past the
            # pool size gets connection contention and botocore warnings.
            config=BotocoreConfig(
                signature_version=UNSIGNED, max_pool_connections=list_workers
            ),
        )

    def latest(self, site: Site, product: str) -> ScanRef | None:
        if product not in self.products:
            raise ServiceError(
                "unsupported", f"product {product!r} is not a Level II product"
            )

        def chunks_for(slot: int) -> tuple[int, list[tuple[str, dt.datetime]]]:
            return slot, self._list(f"{site.icao}/{slot}/")

        with ThreadPoolExecutor(max_workers=self.list_workers) as pool:
            results = list(pool.map(chunks_for, VOLUME_SLOTS))

        non_empty = [
            (slot, sorted(entries, key=lambda kv: kv[0]))
            for slot, entries in results
            if entries
        ]
        if not non_empty:
            return None

        def stamp_of(item: tuple[int, list[tuple[str, dt.datetime]]]) -> str:
            return item[1][-1][0].rsplit("/", 1)[-1][:_STAMP_LEN]

        def has_started_only(item: tuple[int, list[tuple[str, dt.datetime]]]) -> bool:
            """True when a slot holds nothing but a volume-header chunk.

            Serving an in-progress volume is deliberate -- the renderer works
            on whatever chunks are present, and a partial render expires with
            the cache. That reasoning assumes there is something to render.
            A slot holding only the -S chunk has the volume header and the
            first radials and nothing else, so it decodes to a fraction of a
            sweep or fails outright -- and because it carries the newest
            stamp, it would beat the complete volume next to it for the first
            seconds of every 4-6 minute cycle, at every site.
            """
            suffixes = [key.rsplit("/", 1)[-1][-2:] for key, _ in item[1]]
            return all(suffix == "-S" for suffix in suffixes)

        usable = [item for item in non_empty if not has_started_only(item)]
        # Fall back to the header-only volume only when it is all there is:
        # a 502 the caller can retry beats inventing a scan that is not there.
        _slot, entries = max(usable or non_empty, key=stamp_of)
        stamp = stamp_of((_slot, entries))

        # A slot mid-overwrite can hold two volumes; keep only the winner's.
        winning = [
            (key, uploaded)
            for key, uploaded in entries
            if key.rsplit("/", 1)[-1].startswith(stamp)
        ]
        complete = any(key.rsplit("/", 1)[-1].endswith("-E") for key, _ in winning)

        try:
            scan_time = dt.datetime.strptime(stamp, "%Y%m%d-%H%M%S").replace(tzinfo=dt.UTC)
        except ValueError as exc:
            raise ServiceError("internal", "unparseable volume timestamp") from exc

        return ScanRef(
            source=self.name,
            site=site,
            product=product,
            requested_product=product,
            identity=stamp,
            scan_time=scan_time,
            uploaded_at=max(uploaded for _k, uploaded in winning),
            complete=complete,
            locator=tuple(key for key, _ in winning),
        )

    def _list(self, prefix: str) -> list[tuple[str, dt.datetime]]:
        entries: list[tuple[str, dt.datetime]] = []
        try:
            paginator = self._client.get_paginator("list_objects_v2")
            for page in paginator.paginate(Bucket=self.bucket, Prefix=prefix):
                for item in page.get("Contents", []):
                    entries.append((item["Key"], item["LastModified"]))
        # BotoCoreError too, not just ClientError: EndpointConnectionError,
        # ConnectTimeoutError, ReadTimeoutError and friends derive from it,
        # and their str() carries the bucket, region and prefix. Catching
        # only ClientError lets those propagate around every careful detail
        # string in this file.
        except (BotoCoreError, ClientError) as exc:
            raise ServiceError("internal", "object listing failed") from exc
        return entries

    def download(self, ref: ScanRef) -> bytes:
        """Fetch every chunk concurrently and concatenate in chunk-number order.

        ref.locator is already sorted lexically, which equals chunk-number
        order because the chunk-number field is zero-padded to three digits.
        """

        def fetch(key: str) -> bytes:
            try:
                body = self._client.get_object(Bucket=self.bucket, Key=key)["Body"]
                data: bytes = body.read()
                return data
            except (BotoCoreError, ClientError) as exc:
                raise ServiceError("internal", "object download failed") from exc

        with ThreadPoolExecutor(max_workers=self.list_workers) as pool:
            parts = list(pool.map(fetch, ref.locator))
        return b"".join(parts)

    def decode(self, raw: bytes, ref: ScanRef) -> DecodedScan:
        try:
            radar = pyart.io.read_nexrad_archive(io.BytesIO(raw))
        except Exception as exc:
            raise ServiceError("decode_failed", "could not read Level II volume") from exc

        try:
            sweep = select_sweep(radar)
            single = radar.extract_sweeps([sweep])
            elevation = float(np.asarray(single.fixed_angle["data"])[0])
            scan_time = _sweep_time(single, fallback=ref.scan_time)
            vcp = _vcp(single)
        except ServiceError:
            raise
        except Exception as exc:
            raise ServiceError("decode_failed", "Level II volume is missing expected fields") from exc

        return DecodedScan(
            radar=single,
            site=ref.site,
            source=self.name,
            product=ref.product,
            requested_product=ref.requested_product,
            scan_time=scan_time,
            elevation_deg=elevation,
            vcp=vcp,
            field_name="reflectivity",
            complete=ref.complete,
            uploaded_at=ref.uploaded_at,
        )


def select_sweep(radar: Any) -> int:
    """Index of the sweep to render.

    "The lowest elevation sweep" is ambiguous on a real volume: VCP 35 has
    four sweeps at 0.48 degrees -- a surveillance cut, a Doppler cut, and
    SAILS/MRLE repeats several minutes later. The rule is the LAST
    SURVEILLANCE cut within tolerance of the minimum elevation: last because
    fresher, surveillance because a Doppler cut's reflectivity is
    range-folded.

    Py-ART returns sweeps in VCP order, NOT sorted by elevation, so index 0
    is not reliably the lowest tilt. DRAS's renderer assumes it is and gets
    away with it only because VCP order happens to start low.
    """
    angles = np.asarray(radar.fixed_angle["data"], dtype=float)
    if angles.size == 0:
        raise ServiceError("decode_failed", "volume has no sweeps")

    lowest = float(angles.min())
    candidates = [
        i
        for i in range(int(angles.size))
        if abs(float(angles[i]) - lowest) <= _ELEVATION_TOLERANCE_DEG
    ]
    # Surveillance cuts carry no velocity; Doppler cuts do. This -- not a
    # reflectivity valid-count -- is what separates them. On the KATX fixture
    # all four lowest-tilt sweeps carry reflectivity (220,484 / 192,812 /
    # 223,476 / 196,163), so a reflectivity condition excludes nothing and
    # would select sweep 7, a Doppler cut with range-folded reflectivity,
    # instead of sweep 6, the fresh surveillance cut.
    surveillance = [
        i
        for i in candidates
        if _field_count(radar, i, "velocity") == 0
        and _field_count(radar, i, "reflectivity") > 0
    ]
    if surveillance:
        return max(surveillance)
    with_data = [i for i in candidates if _field_count(radar, i, "reflectivity") > 0]
    if with_data:
        return max(with_data)
    # No further fallback: candidates always contains argmin(angles), because
    # argmin is by definition within tolerance of the minimum, so a
    # `if candidates` branch here would be unreachable and would read as
    # though the tolerance band might miss.
    return max(candidates)


def _field_count(radar: Any, sweep: int, field: str) -> int:
    """Valid (unmasked) sample count for one field in one sweep.

    Returns -1 for a field the volume does not carry at all, which is a
    different thing from a field that is present with no valid gates.
    select_sweep tests velocity == 0 to identify a surveillance cut, so an
    absent velocity field returning 0 would mark EVERY sweep surveillance and
    silently hand back the Doppler cut -- the exact defect the velocity rule
    exists to prevent.
    """
    if field not in radar.fields:
        return -1
    try:
        data = radar.get_field(sweep, field)
    except (KeyError, IndexError):
        return 0
    return int(np.ma.count(data))


def _sweep_time(radar: Any, *, fallback: dt.datetime) -> dt.datetime:
    """The SELECTED SWEEP's time, not the volume start.

    extract_sweeps leaves time["units"] as the volume start, and time["data"]
    as offsets in seconds from it. A SAILS repeat can be five minutes into the
    volume, so reporting the volume start would misstate freshness by that
    much -- and would nullify the reason for selecting the last surveillance
    cut at all. ScanRef.scan_time keeps the volume start, which is the
    volume's identity.
    """
    units = str(radar.time["units"])
    prefix = "seconds since "
    if not units.startswith(prefix):
        return fallback
    iso = units[len(prefix) :].removesuffix("Z")
    try:
        base = dt.datetime.fromisoformat(iso).replace(tzinfo=dt.UTC)
    except ValueError:
        return fallback
    try:
        offset = float(np.asarray(radar.time["data"]).ravel()[0])
    except (KeyError, IndexError, TypeError, ValueError):
        offset = 0.0
    return base + dt.timedelta(seconds=offset)


def _vcp(radar: Any) -> int:
    """VCP number from the volume header.

    Uses `is not None` rather than a truthy check so a present-but-zero value
    is not silently treated as missing.

    Raises rather than returning 0 when the header carries no VCP: 0 is not a
    valid VCP, so returning it satisfies the non-null-int constraint by
    fabricating a value, and ships a scan whose header says something untrue.
    """
    raw = radar.metadata.get("vcp_pattern")
    if raw is None:
        raw = radar.metadata.get("vcp")
    if raw is None:
        raise ServiceError("decode_failed", "volume header carries no VCP")
    try:
        return int(raw)
    except (TypeError, ValueError) as exc:
        raise ServiceError("decode_failed", "volume header carries no VCP") from exc
```

- [ ] **Step 3b: Register the source**

`level2.py` now exists, so the registry entry Task 5 deferred can be added.
`level2.py` imports nothing from `radar_service.sources` itself, so this is a
normal top-level import, not a lazy one.

In `service/src/radar_service/sources/__init__.py`, add the import beside the
Level III one:

```python
from radar_service.sources.level2 import Level2Source
```

and replace `build_sources`'s body and docstring with:

```python
    """Construct every source from configuration."""
    return {
        "l2": Level2Source(bucket=config.s3_bucket_l2, region=config.aws_region),
        "l3": Level3Source(bucket=config.s3_bucket_l3, region=config.aws_region),
    }
```

Run: `cd service && uv run python -c "
from radar_service.config import Config
from radar_service.sources import build_sources
print(sorted(build_sources(Config())))
"`
Expected: `['l2', 'l3']`.

- [ ] **Step 4: Run the test to verify it passes**

Run: `cd service && uv run pytest tests/test_level2.py -v`
Expected: PASS — 11 passed.

Two failures are expected to need investigation rather than a blind fix:
- If `test_decode_the_committed_fixture` fails on `scan.vcp == 35`, print `radar.metadata` keys under Py-ART 2.2.5 before changing anything. Py-ART 1.19.5 used `vcp_pattern`.
- If `test_select_sweep_takes_the_last_lowest_tilt_surveillance_cut` fails, print `radar.fixed_angle["data"]` and the per-sweep reflectivity counts and confirm the fixture's shape before adjusting `_ELEVATION_TOLERANCE_DEG`.

- [ ] **Step 5: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/sources/level2.py \
        service/src/radar_service/sources/__init__.py \
        service/tests/test_level2.py
git commit -m "feat(task-6): Level II source with explicit sweep selection"
```

---

### Task 7: `Renderer` protocol and the GeoJSON renderer

GeoJSON is the simpler renderer, so it defines the protocol. It must consume **either** source — this is the task that proves half the 2×2 matrix.

**Files:**
- Create: `service/src/radar_service/renderers/__init__.py`
- Create: `service/src/radar_service/renderers/base.py`
- Create: `service/src/radar_service/renderers/geojson.py`
- Test: `service/tests/test_geojson.py`

**Interfaces:**
- Consumes: `model.DecodedScan`, `model.RenderOptions`, `config.Config`.
- Produces:
  - `renderers.base.Renderer` — Protocol: `name: str`, `media_type: str`, `accepts_view_options: bool`, `render(scan, opts, config) -> RenderResult`.
  - `renderers.base.RenderResult` — frozen dataclass: `payload: bytes`, `bbox: list[float] | None`.
  - `renderers.geojson.GeoJsonRenderer()`.
  - `renderers.get_renderer(name) -> Renderer`, `renderers.RENDERER_NAMES: tuple[str, ...]`, `renderers.DEFAULT_RENDERER: str`.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_geojson.py`:

```python
import gzip
import io
import json
from datetime import UTC, datetime
from pathlib import Path

import pytest

from radar_service.config import Config
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.sites import resolve

FIXTURES = Path(__file__).parent / "fixtures"
ATX = resolve("ATX")
TLX = resolve("TLX")
assert ATX is not None and TLX is not None
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


@pytest.fixture
def l2_scan() -> DecodedScan:
    from radar_service.sources.level2 import Level2Source

    raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    ref = ScanRef(
        source="l2", site=ATX, product="base_reflectivity",
        requested_product="base_reflectivity", identity="20260918-143000",
        scan_time=WHEN, uploaded_at=WHEN, complete=True, locator=("k",),
    )
    return Level2Source(bucket="b", region="us-east-1", client=object()).decode(raw, ref)


@pytest.fixture
def l3_scan() -> DecodedScan:
    from radar_service.sources.level3 import Level3Source

    raw = (FIXTURES / "TLX_N0B.nids").read_bytes()
    ref = ScanRef(
        source="l3", site=TLX, product="N0B", requested_product="N0B",
        identity="TLX_N0B_2026_07_20_16_30_55", scan_time=WHEN,
        uploaded_at=WHEN, complete=True, locator=("k",),
    )
    return Level3Source(bucket="b", region="us-east-1", client=object()).decode(raw, ref)


def _render(scan: DecodedScan, config: Config | None = None):
    from radar_service.renderers.geojson import GeoJsonRenderer

    cfg = config or Config()
    return GeoJsonRenderer().render(scan, RenderOptions(), cfg)


def test_renderer_metadata() -> None:
    from radar_service.renderers.geojson import GeoJsonRenderer

    r = GeoJsonRenderer()
    assert r.name == "geojson"
    assert r.media_type == "application/geo+json"
    assert r.accepts_view_options is False


def test_renders_from_level3(l3_scan: DecodedScan) -> None:
    result = _render(l3_scan)
    doc = json.loads(result.payload)
    assert doc["type"] == "FeatureCollection"
    assert len(doc["features"]) > 0
    assert result.bbox is not None and len(result.bbox) == 4


def test_renders_from_level2(l2_scan: DecodedScan) -> None:
    """The new matrix cell: a Level II volume contoured to GeoJSON."""
    result = _render(l2_scan)
    doc = json.loads(result.payload)
    assert doc["type"] == "FeatureCollection"
    assert len(doc["features"]) > 0
    assert result.bbox is not None and len(result.bbox) == 4


def test_features_carry_dbz_band_bounds(l3_scan: DecodedScan) -> None:
    doc = json.loads(_render(l3_scan).payload)
    for feature in doc["features"]:
        props = feature["properties"]
        assert isinstance(props["dbz_min"], int)
        assert isinstance(props["dbz_max"], int)
        assert props["dbz_max"] > props["dbz_min"]


def test_default_levels_top_out_at_75_not_80(l3_scan: DecodedScan) -> None:
    doc = json.loads(_render(l3_scan).payload)
    assert max(f["properties"]["dbz_max"] for f in doc["features"]) <= 80
    assert min(f["properties"]["dbz_min"] for f in doc["features"]) >= 5


def test_bbox_is_lon_lat_ordered(l3_scan: DecodedScan) -> None:
    min_lon, min_lat, max_lon, max_lat = _render(l3_scan).bbox
    assert -180 <= min_lon < max_lon <= 180
    assert -90 <= min_lat < max_lat <= 90


def test_payload_is_single_line_json(l3_scan: DecodedScan) -> None:
    payload = _render(l3_scan).payload
    assert b"\n" not in payload


def test_decimate_shrinks_the_payload(l2_scan: DecodedScan) -> None:
    full = _render(l2_scan, Config())
    thinned = _render(l2_scan, Config(geojson_decimate=4))
    assert len(thinned.payload) < len(full.payload)


def test_empty_field_yields_an_empty_collection_not_an_error(
    l3_scan: DecodedScan,
) -> None:
    import numpy as np

    from radar_service.renderers.geojson import GeoJsonRenderer

    blanked = l3_scan.radar
    blanked.fields["reflectivity"]["data"] = np.ma.masked_all_like(
        blanked.fields["reflectivity"]["data"]
    )
    scan = DecodedScan(
        radar=blanked, site=l3_scan.site, source=l3_scan.source,
        product=l3_scan.product, requested_product=l3_scan.requested_product,
        scan_time=l3_scan.scan_time, elevation_deg=l3_scan.elevation_deg,
        vcp=l3_scan.vcp, field_name=l3_scan.field_name, complete=True,
        uploaded_at=l3_scan.uploaded_at,
    )
    result = GeoJsonRenderer().render(scan, RenderOptions(), Config())
    doc = json.loads(result.payload)
    assert doc["type"] == "FeatureCollection"
    assert doc["features"] == []
    assert doc["metadata"]["site"] == "TLX"
    assert result.bbox is None


def test_negative_dbz_bands_round_trip(l3_scan: DecodedScan) -> None:
    """A band with negative bounds must parse, not crash.

    geojsoncontour titles a band as "%.2f-%.2f ", so a negative lower bound
    reads "-10.00--5.00 " and splitting on the separator yields four parts.
    Clear-air products routinely start below zero and GEOJSON_DBZ_LEVELS
    accepts a negative start, so this is ordinary configuration.
    """
    from radar_service.renderers.geojson import _parse_band

    assert _parse_band("-10.00--5.00 ") == (-10, -5)
    assert _parse_band("-5.00-0.00 ") == (-5, 0)
    assert _parse_band("5.00-10.00 ") == (5, 10)


def test_empty_collection_carries_the_full_metadata(l3_scan: DecodedScan) -> None:
    """The echo-free payload must not be a thinner document than the normal one."""
    import numpy as np

    from radar_service.renderers.geojson import GeoJsonRenderer

    scan = l3_scan
    field = scan.radar.fields[scan.field_name]["data"]
    scan.radar.fields[scan.field_name]["data"] = np.ma.masked_all_like(field)
    try:
        result = GeoJsonRenderer().render(scan, RenderOptions(), Config())
    finally:
        scan.radar.fields[scan.field_name]["data"] = field

    doc = json.loads(result.payload)
    assert doc["features"] == []
    assert result.bbox is None
    assert doc["metadata"]["bbox"] is None
    assert doc["metadata"]["site"] == scan.site.code
    assert doc["metadata"]["scan_time"].endswith("Z")
    assert doc["metadata"]["source"] == scan.source


def test_get_renderer_builds_only_what_exists() -> None:
    """Fails in Task 9, which is the point.

    Task 9 adds the "png" branch to get_renderer. This asserts today's shape so
    that omission cannot pass silently; the Task 9 builder updates it.
    """
    from radar_service import renderers

    assert renderers.get_renderer("geojson").name == "geojson"
    with pytest.raises(ServiceError) as caught:
        renderers.get_renderer("png")
    assert caught.value.code == "unsupported"


def test_registry_lists_both_renderers() -> None:
    from radar_service import renderers

    assert set(renderers.RENDERER_NAMES) == {"png", "geojson"}
    assert renderers.DEFAULT_RENDERER == "png"
```

Both fixtures are function-scoped on purpose: the last test mutates the decoded radar in place, and a module-scoped fixture would leak that into its neighbours. Decoding costs about a second per test, which is the right trade.

- [ ] **Step 2: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_geojson.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.renderers'`.

- [ ] **Step 3: Implement `renderers/base.py`**

```python
"""The Renderer protocol: everything about what goes on the wire.

Two implementors on day one (png, geojson). A renderer consumes a DecodedScan
and knows nothing about which source produced it -- that is what makes the
source x format matrix work.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any, Protocol, runtime_checkable

import numpy as np

from radar_service.config import Config
from radar_service.model import DecodedScan, RenderOptions


def extent_of(
    lon: np.ndarray[Any, Any], lat: np.ndarray[Any, Any]
) -> list[float]:
    """The lon/lat bounding box of a set of gates, GeoJSON-ordered.

    Lives here because both renderers must produce the SAME bbox for the
    same scan: it describes the DATA extent, not the rendered view, and a
    center/range override must not change it. Two copies of this arithmetic
    would let RenderResult.bbox quietly mean two different things depending
    on the requested format.
    """
    return [
        float(lon.min()),
        float(lat.min()),
        float(lon.max()),
        float(lat.max()),
    ]


@dataclass(frozen=True)
class RenderResult:
    """Rendered bytes plus the data extent they describe."""

    payload: bytes
    bbox: list[float] | None


@runtime_checkable
class Renderer(Protocol):
    name: str
    media_type: str
    accepts_view_options: bool

    def render(
        self, scan: DecodedScan, opts: RenderOptions, config: Config
    ) -> RenderResult:
        """Render one scan. Raises ServiceError on failure."""
        ...
```

- [ ] **Step 4: Implement `renderers/geojson.py`**

```python
"""Contour a scan's reflectivity field into GeoJSON isobands.

Ported from stormglass's radar/decode.py, generalized to take a DecodedScan
from either source rather than reading NIDS bytes itself.

On payload size: a Level II sweep and an N0B product are the same geometry to
within half a percent -- N0B is product code 153, the super-resolution
0.5-degree reflectivity cut derived from that same sweep, not a decimated
product. So L2 -> GeoJSON is not denser than the L3 path already running in
production, and GEOJSON_DECIMATE defaults to 1.
"""

from __future__ import annotations

import json
import re
from typing import Any

import geojsoncontour  # type: ignore[import-untyped]
import matplotlib.pyplot as plt
import numpy as np

from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, RenderOptions, iso_z
from radar_service.renderers.base import RenderResult, extent_of


class GeoJsonRenderer:
    """Reflectivity isobands as a GeoJSON FeatureCollection."""

    name = "geojson"
    media_type = "application/geo+json"
    accepts_view_options = False

    def render(
        self, scan: DecodedScan, opts: RenderOptions, config: Config
    ) -> RenderResult:
        lon, lat, values = _finite_gates(scan, config.geojson_decimate)
        if values.size == 0:
            # Clear air is a valid answer, not a failure: on a quiet day there
            # genuinely is no echo above the lowest band. Returning an empty
            # FeatureCollection is what stormglass does today, and reusing
            # no_recent_scan here would contradict its own definition ("no
            # object found") after a successful discovery, download and decode.
            return RenderResult(payload=_empty_collection(scan), bbox=None)

        bbox = extent_of(lon, lat)

        levels = config.dbz_level_values()
        fig, ax = plt.subplots()
        try:
            contours = ax.tricontourf(lon, lat, values, levels=levels, extend="neither")
            collection: dict[str, Any] = geojsoncontour.contourf_to_geojson(
                contours, ndigits=5, serialize=False
            )
            # Inside the try: band tagging reads geojsoncontour's own
            # output, so a surprise in that format is part of the same
            # failure surface as the contouring itself. Outside, it would
            # escape uncoded after the expensive work had already completed.
            for feature in collection["features"]:
                low, high = _parse_band(feature["properties"]["title"])
                feature["properties"]["dbz_min"] = low
                feature["properties"]["dbz_max"] = high
        except ServiceError:
            raise
        except Exception as exc:
            raise ServiceError("internal", "could not contour reflectivity") from exc
        finally:
            plt.close(fig)

        collection["metadata"] = _embedded_metadata(scan, bbox)

        payload = json.dumps(collection, separators=(",", ":")).encode("utf-8")
        return RenderResult(payload=payload, bbox=bbox)


# geojsoncontour writes contourf titles as "%.2f-%.2f ". Both bounds may be
# negative, so the separator is the hyphen that is NOT preceded by the start
# of the string or by another hyphen.
_BAND_TITLE = re.compile(r"(-?\d+(?:\.\d+)?)-(-?\d+(?:\.\d+)?)")


def _empty_collection(scan: DecodedScan) -> bytes:
    """A well-formed, echo-free FeatureCollection."""
    return json.dumps(
        {
            "type": "FeatureCollection",
            "features": [],
            "metadata": _embedded_metadata(scan, None),
        },
        separators=(",", ":"),
    ).encode("utf-8")


def _embedded_metadata(scan: DecodedScan, bbox: list[float] | None) -> dict[str, Any]:
    """A documented STRICT SUBSET of the X-Radar-Metadata envelope.

    The renderer cannot know data_age_seconds, and re-serializing a
    multi-megabyte FeatureCollection just to add seven fields is not worth it.
    Every key here must appear in Metadata.to_dict() with an identical value;
    a contract test asserts exactly that.
    """
    return {
        "site": scan.site.code,
        "icao": scan.site.icao,
        "source": scan.source,
        "product": scan.product,
        # iso_z, not strftime: strftime formats wall-clock fields and
        # ignores tzinfo, so a raw call here would reopen the naive-datetime
        # hole model.iso_z exists to close -- in a public payload.
        "scan_time": iso_z(scan.scan_time),
        "bbox": bbox,
    }


def _finite_gates(
    scan: DecodedScan, decimate: int
) -> tuple[np.ndarray[Any, Any], np.ndarray[Any, Any], np.ndarray[Any, Any]]:
    """Flatten to finite (lon, lat, dBZ) triples, optionally decimated.

    Decimation is 2-D (`[::n, ::n]`), so a stride of n cuts point count by
    roughly n squared.
    """
    field = scan.radar.fields[scan.field_name]["data"]
    lon = np.asarray(scan.radar.gate_longitude["data"])
    lat = np.asarray(scan.radar.gate_latitude["data"])
    # np.ma.filled is unannotated in numpy 2.1.3, so a bare call is a
    # [no-untyped-call] error under mypy --strict.
    values = np.asarray(np.ma.filled(field, np.nan))  # type: ignore[no-untyped-call]

    if decimate > 1:
        lon = lon[::decimate, ::decimate]
        lat = lat[::decimate, ::decimate]
        values = values[::decimate, ::decimate]

    lon_flat = lon.ravel()
    lat_flat = lat.ravel()
    val_flat = np.asarray(values).ravel()

    finite = np.isfinite(val_flat) & np.isfinite(lon_flat) & np.isfinite(lat_flat)
    return lon_flat[finite], lat_flat[finite], val_flat[finite]


def _parse_band(title: str) -> tuple[int, int]:
    """Parse geojsoncontour's 'LOW.00-HIGH.00 ' title into band bounds.

    A regex, not split("-"): geojsoncontour formats the title as
    "%.2f-%.2f ", so a band with a negative bound reads "-10.00--5.00 " and
    splitting on the separator yields four parts. Negative dBZ bands are
    ordinary configuration -- clear-air products routinely start at -28 or
    -10 dBZ, and GEOJSON_DBZ_LEVELS accepts a negative start -- so this must
    parse them, not reject them.
    """
    match = _BAND_TITLE.fullmatch(title.strip())
    if match is None:
        raise ServiceError(
            "internal", "contour band title was not in the expected format"
        )
    return round(float(match.group(1))), round(float(match.group(2)))
```

- [ ] **Step 5: Implement the renderer registry**

Create `service/src/radar_service/renderers/__init__.py`:

```python
"""Renderer registry. A new renderer is a new module plus one entry here."""

from __future__ import annotations

from radar_service.errors import ServiceError
from radar_service.renderers.base import Renderer, RenderResult

RENDERER_NAMES: tuple[str, ...] = ("png", "geojson")
DEFAULT_RENDERER = "png"


def get_renderer(name: str) -> Renderer:
    """Construct a renderer by name.

    Task 9 adds the "png" branch along with png.py. Until then this builds the
    renderers that exist: a branch importing a module the next task creates is
    analysed by mypy --strict regardless of runtime reachability, so it needs
    two narrow ignores that someone has to remember to delete. RENDERER_NAMES
    still advertises both, because it is the wire contract the HTTP layer
    validates against and it does not change between tasks.
    """
    if name == "geojson":
        from radar_service.renderers.geojson import GeoJsonRenderer

        return GeoJsonRenderer()
    raise ServiceError("unsupported", f"format must be one of {list(RENDERER_NAMES)}")


__all__ = [
    "DEFAULT_RENDERER",
    "RENDERER_NAMES",
    "RenderResult",
    "Renderer",
    "get_renderer",
]
```

**Note:** `get_renderer` builds only the renderers that exist. Task 9 adds the `png` branch along with `png.py`. `RENDERER_NAMES` and `DEFAULT_RENDERER` already advertise both, because they are the wire contract Task 13 validates against and must not change between tasks. `test_get_renderer_builds_only_what_exists` asserts today's shape, so it fails in Task 9 and forces that builder to update it.

- [ ] **Step 6: Run the test to verify it passes**

Run: `cd service && uv run pytest tests/test_geojson.py -v`
Expected: PASS — 10 passed. `test_renders_from_level2` is the new matrix cell; if it fails, the problem is almost certainly that `gate_longitude` / `gate_latitude` have a different shape than the field after `extract_sweeps` — print all three shapes before changing the implementation.

- [ ] **Step 7: Measure the Level II GeoJSON payload and record it**

Run:
```bash
cd service && uv run python - <<'PY'
import gzip, io, json, pathlib
from datetime import UTC, datetime
from radar_service.config import Config
from radar_service.model import RenderOptions, ScanRef
from radar_service.sites import resolve
from radar_service.sources.level2 import Level2Source
from radar_service.sources.level3 import Level3Source
from radar_service.renderers.geojson import GeoJsonRenderer

F = pathlib.Path("tests/fixtures")
w = datetime(2026, 9, 18, tzinfo=UTC)
def ref(source, site, product):
    return ScanRef(source=source, site=resolve(site), product=product,
                   requested_product=product, identity="x", scan_time=w,
                   uploaded_at=w, complete=True, locator=("k",))

l2 = Level2Source(bucket="b", region="us-east-1", client=object()).decode(
    gzip.decompress((F/"KATX_test.ar2v.gz").read_bytes()), ref("l2","ATX","base_reflectivity"))
l3 = Level3Source(bucket="b", region="us-east-1", client=object()).decode(
    (F/"TLX_N0B.nids").read_bytes(), ref("l3","TLX","N0B"))

for name, scan in (("L2 KATX", l2), ("L3 TLX N0B", l3)):
    r = GeoJsonRenderer().render(scan, RenderOptions(), Config())
    print(f"{name}: {len(r.payload):,} bytes, {len(json.loads(r.payload)['features'])} features")
PY
```
Expected: both print a size. The Level II figure should be the same order of magnitude as the Level III one (single-digit to low-double-digit megabytes), **not** dramatically larger. Append both numbers to `service/tests/fixtures/README.md` under a new `## Measured GeoJSON payloads` heading, with the date and the Py-ART version, so the next person does not have to re-derive them.

If the Level II figure exceeds `MAX_PAYLOAD_BYTES` (64 MiB), stop and report it: that is a real finding that changes the default for `GEOJSON_DECIMATE`, and it is exactly the measurement this step exists to take.

- [ ] **Step 8: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 9: Commit**

```bash
git add service/src/radar_service/renderers/ service/tests/test_geojson.py service/tests/fixtures/README.md
git commit -m "feat(task-7): Renderer protocol and GeoJSON renderer across both sources"
```

---

### Task 8: Port the PNG renderer's support modules

`basemap.py`, `furniture.py`, and `views.py` are lifted from DRAS. They are cartopy/matplotlib drawing helpers with no NEXRAD logic, so this is a port, not a redesign — **do not restructure them**. The edits below are exhaustive; apply exactly these.

**Do not port DRAS's `test_basemap.py` / `test_furniture.py` / `test_station_views.py`.** They are coupled to three things that no longer exist: `decode_level2_archive` (a free function replaced by `Level2Source.decode`), a `RenderOptions` carrying styling fields (now split across `RenderOptions` and `RenderStyle`), and `scan.station_id` (now `scan.site`). Fresh tests are written in Step 6 instead, and they cover the same behavior.

**Files:**
- Create: `service/src/radar_service/renderers/style.py`
- Create: `service/src/radar_service/renderers/basemap.py` (from `dras_renderer/basemap.py`)
- Create: `service/src/radar_service/renderers/furniture.py` (from `dras_renderer/furniture.py`)
- Create: `service/src/radar_service/renderers/views.py` (from `dras_renderer/station_views.py`)
- Create: `service/scripts/cartopy_cache.py` (from `dras/renderer/scripts/cartopy_cache.py`)
- Test: `service/tests/test_renderer_support.py`

**Interfaces:**
- Consumes: `model.DecodedScan`, `sites.Site`.
- Produces:
  - `renderers.style.RenderStyle` (frozen dataclass, 21 fields) and `RenderStyle.from_env()`.
  - `renderers.basemap`: `add_land_water_fill(ax, extent)`, `add_counties(ax)`, `add_peaks(ax, extent, icao)`, `add_inland_lakes(ax)`, `add_roads(ax, ...)`, `add_cities(ax, ...)`. **`basemap.py` takes no styling object at all** — it has no `opts` parameter and never imports `RenderOptions`. Signatures are unchanged from DRAS except `add_peaks`'s third parameter, renamed to make explicit that it is the **4-char ICAO**.
  - `renderers.furniture`: `add_colorbar(ax, style)`, `add_scale_bar(ax, length_km=20.0)`, `add_radar_marker(...)`, `add_north_arrow(ax)`, `add_footer(...)`.
  - `renderers.views`: `StationView` (frozen dataclass with `center_lat`, `center_lon`, `range_km`) and `resolve(site_code: str, view: str | None) -> StationView | None`.

- [ ] **Step 1: Create `style.py`**

The deployment-wide styling options: DRAS's `RenderOptions` minus the six per-request fields. Every default is DRAS's current value (verified field-for-field against `dras_renderer/render.py:60-129`), so PNG output is unchanged.

```python
"""Deployment-wide PNG styling.

DRAS carried ~25 render options on one dataclass. Six are genuinely
per-request and live on model.RenderOptions; the rest are styling choices for
a deployment, so they are read from the environment once at startup. Putting
them on the wire would make the cache key combinatorial for no benefit.
"""

from __future__ import annotations

import os
from dataclasses import dataclass
from typing import NoReturn


def _blank(key: str) -> NoReturn:
    raise ValueError(f"{key} is set but empty; unset it to use the default")


def _bool_env(key: str, default: bool) -> bool:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    return raw.strip().lower() in {"1", "true", "yes", "on"}


def _float_env(key: str, default: float) -> float:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    return float(raw)


def _int_env(key: str, default: int) -> int:
    raw = os.environ.get(key)
    if raw is None:
        return default
    if not raw.strip():
        _blank(key)
    return int(raw)


@dataclass(frozen=True)
class RenderStyle:
    """Styling knobs, environment-configured, DRAS's defaults."""

    dpi: int = 100
    border_px: int = 15
    vmin: float = -20.0
    vmax: float = 75.0
    clutter_filter: bool = True
    # Reflectivity floor in dBZ. Anything weaker is suppressed -- kills the
    # noise floor plus most ground/sea clutter and biota. 15 dBZ is a typical
    # NWS display threshold: keeps moderate-light rain (drizzle and up) while
    # rejecting weak biological scatter and sub-precipitation echo.
    clutter_min_dbz: float = 15.0
    # Cross-correlation coefficient (RhoHV) floor. Real precipitation is
    # ~>0.95; non-meteorological returns (clutter, biology, AP) drop below
    # ~0.85. Only applied if the field is present -- NEXRAD has been dual-pol
    # since the 2013 upgrade, so every operational radar carries it.
    clutter_min_rhohv: float = 0.85
    # Despeckle: drop isolated gates smaller than this many connected cells.
    # 10 is conservative; raise to be more aggressive.
    despeckle_size: int = 10
    show_lakes: bool = True
    show_borders: bool = True
    show_cities: bool = True
    cities_max_scalerank: int = 8
    show_counties: bool = True
    show_roads: bool = True
    show_peaks: bool = True
    show_colorbar: bool = True
    show_scale_bar: bool = True
    show_north_arrow: bool = True
    show_footer: bool = True
    show_radar_marker: bool = True
    deconflict_labels: bool = True

    @classmethod
    def from_env(cls) -> RenderStyle:
        d = cls()
        return cls(
            dpi=_int_env("RENDER_DPI", d.dpi),
            border_px=_int_env("RENDER_BORDER_PX", d.border_px),
            vmin=_float_env("RENDER_VMIN", d.vmin),
            vmax=_float_env("RENDER_VMAX", d.vmax),
            clutter_filter=_bool_env("RENDER_CLUTTER_FILTER", d.clutter_filter),
            clutter_min_dbz=_float_env("RENDER_CLUTTER_MIN_DBZ", d.clutter_min_dbz),
            clutter_min_rhohv=_float_env("RENDER_CLUTTER_MIN_RHOHV", d.clutter_min_rhohv),
            despeckle_size=_int_env("RENDER_DESPECKLE_SIZE", d.despeckle_size),
            show_lakes=_bool_env("RENDER_SHOW_LAKES", d.show_lakes),
            show_borders=_bool_env("RENDER_SHOW_BORDERS", d.show_borders),
            show_cities=_bool_env("RENDER_SHOW_CITIES", d.show_cities),
            cities_max_scalerank=_int_env("RENDER_CITIES_MAX_SCALERANK", d.cities_max_scalerank),
            show_counties=_bool_env("RENDER_SHOW_COUNTIES", d.show_counties),
            show_roads=_bool_env("RENDER_SHOW_ROADS", d.show_roads),
            show_peaks=_bool_env("RENDER_SHOW_PEAKS", d.show_peaks),
            show_colorbar=_bool_env("RENDER_SHOW_COLORBAR", d.show_colorbar),
            show_scale_bar=_bool_env("RENDER_SHOW_SCALE_BAR", d.show_scale_bar),
            show_north_arrow=_bool_env("RENDER_SHOW_NORTH_ARROW", d.show_north_arrow),
            show_footer=_bool_env("RENDER_SHOW_FOOTER", d.show_footer),
            show_radar_marker=_bool_env("RENDER_SHOW_RADAR_MARKER", d.show_radar_marker),
            deconflict_labels=_bool_env("RENDER_DECONFLICT_LABELS", d.deconflict_labels),
        )
```

- [ ] **Step 2: Copy the four source files verbatim**

Run:
```bash
D=/Users/acaudill/Projects/github/dras/renderer
cp "$D/src/dras_renderer/basemap.py"        service/src/radar_service/renderers/basemap.py
cp "$D/src/dras_renderer/furniture.py"      service/src/radar_service/renderers/furniture.py
cp "$D/src/dras_renderer/station_views.py"  service/src/radar_service/renderers/views.py
mkdir -p service/scripts
cp "$D/scripts/cartopy_cache.py"            service/scripts/cartopy_cache.py
wc -l service/src/radar_service/renderers/{basemap,furniture,views}.py service/scripts/cartopy_cache.py
```
Expected: roughly 332, 197, 50, and 85 lines respectively.

- [ ] **Step 3: Rewrite imports — the mapping is exhaustive**

`dras_renderer.decode` must be in the table. `furniture.py` imports `DecodedScan` from it under `TYPE_CHECKING`; omitting the mapping leaves `from radar_service.decode import DecodedScan`, which does not exist, and `task lint` fails.

```bash
cd service && uv run python - <<'PY'
import pathlib
MAP = [
    ("dras_renderer.station_views", "radar_service.renderers.views"),
    ("dras_renderer.render",        "radar_service.renderers.png"),
    ("dras_renderer.basemap",       "radar_service.renderers.basemap"),
    ("dras_renderer.furniture",     "radar_service.renderers.furniture"),
    ("dras_renderer.decode",        "radar_service.model"),
    ("dras_renderer.version",       "radar_service.version"),
    ("dras_renderer",               "radar_service"),
]
for t in ["src/radar_service/renderers/basemap.py",
          "src/radar_service/renderers/furniture.py",
          "src/radar_service/renderers/views.py",
          "scripts/cartopy_cache.py"]:
    p = pathlib.Path(t); s = p.read_text(encoding="utf-8")
    for old, new in MAP:
        s = s.replace(old, new)
    p.write_text(s, encoding="utf-8"); print("rewrote", t)
PY
grep -rn "dras" src/radar_service/renderers/ scripts/cartopy_cache.py || echo "no dras references remain"
```
Expected: `no dras references remain`.

- [ ] **Step 4: Rename the colormap — every PNG render fails without this**

Py-ART 2.x registers its colormaps **without** the `pyart_` prefix. `'pyart_NWSRef'` is not registered in 2.2.5; the name is `'NWSRef'`, and matplotlib raises `ValueError: 'pyart_NWSRef' is not a valid value for cmap`. DRAS runs Py-ART 1.19.5, where the prefixed name still worked.

```bash
cd service && echo "--- before:"; grep -rn 'pyart_' src/radar_service/renderers/ || echo "(none)"
uv run python - <<'PY'
import pathlib

# Plain substring replace, NOT a quote-anchored regex. furniture.py has TWO
# occurrences: line 43 is `cmap="pyart_NWSRef"`, and line 27 is inside a
# docstring as ``pyart_NWSRef`` -- RST double-backticks, not quotes. A
# quote-anchored pattern silently leaves the docstring one behind, and Step 6's
# colormap test greps raw file text, so it would fail.
for t in ["src/radar_service/renderers/furniture.py",
          "src/radar_service/renderers/basemap.py",
          "src/radar_service/renderers/views.py"]:
    p = pathlib.Path(t)
    s = p.read_text(encoding="utf-8")
    count = s.count("pyart_NWSRef")
    if count:
        p.write_text(s.replace("pyart_NWSRef", "NWSRef"), encoding="utf-8")
        print(f"renamed {count} occurrence(s) in {t}")
PY
echo "--- after:"
grep -rn 'pyart_' src/radar_service/renderers/ && echo "STILL PRESENT - fix before continuing" || echo "clean"
uv run python -c "
import matplotlib.pyplot as plt, pyart
print('NWSRef registered:', 'NWSRef' in plt.colormaps())
print('pyart_NWSRef registered:', 'pyart_NWSRef' in plt.colormaps())
"
```
Expected: the "before" grep shows **two** hits in `furniture.py` (line 27 in a docstring, line 43 in the `cmap=` argument), the rename reports 2 occurrences, the "after" grep prints `clean`, and the Python check prints `NWSRef registered: True`, `pyart_NWSRef registered: False`. `render.py:305` is the third occurrence in the codebase and is handled by Task 9 Step 1.

- [ ] **Step 5: Apply the four substantive edits**

**(a) `style.py` import in `furniture.py` only.** `furniture.py` reads styling fields from its `opts` parameter. Change its annotation and import:
- Replace `from radar_service.renderers.png import RenderOptions` with `from radar_service.renderers.style import RenderStyle`.
- Change every `opts: RenderOptions` annotation to `opts: RenderStyle`.
- **`basemap.py` needs no such change** — it has no `opts` parameter and never references `RenderOptions`. Verify with `grep -n 'RenderOptions\|opts' service/src/radar_service/renderers/basemap.py`; expected: no matches. If there are matches, apply the same rename there.

**(b) `furniture.py`: replace `scan.station_id` with the site code, and rebrand.** The real signature (`furniture.py:170-175`) is:

```python
def add_footer(
    footer_ax, scan: DecodedScan, data_age_seconds: float | None, renderer_version: str
) -> None
```

It reads `scan.station_id`, `scan.elevation_deg`, and `scan.scan_time`. **Keep the `scan` parameter** — the last two still come from it. Make exactly these changes:

- rename the parameter `renderer_version` to `service_version`
- replace the body's `scan.station_id` with `scan.site.code`
- change the literal `dras-renderer v{...}` to `radar v{...}`

Do **not** add an `icao` parameter: the footer prints the site code and has no use for the ICAO. Apply the same `scan.station_id` → `scan.site.code` change anywhere else in the file (`add_radar_marker` if it reads it).

**(c) `basemap.add_peaks` takes the 4-char ICAO.** `_PEAKS_BY_STATION` is documented as *"Curated peak lists, keyed by ICAO station ID"* (`basemap.py:98`) and its keys are 4-char. Rename the parameter from `station_id` to `icao` and add this line above the dict so the next reader does not have to rediscover it:

```python
# Keyed on the 4-char ICAO (e.g. "KATX"), NOT the 3-char site code. Passing
# a 3-char code silently yields no peaks rather than raising.
```

Task 9 passes `scan.site.icao` here.

**(d) `views.py`: key presets on the 3-char code.** `_VIEWS`'s only entry is `("KATX", "metro")`. In `resolve`:
- rename the parameter `station` to `site_code`
- make the first statement `site_code = site_code.strip().upper()[-3:]`, so `TLX`, `ktlx`, and `KTLX` all resolve
- re-key `_VIEWS` so the tuple's first element is the 3-char code: `("KATX", "metro")` becomes `("ATX", "metro")`

- [ ] **Step 6: Write the tests**

Create `service/tests/test_renderer_support.py`:

```python
import matplotlib.pyplot as plt
import pytest

from radar_service.renderers import basemap, furniture, views
from radar_service.renderers.style import RenderStyle


def test_style_defaults_match_dras() -> None:
    """Every default is DRAS's, so ported PNG output is unchanged."""
    s = RenderStyle()
    assert (s.dpi, s.border_px, s.vmin, s.vmax) == (100, 15, -20.0, 75.0)
    assert (s.clutter_filter, s.clutter_min_dbz, s.clutter_min_rhohv) == (True, 15.0, 0.85)
    assert (s.despeckle_size, s.cities_max_scalerank) == (10, 8)
    for flag in (
        "show_lakes", "show_borders", "show_cities", "show_counties", "show_roads",
        "show_peaks", "show_colorbar", "show_scale_bar", "show_north_arrow",
        "show_footer", "show_radar_marker", "deconflict_labels",
    ):
        assert getattr(s, flag) is True, flag


def test_style_reads_the_environment(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("RENDER_SHOW_ROADS", "false")
    monkeypatch.setenv("RENDER_CLUTTER_MIN_DBZ", "22.5")
    monkeypatch.setenv("RENDER_DPI", "150")
    s = RenderStyle.from_env()
    assert s.show_roads is False
    assert s.clutter_min_dbz == 22.5
    assert s.dpi == 150


def test_the_nwsref_colormap_name_is_the_unprefixed_one() -> None:
    """Py-ART 2.x dropped the pyart_ prefix; the prefixed name raises."""
    import pyart  # noqa: F401 - importing registers the colormaps

    assert "NWSRef" in plt.colormaps()
    assert "pyart_NWSRef" not in plt.colormaps()


def test_no_source_file_still_references_a_prefixed_colormap() -> None:
    import pathlib

    root = pathlib.Path(furniture.__file__).parent
    for path in root.glob("*.py"):
        assert "pyart_NWSRef" not in path.read_text(encoding="utf-8"), path


def test_views_resolve_by_three_char_code_any_case() -> None:
    for value in ("ATX", "atx", "KATX", "katx"):
        preset = views.resolve(value, "metro")
        assert preset is not None, value
        assert -180.0 <= preset.center_lon <= 180.0
        assert -90.0 <= preset.center_lat <= 90.0
        assert preset.range_km > 0


def test_views_resolve_returns_none_for_unknown_combinations() -> None:
    assert views.resolve("ATX", None) is None
    assert views.resolve("ATX", "nope") is None
    assert views.resolve("TLX", "metro") is None  # no preset for TLX


def test_peaks_are_keyed_on_icao_not_the_three_char_code() -> None:
    keys = list(basemap._PEAKS_BY_STATION)
    assert keys, "the peak table should not be empty"
    assert all(len(k) == 4 for k in keys), keys


def test_add_north_arrow_works_on_a_plain_axes() -> None:
    """add_north_arrow draws in axes coordinates only."""
    fig, ax = plt.subplots()
    try:
        furniture.add_north_arrow(ax)
    finally:
        plt.close(fig)


def test_add_scale_bar_needs_a_projected_axes() -> None:
    """add_scale_bar calls ax.get_extent(crs=...), which is cartopy GeoAxes
    API -- a bare matplotlib Axes raises AttributeError. Build the real thing
    rather than concluding the helper is broken."""
    import cartopy.crs as ccrs

    fig = plt.figure()
    try:
        ax = fig.add_subplot(1, 1, 1, projection=ccrs.PlateCarree())
        ax.set_extent([-123.5, -121.5, 47.5, 49.0], crs=ccrs.PlateCarree())
        furniture.add_scale_bar(ax, length_km=20.0)
    finally:
        plt.close(fig)
```

- [ ] **Step 7: Warm the cartopy cache, then run**

Run:
```bash
cd service && uv run python scripts/cartopy_cache.py local
```
Expected: downloads Natural Earth layers, exits 0. Takes a minute or two cold and is required before any basemap work.

Run: `cd service && uv run pytest tests/test_renderer_support.py -v`
Expected: PASS — 10 passed.

`test_peaks_are_keyed_on_icao_not_the_three_char_code` reads a private name deliberately: the ICAO-vs-code distinction is invisible at the public boundary and silently yields no peaks when it is wrong, so it is asserted directly.

- [ ] **Step 8: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

Expect ruff and mypy to flag issues in the copied files — fix them in place without restructuring. Likely: unused imports after the rewrite, and `# type: ignore[import-untyped]` on `cartopy`/`shapely` imports that may now be *unused* ignores under `--strict` (shapely 2.x ships `py.typed`), which `warn_unused_ignores` reports. Remove an ignore that mypy says is unused rather than adding more.

- [ ] **Step 9: Commit**

```bash
git add service/src/radar_service/renderers/basemap.py \
        service/src/radar_service/renderers/furniture.py \
        service/src/radar_service/renderers/views.py \
        service/src/radar_service/renderers/style.py \
        service/scripts/cartopy_cache.py \
        service/tests/test_renderer_support.py
git commit -m "feat(task-8): port basemap, furniture, style, and view presets from dras"
```

---

### Task 9: The PNG renderer

Ported from DRAS's `render.py`. Four things change: the options split, the colormap name, `station_id` becoming `site`, and the sweep-selection assumption disappearing (Task 6 already reduced the scan to one sweep).

**Do not port DRAS's `test_render.py`.** Eight of its eleven tests construct `RenderOptions(show_footer=...)`, `RenderOptions(clutter_filter=...)`, or assert styling fields on `RenderOptions`, all of which moved to `RenderStyle`; two call `_render_figure` with the old signature; and its fixture uses `decode_level2_archive`, which no longer exists. Step 4 writes equivalent coverage against the new interfaces.

**Files:**
- Create: `service/src/radar_service/renderers/png.py` (from `dras_renderer/render.py`)
- Modify: `service/src/radar_service/renderers/__init__.py` (add the `png` branch; Task 7 deferred it)
- Test: `service/tests/test_png.py`

**Registering the renderer:** Task 7's `get_renderer` handles only `geojson`, and
`test_get_renderer_builds_only_what_exists` asserts that — so it fails as soon as
`png.py` lands, which is the signal. Add the branch:

```python
    if name == "png":
        from radar_service.renderers.png import PngRenderer

        return PngRenderer()
```

directly above the `raise`, drop the paragraph in the docstring about Task 9, and
update that test to assert both renderers build. No `type: ignore` is needed once
`png.py` exists.

**Interfaces:**
- Consumes: `model.DecodedScan`, `model.RenderOptions`, `renderers.style.RenderStyle`, `renderers.base.RenderResult`, `config.Config`, `errors.ServiceError`, and every public function from Task 8.
- Produces:
  - `renderers.png.render_base_reflectivity(scan, opts, style, *, data_age_seconds=None) -> bytes`
  - `renderers.png.PngRenderer(style: RenderStyle | None = None)` satisfying `Renderer`, with `name = "png"`, `media_type = "image/png"`, `accepts_view_options = True`.

- [ ] **Step 1: Copy `render.py` and rewrite its imports**

```bash
D=/Users/acaudill/Projects/github/dras/renderer
cp "$D/src/dras_renderer/render.py" service/src/radar_service/renderers/png.py
cd service && uv run python - <<'PY'
import pathlib
MAP = [
    # MUST be first. render.py:24 is `from dras_renderer import basemap,
    # furniture` -- a PACKAGE-level import. The catch-all at the bottom turns
    # it into `from radar_service import basemap, furniture`, but both modules
    # live in radar_service.renderers. The broken line contains neither "dras"
    # nor "pyart_", so the grep below certifies it clean while the import
    # raises at collection time.
    ("from dras_renderer import basemap, furniture",
     "from radar_service.renderers import basemap, furniture"),
    ("dras_renderer.station_views", "radar_service.renderers.views"),
    ("dras_renderer.render",        "radar_service.renderers.png"),
    ("dras_renderer.basemap",       "radar_service.renderers.basemap"),
    ("dras_renderer.furniture",     "radar_service.renderers.furniture"),
    ("dras_renderer.decode",        "radar_service.model"),
    ("dras_renderer.version",       "radar_service.version"),
    ("dras_renderer",               "radar_service"),
]
p = pathlib.Path("src/radar_service/renderers/png.py"); s = p.read_text(encoding="utf-8")
for old, new in MAP:
    s = s.replace(old, new)
s = s.replace('"pyart_NWSRef"', '"NWSRef"').replace("'pyart_NWSRef'", "'NWSRef'")
p.write_text(s, encoding="utf-8"); print("rewrote png.py")
PY
grep -n 'pyart_\|dras' src/radar_service/renderers/png.py || echo "no stale strings"
uv run python -c "import radar_service.renderers.png" 2>&1 | tail -3 || true
```
Expected: `no stale strings`, and the import check raises **only** a `ModuleNotFoundError`/`ImportError` for something Step 2 has not created yet — never `cannot import name 'basemap' from 'radar_service'`. That specific error means the package-level mapping above did not apply, and the grep cannot detect it.

- [ ] **Step 2: Apply the five substantive edits**

**(a) Delete the local `RenderOptions` dataclass** (`render.py:59-129`). Replace the imports at the top with:

```python
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, RenderOptions
from radar_service.renderers.base import RenderResult
from radar_service.renderers.style import RenderStyle
```

Also delete the module-level `DEFAULT_WIDTH`, `DEFAULT_HEIGHT`, `DEFAULT_RANGE_KM`, `DEFAULT_RANGE_MIN_KM`, `DEFAULT_RANGE_MAX_KM` constants — they live in `model.py` now — and import them from there if any code in this file still reads them.

**(b) Thread `style` through.** Change these signatures:
- `render_base_reflectivity(scan, opts, style, *, data_age_seconds=None) -> bytes`
- `_render_figure(scan, opts, style, data_age_seconds)`
- `_build_clutter_filter(radar, style)`

Then change every reference that reads a styling field from `opts.<field>` to `style.<field>`. The styling fields are exactly the 21 on `RenderStyle`. The five that stay on `opts` are `width`, `height`, `range_km`, `center_lat`, `center_lon`.

**Two call sites pass `opts` as a bare argument**, so they are not `opts.<field>` references and a `grep -n 'opts\.'` will not find them. Both must become `style`:

- `render.py:292` — `gatefilter = _build_clutter_filter(radar, opts) if opts.clutter_filter else None` → `_build_clutter_filter(radar, style) if style.clutter_filter else None`
- `render.py:335` — `furniture.add_colorbar(ax, opts)` → `furniture.add_colorbar(ax, style)`

The second is easy to miss because Task 8 Step 5(a) changes `add_colorbar`'s parameter *type* but keeps its *name* as `opts`, so nothing at the call site looks wrong. `RenderOptions` has no `vmin`/`vmax`/`clutter_min_dbz`, so leaving either one produces an `AttributeError` on the default render path.

Verify with `grep -n 'opts' service/src/radar_service/renderers/png.py` — note **no trailing dot**. Every remaining hit must be one of the five per-request fields or the `opts:` parameter declarations themselves.

**(c) Replace `scan.station_id` — `grep` finds three in `png.py`, plus the `add_footer` call (which passes `scan`, not `station_id`).** `DecodedScan` has `site: Site`, not `station_id`. Grep for it and fix each:

```bash
grep -n 'station_id' service/src/radar_service/renderers/png.py
```

- the `ax.set_title(...)` call → `scan.site.code`
- the `basemap.add_peaks(...)` call → `scan.site.icao` (the peak table is ICAO-keyed; see Task 8 Step 5c)
- the `furniture.add_radar_marker(...)` call → `scan.site.code`
- the `furniture.add_footer(...)` call → keep passing `scan` itself; add
  `service_version=VERSION`. Task 8 Step 5(b) says explicitly **do not add an
  `icao` parameter**, and the signature it built is
  `add_footer(footer_ax, scan, data_age_seconds, service_version)` — the
  function reads `scan.site.code` itself. Passing `site_code=`/`icao=` here
  is a `TypeError`.

**With `show_footer=True` by default, getting any of these wrong breaks the
*default* render path — an `AttributeError` for the first three, a `TypeError`
for `add_footer`.**

**(d) Remove the sweep-ordering assumption** at `render.py:295`. Delete the comment "Py-ART sorts sweeps by ascending elevation, so index 0 is the lowest tilt" and replace it with:

```python
# The scan carries exactly one sweep: the source selected it explicitly
# (sources/level2.py::select_sweep). Index 0 is correct BY CONSTRUCTION.
# Do NOT reintroduce the assumption that Py-ART orders sweeps by
# elevation -- it returns VCP order.
```

Any `sweep=0` / `[0]` indexing stays; it is now correct for the stated reason.

**(e) Delete `matplotlib.use("Agg")`.** Step 1 copies `render.py` verbatim, so
the call comes across with it. It does not belong here: `radar_service/__init__.py`
is the one place the process sets its backend, and a parent package is imported
before any submodule, so it has already run by the time this module loads. This
line has tried to reappear in five separate modules across this plan; every copy
is a contract duplicated across siblings.

**(f) Close the figure if `_render_figure` raises.** DRAS creates the figure
inside `_render_figure` (`fig = plt.figure(...)`, around line 84) and closes it
only in `render_base_reflectivity`'s `finally` — which is entered *after*
`_render_figure` has already returned. Everything between the `plt.figure(...)`
call and `return fig, ax` can raise: `plot_ppi_map`, `add_counties`, `add_roads`,
`add_cities`, `add_footer`, the cartopy feature adds. Each such failure strands a
figure in pyplot's global manager for the life of the process, and
`PngRenderer.render` turns the exception into a clean `internal` 500, so the leak
is completely silent. A site whose peak table, shapefile or scan data reliably
trips one of those paths degrades the service over hours.

Wrap the body from the `fig = plt.figure(...)` assignment through `return fig, ax`:

```python
    fig = plt.figure(
        figsize=(opts.width / style.dpi, opts.height / style.dpi),
        dpi=style.dpi,
    )
    try:
        ...  # everything through the existing `return fig, ax`
    except BaseException:
        # The caller closes the figure it RECEIVES; a figure that never gets
        # returned has no owner, and pyplot's global manager keeps it alive.
        plt.close(fig)
        raise
```

Leave `render_base_reflectivity` untouched — it already closes correctly in its
own `finally`. This matches what the GeoJSON renderer does for its figure, which
is the only other place in the service that creates one.

**(g) Call `_data_bbox` inside the guarded region.** In `PngRenderer.render`,
`RenderResult(payload=png, bbox=_data_bbox(scan))` sits after the `except`
block, so an exception from `_data_bbox` escapes uncoded rather than as
`internal`. Move the call above the `try`'s closing, or compute it inside:

```python
        try:
            png = render_base_reflectivity(scan, opts, self._style, data_age_seconds=age)
            bbox = _data_bbox(scan)
        except ServiceError:
            raise
        except Exception as exc:
            raise ServiceError("internal", "render failed") from exc
        return RenderResult(payload=png, bbox=bbox)
```

**(h) Fix the module docstring.** Line 1 still reads "Render a decoded Level II
volume to a PPI PNG." This module now serves both sources — it is the file whose
whole point is the 2x2 matrix. Change "Level II volume" to "scan". This is
outside the port's fidelity window and is listed here so it is a mandated edit
rather than drift someone notices later.

**(i) No change is needed for RhoHV.** DRAS already guards it correctly at `render.py:366` (`if "cross_correlation_ratio" in radar.fields:`) and there is exactly one read. Verify with `grep -n 'cross_correlation_ratio' service/src/radar_service/renderers/png.py` — expect one guarded occurrence. Level III scans carry reflectivity only, and the guard is what lets them render; leave it alone.

- [ ] **Step 3: Append the `Renderer` wrapper to `png.py`**

```python
class PngRenderer:
    """Cartopy-rendered PPI as a PNG."""

    name = "png"
    media_type = "image/png"
    accepts_view_options = True

    def __init__(self, style: RenderStyle | None = None) -> None:
        self._style = style if style is not None else RenderStyle.from_env()

    def render(
        self, scan: DecodedScan, opts: RenderOptions, config: Config
    ) -> RenderResult:
        age = max(
            0.0, (datetime.now(UTC) - scan.uploaded_at).total_seconds()
        )
        try:
            png = render_base_reflectivity(
                scan, opts, self._style, data_age_seconds=age
            )
        except ServiceError:
            raise
        except Exception as exc:
            raise ServiceError("internal", "render failed") from exc
        return RenderResult(payload=png, bbox=_data_bbox(scan))


def _data_bbox(scan: DecodedScan) -> list[float] | None:
    """The finite-gate lon/lat extent.

    The PNG path has no contour step to produce a bbox, but the metadata
    envelope carries one for both formats and it must mean the same thing:
    the extent of the DATA, not of the rendered view. A center/range override
    changes framing and must not change bbox.
    """
    lon = np.asarray(scan.radar.gate_longitude["data"]).ravel()
    lat = np.asarray(scan.radar.gate_latitude["data"]).ravel()
    values = np.asarray(
        np.ma.filled(  # type: ignore[no-untyped-call]
            scan.radar.fields[scan.field_name]["data"], np.nan
        )
    ).ravel()
    finite = np.isfinite(values) & np.isfinite(lon) & np.isfinite(lat)
    if not finite.any():
        return None
    # extent_of, not a second copy of the arithmetic: the GeoJSON renderer
    # calls the same helper, and two copies would let RenderResult.bbox quietly
    # mean different things depending on the requested format.
    return extent_of(lon[finite], lat[finite])
```

Add `from datetime import UTC, datetime` and `import numpy as np` at the top if they are not already there, and import `extent_of` alongside `RenderResult` from `radar_service.renderers.base`.

Passing `data_age_seconds` is deliberate: DRAS's footer prints the age, and omitting it silently changes the rendered output to "age unknown".

- [ ] **Step 4: Write the tests**

Create `service/tests/test_png.py`:

```python
import gzip
import io
from datetime import UTC, datetime
from pathlib import Path

import pytest
from PIL import Image

from radar_service.config import Config
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.renderers.png import PngRenderer, render_base_reflectivity
from radar_service.renderers.style import RenderStyle
from radar_service.sites import resolve

FIXTURES = Path(__file__).parent / "fixtures"
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)
PNG_MAGIC = b"\x89PNG\r\n\x1a\n"


def _ref(source: str, site: str, product: str) -> ScanRef:
    resolved = resolve(site)
    assert resolved is not None
    return ScanRef(
        source=source, site=resolved, product=product, requested_product=product,
        identity="x", scan_time=WHEN, uploaded_at=WHEN, complete=True, locator=("k",),
    )


@pytest.fixture
def l2_scan() -> DecodedScan:
    from radar_service.sources.level2 import Level2Source

    raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    return Level2Source(bucket="b", region="us-east-1", client=object()).decode(
        raw, _ref("l2", "ATX", "base_reflectivity")
    )


@pytest.fixture
def l3_scan() -> DecodedScan:
    from radar_service.sources.level3 import Level3Source

    raw = (FIXTURES / "TLX_N0B.nids").read_bytes()
    return Level3Source(bucket="b", region="us-east-1", client=object()).decode(
        raw, _ref("l3", "TLX", "N0B")
    )


def test_renders_png_from_level2(l2_scan: DecodedScan) -> None:
    assert PngRenderer().render(l2_scan, RenderOptions(), Config()).payload[:8] == PNG_MAGIC


def test_renders_png_from_level3(l3_scan: DecodedScan) -> None:
    """The new matrix cell: a Level III product rendered as a PNG."""
    assert PngRenderer().render(l3_scan, RenderOptions(), Config()).payload[:8] == PNG_MAGIC


def test_level3_render_survives_a_missing_rhohv_field(l3_scan: DecodedScan) -> None:
    assert "cross_correlation_ratio" not in l3_scan.radar.fields
    assert len(PngRenderer().render(l3_scan, RenderOptions(), Config()).payload) > 1000


def test_dimensions_match_the_requested_width(l2_scan: DecodedScan) -> None:
    result = PngRenderer().render(l2_scan, RenderOptions(width=600, height=650), Config())
    assert Image.open(io.BytesIO(result.payload)).width == 600


def test_footer_adds_height_and_disabling_it_does_not(l2_scan: DecodedScan) -> None:
    """Ported from DRAS's dimensions tests, against the new options split."""
    opts = RenderOptions(width=600, height=650)
    with_footer = Image.open(
        io.BytesIO(render_base_reflectivity(l2_scan, opts, RenderStyle(show_footer=True)))
    )
    without = Image.open(
        io.BytesIO(render_base_reflectivity(l2_scan, opts, RenderStyle(show_footer=False)))
    )
    assert without.height == 650
    assert with_footer.height > without.height


def test_clutter_filter_changes_the_output(l2_scan: DecodedScan) -> None:
    opts = RenderOptions(width=500, height=500)
    on = render_base_reflectivity(l2_scan, opts, RenderStyle(clutter_filter=True))
    off = render_base_reflectivity(l2_scan, opts, RenderStyle(clutter_filter=False))
    assert on != off


def test_peaks_are_keyed_on_the_icao_not_the_code(l2_scan: DecodedScan) -> None:
    """The one wrong-picture vector with no alarm attached to it.

    add_peaks looks up a 4-char-ICAO-keyed table. Passing scan.site.code
    instead makes every lookup miss, peaks silently vanish from the image, and
    every other assertion in this file still passes -- magic bytes, byte size,
    width, and on-vs-off all survive it. Pin that the two identifiers really
    are different for this fixture, so the call site's choice is visible.
    """
    from radar_service.renderers import basemap

    assert l2_scan.site.code == "ATX"
    assert l2_scan.site.icao == "KATX"
    assert "KATX" in basemap._PEAKS_BY_STATION
    assert "ATX" not in basemap._PEAKS_BY_STATION


def test_bbox_describes_the_data_not_the_view(l2_scan: DecodedScan) -> None:
    wide = PngRenderer().render(l2_scan, RenderOptions(range_km=400.0), Config())
    narrow = PngRenderer().render(l2_scan, RenderOptions(range_km=50.0), Config())
    # Also vary the CENTER, not just the range: a _data_bbox that leaked
    # opts.center_lat/center_lon would pass a range-only test.
    moved = PngRenderer().render(
        l2_scan, RenderOptions(center_lat=45.0, center_lon=-120.0), Config()
    )
    assert wide.bbox == narrow.bbox == moved.bbox
    assert wide.bbox is not None and len(wide.bbox) == 4


def test_no_reference_to_station_id_survives_the_port() -> None:
    """DecodedScan has `site`, not `station_id`; a stale reference raises only
    at render time, and only when show_footer is on."""
    import pathlib

    import radar_service.renderers.png as png_module

    assert "station_id" not in pathlib.Path(png_module.__file__).read_text(encoding="utf-8")
```

- [ ] **Step 5: Run the PNG tests**

Run: `cd service && uv run pytest tests/test_png.py -v`
Expected: PASS — 8 passed.

Renders take roughly 10–16 seconds each on a laptop, so this module alone runs for a couple of minutes. That is expected, not a hang.

If `test_renders_png_from_level3` fails, read the traceback rather than guessing: `instrument_parameters=None` and an all-zero `time['data']` were *measured not to break* `plot_ppi_map(embellish=False)`, so they are unlikely causes. A `ValueError` naming a colormap means Step 1's rename missed an occurrence.

- [ ] **Step 6: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 7: Commit**

```bash
git add service/src/radar_service/renderers/png.py \
        service/src/radar_service/renderers/__init__.py \
        service/tests/test_png.py \
        service/tests/test_geojson.py
git commit -m "feat(task-9): PNG renderer across both sources"
```

---


### Task 10: The byte-budgeted cache

Two bounds, not one. A per-payload cap rejects an oversized render outright and never caches it; a total byte budget drives eviction. A 12–20 MB GeoJSON body and a small PNG cannot share an entry-count bound sensibly.

**Files:**
- Create: `service/src/radar_service/cache.py`
- Test: `service/tests/test_cache.py`

**Interfaces:**
- Consumes: `model.Metadata`.
- Produces: `cache.PayloadCache(max_bytes: int, max_entries: int)` with `get(key) -> tuple[bytes, Metadata] | None`, `set(key, payload, metadata) -> None`, `current_bytes` and `entry_count` properties, and `clear()`.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_cache.py`:

```python
import sys
import threading
from datetime import UTC, datetime

import pytest

from radar_service.cache import PayloadCache
from radar_service.model import Metadata

WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


def _meta(site: str = "TLX") -> Metadata:
    return Metadata(
        site=site, icao="K" + site, source="l2", product="base_reflectivity",
        requested_product="base_reflectivity", fmt="png", scan_time=WHEN,
        elevation_deg=0.48, vcp=35, bbox=None, data_age_seconds=1.0,
        complete=True, service_version="test",
    )


def test_miss_returns_none() -> None:
    assert PayloadCache(max_bytes=1000, max_entries=10).get("nope") is None


def test_round_trip() -> None:
    cache = PayloadCache(max_bytes=1000, max_entries=10)
    cache.set("k", b"12345", _meta())
    got = cache.get("k")
    assert got is not None
    payload, meta = got
    assert payload == b"12345"
    assert meta.site == "TLX"


def test_evicts_on_the_byte_budget_not_the_entry_count() -> None:
    cache = PayloadCache(max_bytes=100, max_entries=1000)
    cache.set("a", b"x" * 60, _meta("ATX"))
    cache.set("b", b"y" * 60, _meta("BOX"))
    assert cache.get("a") is None, "oldest entry should be evicted by bytes"
    assert cache.get("b") is not None
    assert cache.current_bytes <= 100


def test_evicts_on_the_entry_cap_too() -> None:
    cache = PayloadCache(max_bytes=10_000, max_entries=2)
    cache.set("a", b"1", _meta())
    cache.set("b", b"2", _meta())
    cache.set("c", b"3", _meta())
    assert cache.entry_count == 2
    assert cache.get("a") is None


def test_lru_order_a_read_protects_an_entry() -> None:
    cache = PayloadCache(max_bytes=10_000, max_entries=2)
    cache.set("a", b"1", _meta())
    cache.set("b", b"2", _meta())
    assert cache.get("a") is not None  # promotes "a"
    cache.set("c", b"3", _meta())
    assert cache.get("a") is not None
    assert cache.get("b") is None


def test_a_payload_larger_than_the_whole_budget_is_not_cached() -> None:
    cache = PayloadCache(max_bytes=10, max_entries=10)
    cache.set("big", b"x" * 100, _meta())
    assert cache.get("big") is None
    assert cache.current_bytes == 0


def test_overwriting_a_key_accounts_bytes_correctly() -> None:
    cache = PayloadCache(max_bytes=1000, max_entries=10)
    cache.set("k", b"x" * 100, _meta())
    cache.set("k", b"y" * 10, _meta())
    assert cache.current_bytes == 10
    assert cache.entry_count == 1


def test_clear_empties_everything() -> None:
    cache = PayloadCache(max_bytes=1000, max_entries=10)
    cache.set("k", b"x", _meta())
    cache.clear()
    assert cache.entry_count == 0
    assert cache.current_bytes == 0


def test_concurrent_writers_leave_consistent_accounting() -> None:
    """Detects an unlocked cache. The obvious version of this test does not.

    Three things are load-bearing, and removing any one of them takes
    detection to zero:

    1. A TINY budget over a SHARED keyspace. The multi-step critical sections
       are eviction, resizing overwrite and rejection -- not the insert. With
       a budget nothing ever reaches, threads only ever run the one-step path
       and an unlocked cache passes.
    2. Sub-microsecond switch interval, so the interpreter actually preempts
       inside those sections rather than between them.
    3. Comparing current_bytes against the REAL sum of stored sizes.
       ``current_bytes == entry_count * size`` is self-consistent and stays
       true while both numbers drift together.

    Measured against a copy of this cache with the lock removed: the naive
    form detects drift in 0 of 20 runs, this form in 20 of 20.
    """
    cache = PayloadCache(max_bytes=500, max_entries=20)
    payloads = [b"x" * 10, b"y" * 25, b"z" * 40]

    def worker(n: int) -> None:
        for i in range(300):
            key = f"k{(n * 300 + i) % 40}"
            cache.set(key, payloads[i % 3], _meta())
            cache.get(f"k{i % 40}")

    previous = sys.getswitchinterval()
    sys.setswitchinterval(1e-6)
    try:
        threads = [threading.Thread(target=worker, args=(n,)) for n in range(8)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
    finally:
        sys.setswitchinterval(previous)

    stored = sum(entry.size for entry in cache._entries.values())
    assert cache.current_bytes == stored
    assert cache.entry_count == len(cache._entries)
    assert cache.current_bytes <= 500
    assert cache.entry_count <= 20


def test_invalid_bounds_are_rejected() -> None:
    with pytest.raises(ValueError, match="max_bytes"):
        PayloadCache(max_bytes=0, max_entries=10)
    with pytest.raises(ValueError, match="max_entries"):
        PayloadCache(max_bytes=1000, max_entries=0)
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_cache.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.cache'`.

- [ ] **Step 3: Implement `cache.py`**

```python
"""Byte-budgeted LRU for rendered payloads and their metadata.

Bounding by entry count alone does not work for a cache that holds both small
PNGs and multi-megabyte GeoJSON bodies, so eviction is driven by total bytes
with an entry cap as a secondary bound. Payload and metadata are stored
together so a cache hit can return the same envelope as a fresh render.

This owns its own lock. That is what replaces the global render lock the
original service used purely because its cache was not thread-safe -- renders
themselves run concurrently, bounded by the queue instead.
"""

from __future__ import annotations

import threading
from collections import OrderedDict
from dataclasses import dataclass

from radar_service.model import Metadata


@dataclass
class _Entry:
    payload: bytes
    metadata: Metadata
    size: int


class PayloadCache:
    """Thread-safe LRU bounded by total bytes and by entry count."""

    def __init__(self, *, max_bytes: int, max_entries: int) -> None:
        if max_bytes < 1:
            raise ValueError("max_bytes must be >= 1")
        if max_entries < 1:
            raise ValueError("max_entries must be >= 1")
        self._max_bytes = max_bytes
        self._max_entries = max_entries
        self._entries: OrderedDict[str, _Entry] = OrderedDict()
        self._bytes = 0
        self._lock = threading.Lock()

    @property
    def current_bytes(self) -> int:
        with self._lock:
            return self._bytes

    @property
    def entry_count(self) -> int:
        with self._lock:
            return len(self._entries)

    def get(self, key: str) -> tuple[bytes, Metadata] | None:
        with self._lock:
            entry = self._entries.get(key)
            if entry is None:
                return None
            self._entries.move_to_end(key)
            return entry.payload, entry.metadata

    def set(self, key: str, payload: bytes, metadata: Metadata) -> None:
        size = len(payload)
        with self._lock:
            # A payload that cannot fit even in an empty cache is not cached;
            # caching it would evict everything and still not fit. Rejection
            # is a NO-OP, not an eviction: dropping the key here would throw
            # away a previously cached, still-valid entry for that same key
            # just because a replacement arrived too large.
            if size > self._max_bytes:
                return

            self._drop(key)
            self._entries[key] = _Entry(payload=payload, metadata=metadata, size=size)
            self._bytes += size

            while self._bytes > self._max_bytes or len(self._entries) > self._max_entries:
                oldest_key, oldest = self._entries.popitem(last=False)
                self._bytes -= oldest.size
                if oldest_key == key:  # pragma: no cover - defensive
                    break

    def clear(self) -> None:
        with self._lock:
            self._entries.clear()
            self._bytes = 0

    def _drop(self, key: str) -> None:
        """Remove key if present. Caller must hold the lock."""
        existing = self._entries.pop(key, None)
        if existing is not None:
            self._bytes -= existing.size
```

- [ ] **Step 4: Run it to verify it passes**

Run: `cd service && uv run pytest tests/test_cache.py -v`
Expected: PASS — 9 passed.

- [ ] **Step 5: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/cache.py service/tests/test_cache.py
git commit -m "feat(task-10): byte-budgeted payload cache"
```

---

### Task 11: The bounded render queue

Renders are seconds-scale and memory-heavy, so concurrency must be bounded and the bound must degrade into an explicit `503 queue_full` rather than an OOM kill. The queue also maintains monotonic saturation marks, which M2's readiness check reads; M1 only needs them to exist and be correct.

**Files:**
- Create: `service/src/radar_service/renderqueue.py`
- Test: `service/tests/test_renderqueue.py`

**Interfaces:**
- Consumes: `errors.ServiceError`.
- Produces: `renderqueue.RenderQueue(workers: int, depth: int, timeout: float)` with `submit(fn: Callable[[], T]) -> T` (raises `ServiceError("queue_full")`), `saturated_since: float | None`, `unsaturated_since: float | None`, `depth`, `capacity`, `busy`, and `shutdown()`. Usable as a context manager.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_renderqueue.py`:

```python
import threading
import time
from collections.abc import Callable

import pytest

from radar_service.errors import ServiceError
from radar_service.renderqueue import RenderQueue


def _until(predicate: Callable[[], bool], *, timeout: float = 5.0) -> None:
    """Wait for an observable state instead of sleeping a guessed interval.

    A fixed sleep is a bet that the threads got there in time. Under load
    the bet loses and the test fails for a reason that has nothing to do
    with the code; when the sleep is generous it is dead wall-clock in
    every run. Polling the thing the test is actually waiting for is both
    faster and deterministic.
    """
    deadline = time.monotonic() + timeout
    while not predicate():
        if time.monotonic() >= deadline:
            raise AssertionError("timed out waiting for the queue to reach the expected state")
        time.sleep(0.005)


def test_runs_work_and_returns_the_result() -> None:
    with RenderQueue(workers=2, depth=4, timeout=5.0) as q:
        assert q.submit(lambda: 21 * 2) == 42


def test_propagates_the_callables_exception() -> None:
    """Also pins that a raising callable gives its capacity slot back.

    A render that throws is routine, not an edge case -- decode_failed is
    one of the six codes -- so this is the leak path most likely to
    regress. A throwaway queue and a single raise cannot see it: the
    permit is only observably lost on the NEXT submission. Submitting
    capacity-plus-one failing callables in sequence forces every one of
    them to reach a worker, and a leak turns the first repeat into a
    ServiceError('queue_full') instead of the RuntimeError.
    """
    def boom() -> None:
        raise RuntimeError("nope")

    with RenderQueue(workers=1, depth=2, timeout=5.0) as q:
        for _ in range(q.capacity + 1):
            with pytest.raises(RuntimeError, match="nope"):
                q.submit(boom)
            assert q.depth == 0


def test_concurrency_never_exceeds_the_worker_count() -> None:
    peak = 0
    live = 0
    lock = threading.Lock()
    release = threading.Event()

    def work() -> None:
        nonlocal peak, live
        with lock:
            live += 1
            peak = max(peak, live)
        release.wait(timeout=5.0)
        with lock:
            live -= 1

    with RenderQueue(workers=2, depth=8, timeout=5.0) as q:
        threads = [threading.Thread(target=lambda: q.submit(work)) for _ in range(6)]
        for t in threads:
            t.start()
        _until(lambda: q.depth == 6)
        assert peak <= 2
        release.set()
        for t in threads:
            t.join(timeout=5.0)


def test_a_full_queue_rejects_immediately_without_waiting() -> None:
    release = threading.Event()
    started = threading.Event()

    def blocker() -> None:
        started.set()
        release.wait(timeout=10.0)

    # capacity = workers + depth = 2. A long timeout proves the rejection
    # does NOT wait on it.
    with RenderQueue(workers=1, depth=1, timeout=30.0) as q:
        threading.Thread(target=lambda: q.submit(blocker), daemon=True).start()
        started.wait(timeout=5.0)
        threading.Thread(target=lambda: q.submit(blocker), daemon=True).start()
        _until(lambda: q.depth == q.capacity)

        began = time.monotonic()
        with pytest.raises(ServiceError) as exc:
            q.submit(lambda: None)
        elapsed = time.monotonic() - began

        assert exc.value.code == "queue_full"
        assert elapsed < 0.5, f"must reject immediately, took {elapsed:.2f}s"
        release.set()


def test_admitted_but_no_worker_times_out_as_queue_full() -> None:
    release = threading.Event()
    started = threading.Event()

    def blocker() -> None:
        started.set()
        release.wait(timeout=10.0)

    # depth=4 leaves admission slots free, so this exercises the WORKER wait,
    # which is the path the admission semaphore alone would never reach.
    with RenderQueue(workers=1, depth=4, timeout=0.3) as q:
        threading.Thread(target=lambda: q.submit(blocker), daemon=True).start()
        started.wait(timeout=5.0)

        began = time.monotonic()
        with pytest.raises(ServiceError) as exc:
            q.submit(lambda: None)
        elapsed = time.monotonic() - began

        assert exc.value.code == "queue_full"
        assert 0.2 < elapsed < 2.0, f"should time out near 0.3s, took {elapsed:.2f}s"
        release.set()


def test_saturation_marks_start_unsaturated() -> None:
    with RenderQueue(workers=2, depth=4, timeout=1.0) as q:
        assert q.saturated_since is None
        assert q.unsaturated_since is not None


def test_saturation_marks_flip_when_capacity_fills_and_drains() -> None:
    release = threading.Event()

    def blocker() -> None:
        release.wait(timeout=5.0)

    with RenderQueue(workers=1, depth=1, timeout=5.0) as q:
        for _ in range(2):
            threading.Thread(target=lambda: q.submit(blocker), daemon=True).start()
        _until(lambda: q.depth == q.capacity)
        assert q.saturated_since is not None
        assert q.unsaturated_since is None

        release.set()
        _until(lambda: q.depth == 0)
        assert q.saturated_since is None
        assert q.unsaturated_since is not None


def test_the_timeout_path_returns_its_capacity_slot() -> None:
    """A leaked slot on the timeout branch is silent and permanent.

    submit() takes a semaphore permit at admission and must return it on
    EVERY exit -- success, callable exception, and the worker-wait timeout.
    A leak on the timeout branch is the worst of the three: the queue keeps
    reporting saturated forever while nothing is running, and no error
    anywhere says so.

    The two rejection paths carry different details, and that is what makes
    the leak observable. Rejected at admission says "saturated"; admitted
    then timed out says "worker". Repeat the timeout rejection three times:
    if the first iteration leaks its permit, the second flips from the
    worker message to the saturation message and this fails.

    Measured against a build that releases the permit only on the success
    path: without this test the suite passes 8/8; with it, it fails.
    """
    occupied = threading.Event()
    release = threading.Event()

    def blocked() -> None:
        occupied.set()
        release.wait(timeout=5.0)

    with RenderQueue(workers=1, depth=1, timeout=0.05) as queue:
        blocker = threading.Thread(target=lambda: queue.submit(blocked))
        blocker.start()
        try:
            assert occupied.wait(timeout=5.0), "worker never picked up the blocker"
            for attempt in range(3):
                with pytest.raises(ServiceError) as caught:
                    queue.submit(lambda: None)
                assert caught.value.code == "queue_full"
                assert "worker" in caught.value.detail, (
                    f"attempt {attempt} was rejected at admission "
                    f"({caught.value.detail!r}) -- a previous timeout leaked its slot"
                )
        finally:
            release.set()
            blocker.join(timeout=5.0)

    assert queue.depth == 0
    assert queue.busy == 0


def test_submitting_after_shutdown_raises() -> None:
    """Task 13's route catches this generically and returns a clean 500.

    A raw RuntimeError rather than a ServiceError is the contract -- the
    callable's own exceptions already propagate unwrapped -- but nothing
    asserted it, and the HTTP layer is written against it.
    """
    queue = RenderQueue(workers=1, depth=1, timeout=1.0)
    queue.shutdown()
    with pytest.raises(RuntimeError):
        queue.submit(lambda: None)


def test_shutdown_drains_work_in_flight() -> None:
    finished = threading.Event()
    release = threading.Event()

    def slow() -> None:
        release.wait(timeout=5.0)
        finished.set()

    queue = RenderQueue(workers=1, depth=1, timeout=5.0)
    worker = threading.Thread(target=lambda: queue.submit(slow))
    worker.start()
    _until(lambda: queue.busy == 1)
    release.set()
    queue.shutdown()
    worker.join(timeout=5.0)
    assert finished.is_set()
    assert queue.depth == 0
    assert queue.busy == 0


def test_rejects_invalid_construction() -> None:
    with pytest.raises(ValueError):
        RenderQueue(workers=0, depth=1, timeout=1.0)
    with pytest.raises(ValueError):
        RenderQueue(workers=1, depth=0, timeout=1.0)
    with pytest.raises(ValueError):
        RenderQueue(workers=1, depth=1, timeout=0.0)
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_renderqueue.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.renderqueue'`.

- [ ] **Step 3: Implement `renderqueue.py`**

```python
"""Bounded render execution with explicit backpressure.

A render holds a decoded volume and a matplotlib figure for seconds, so
concurrency must be bounded. Crucially this uses its OWN ThreadPoolExecutor
rather than asyncio's default one: saturating renders must not starve
unrelated work, and asyncio.to_thread would share the default pool with
everything else in the process.

When capacity is exhausted the caller gets ServiceError("queue_full")
immediately rather than waiting -- holding a caller for its full client
timeout to deliver the same answer helps nobody. The timeout applies only to
waiting for a WORKER once admitted, never to admission itself.

saturated_since / unsaturated_since are monotonic marks maintained on every
admission and completion. M2's readiness check reads them to evaluate a
continuity condition at request time; sampling them on a background timer
could not observe a window shorter than the sampling interval.
"""

from __future__ import annotations

import threading
import time
from collections.abc import Callable
from concurrent.futures import Future, ThreadPoolExecutor
from types import TracebackType
from typing import TypeVar

from radar_service.errors import ServiceError

T = TypeVar("T")


class RenderQueue:
    """A bounded worker pool with fail-fast admission."""

    def __init__(self, *, workers: int, depth: int, timeout: float) -> None:
        if workers < 1:
            raise ValueError("workers must be >= 1")
        if depth < 1:
            raise ValueError("depth must be >= 1")
        if timeout <= 0:
            raise ValueError("timeout must be > 0")

        # Only the derived capacity and the local `workers` are used below;
        # storing workers/depth as fields invites a reader to trust
        # self._depth as the depth bound, while the `depth` PROPERTY returns
        # the admitted count. Keep exactly what is read.
        self._timeout = timeout
        # Total admitted work: in-flight plus waiting.
        self._capacity = workers + depth

        self._executor = ThreadPoolExecutor(
            max_workers=workers, thread_name_prefix="radar-render"
        )
        # Bounded, not plain: a plain Semaphore silently GAINS capacity if a
        # future edit ever releases more than it acquires -- the inverse of
        # the leak this class is built around, and just as silent.
        # BoundedSemaphore raises on over-release instead.
        self._slots = threading.BoundedSemaphore(self._capacity)
        self._lock = threading.Lock()
        self._admitted = 0
        self._busy = 0
        self._saturated_since: float | None = None
        self._unsaturated_since: float | None = time.monotonic()

    @property
    def capacity(self) -> int:
        return self._capacity

    @property
    def depth(self) -> int:
        """Admitted work not yet complete."""
        with self._lock:
            return self._admitted

    @property
    def busy(self) -> int:
        with self._lock:
            return self._busy

    @property
    def saturated_since(self) -> float | None:
        """Monotonic time the queue became full, or None if it is not."""
        with self._lock:
            return self._saturated_since

    @property
    def unsaturated_since(self) -> float | None:
        """Monotonic time the queue stopped being full, or None if it is full."""
        with self._lock:
            return self._unsaturated_since

    def submit(self, fn: Callable[[], T]) -> T:
        """Run fn on a worker. Two distinct rejection paths, both immediate.

        1. The queue is FULL -> reject now, without waiting. A full queue is a
           present fact, not something to wait on.
        2. Admitted, but no worker frees within `timeout` -> reject.

        These must not be collapsed into one timed wait on admission: that
        holds every rejected caller for the full timeout before answering,
        which is the hot-potato behavior the bounded queue exists to prevent.
        """
        if not self._slots.acquire(blocking=False):
            raise ServiceError("queue_full", "render queue is saturated")

        self._on_admit()
        started = threading.Event()
        try:
            future: Future[T] = self._executor.submit(self._run, fn, started)
            if not started.wait(timeout=self._timeout):
                # Still queued behind other work. cancel() succeeds unless the
                # worker picked it up in the race window since the wait expired.
                # If it did, we fall through to future.result() and the caller
                # waits out the full render rather than getting a 503 -- the
                # work is genuinely running and genuinely holding the slot, so
                # answering 503 here would orphan a result we are still paying
                # for. A caller that loses this race by microseconds therefore
                # exceeds its own worker-wait budget.
                if future.cancel():
                    raise ServiceError(
                        "queue_full", "no render worker became available in time"
                    )
            return future.result()
        finally:
            self._on_release()
            self._slots.release()

    def _run(self, fn: Callable[[], T], started: threading.Event) -> T:
        started.set()
        with self._lock:
            self._busy += 1
        try:
            return fn()
        finally:
            with self._lock:
                self._busy -= 1

    def _on_admit(self) -> None:
        with self._lock:
            self._admitted += 1
            if self._admitted >= self._capacity and self._saturated_since is None:
                self._saturated_since = time.monotonic()
                self._unsaturated_since = None

    def _on_release(self) -> None:
        with self._lock:
            self._admitted -= 1
            if self._admitted < self._capacity and self._unsaturated_since is None:
                self._unsaturated_since = time.monotonic()
                self._saturated_since = None

    def shutdown(self) -> None:
        self._executor.shutdown(wait=True)

    def __enter__(self) -> RenderQueue:
        return self

    def __exit__(
        self,
        exc_type: type[BaseException] | None,
        exc: BaseException | None,
        tb: TracebackType | None,
    ) -> None:
        self.shutdown()
```

- [ ] **Step 4: Run it to verify it passes**

Run: `cd service && uv run pytest tests/test_renderqueue.py -v`
Expected: PASS — 8 passed.

These are timing tests, but none of them waits on a fixed interval: every barrier is `_until(...)`, a bounded poll on the observable the test is actually waiting for. If one is flaky on a loaded machine, raise `_until`'s timeout and the queue's own timeout proportionally — and never reintroduce a bare `time.sleep` as a barrier. Do **not** weaken an assertion about the concurrency bound, about `queue_full` being raised, or about *which* of the two rejection paths fired. The whole point of the pair is that a full queue rejects without waiting while an admitted request waits for a worker; a change that makes both paths look alike has broken the thing being tested.

- [ ] **Step 5: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/renderqueue.py service/tests/test_renderqueue.py
git commit -m "feat(task-11): bounded render queue with fail-fast admission"
```

---

### Task 12: Request orchestration

The pipeline: validate → discover (TTL-cached) → cache lookup → queue → download → decode → render → cache. **Discovery must precede the cache lookup**, because scan identity is part of the cache key.

**Files:**
- Create: `service/src/radar_service/service.py`
- Test: `service/tests/test_service.py`

**Interfaces:**
- Consumes: everything from Tasks 2–11.
- Produces:
  - `service.ScanRequest` — frozen dataclass: `site: str`, `source: str`, `product: str | None`, `fmt: str`, `opts: RenderOptions`.
  - `service.ScanResponse` — frozen dataclass: `payload: bytes`, `metadata: Metadata`, `media_type: str`, `cache_hit: bool`.
  - `service.RadarService(*, config, sources, cache, queue, renderer_factory=get_renderer, clock=...)` with `serve(request) -> ScanResponse`.
  - `service.build_service(config) -> RadarService`.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_service.py`:

```python
import threading
from datetime import UTC, datetime, timedelta

import pytest

from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, RenderOptions, ScanRef
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService, ScanRequest
from radar_service.sites import resolve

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
        # Mutable so tests can simulate a Level II volume growing
        # mid-cycle: same identity, more chunks landed. Defaults match
        # the literals previously hardcoded in latest().
        self.locator: tuple[str, ...] = ("k",)
        self.complete: bool = True

    def latest(self, site, product):
        self.latest_calls += 1
        if product not in self.products:
            raise ServiceError("unsupported", "no")
        if not self.ref_or_none:
            return None
        return ScanRef(
            source="l2", site=site, product=product, requested_product=product,
            identity=self.identity, scan_time=WHEN, uploaded_at=WHEN,
            complete=self.complete, locator=self.locator,
        )

    def download(self, ref):
        self.download_calls += 1
        return b"raw"

    def decode(self, raw, ref):
        self.decode_calls += 1
        return DecodedScan(
            radar=object(), site=ref.site, source="l2", product=ref.product,
            requested_product=ref.requested_product, scan_time=WHEN,
            elevation_deg=0.48, vcp=35, field_name="reflectivity",
            complete=True, uploaded_at=ref.uploaded_at,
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
        config=config, sources={"l2": source}, cache=cache, queue=queue,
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
    svc, source, renderer, _cache = parts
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
        "R", (),
        {"name": "geojson", "media_type": "application/geo+json",
         "accepts_view_options": False,
         "render": lambda self, s, o, c: RenderResult(payload=b"{}", bbox=None)},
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
    svc, source, renderer, _cache = parts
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

    The `parts` fixture builds its Config with discovery_ttl_seconds=0,
    which every other test here relies on so repeated serve() calls
    re-discover. This test must override it: without the override TTL
    caching is off entirely and every assertion below is true for the
    wrong reason.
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
    svc, source, _renderer, _cache = parts
    assert svc.serve(_req(product=None)).metadata.product == "base_reflectivity"


def test_discovery_is_ttl_cached(parts) -> None:
    svc, source, _renderer, _cache = parts
    svc._config = Config(discovery_ttl_seconds=60)  # type: ignore[attr-defined]
    svc.serve(_req())
    svc.serve(_req())
    assert source.latest_calls == 1
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd service && uv run pytest tests/test_service.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.service'`.

- [ ] **Step 3: Implement `service.py`**

```python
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
from dataclasses import dataclass
from datetime import UTC, datetime

from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import DecodedScan, Metadata, RenderOptions, ScanRef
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
        self._renderer_factory = renderer_factory
        self._clock = clock
        self._monotonic = monotonic
        self._discovery: dict[tuple[str, str, str], _Discovered] = {}
        self._discovery_lock = threading.Lock()

    def serve(self, request: ScanRequest) -> ScanResponse:
        site = self._resolve_site(request.site)
        source = self._resolve_source(request.source)
        renderer = self._resolve_renderer(request.fmt)
        product = request.product or source.default_product
        self._reject_unsupported_options(renderer, request.supplied_png_params)
        opts = _apply_view(site, request.opts)

        ref = self._discover(source, site, product)
        if ref is None:
            raise ServiceError(
                "no_recent_scan", f"no recent {source.name} scan for {site.code}"
            )

        key = _cache_key(ref, request.fmt, opts)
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
            result = renderer.render(scan, opts, self._config)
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
        if name not in RENDERER_NAMES:
            raise ServiceError("unsupported", f"format must be one of {list(RENDERER_NAMES)}")
        return self._renderer_factory(name)

    @staticmethod
    def _reject_unsupported_options(
        renderer: Renderer, supplied: frozenset[str]
    ) -> None:
        """Fail loud rather than silently ignoring a caller's options."""
        if renderer.accepts_view_options or not supplied:
            return
        raise ServiceError(
            "unsupported",
            f"{sorted(supplied)} are not supported for format {renderer.name!r}",
        )

    def _discover(self, source: Source, site: Site, product: str) -> ScanRef | None:
        ttl = self._config.discovery_ttl_seconds
        key = (source.name, site.code, product)
        now = self._monotonic()

        if ttl > 0:
            with self._discovery_lock:
                hit = self._discovery.get(key)
                if hit is not None and now - hit.at < ttl:
                    return hit.ref

        ref = source.latest(site, product)

        if ttl > 0:
            with self._discovery_lock:
                self._discovery[key] = _Discovered(ref=ref, at=now)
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


def _cache_key(ref: ScanRef, fmt: str, opts: RenderOptions) -> str:
    """Identity of one rendered payload.

    `encoding` is deliberately absent: it is a transport concern applied on
    the way out, so raw and base64 requests share one cached payload.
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
        ]
    )


def _with_age(metadata: Metadata, age: float) -> Metadata:
    from dataclasses import replace

    return replace(metadata, data_age_seconds=age)


def build_service(config: Config) -> RadarService:
    """Wire a service from configuration."""
    from radar_service.sources import build_sources

    return RadarService(
        config=config,
        sources=build_sources(config),
        cache=PayloadCache(
            max_bytes=config.cache_max_bytes, max_entries=config.cache_max_entries
        ),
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
```

- [ ] **Step 4: Run it to verify it passes**

Run: `cd service && uv run pytest tests/test_service.py -v`
Expected: PASS — 16 passed.

- [ ] **Step 5: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 6: Commit**

```bash
git add service/src/radar_service/service.py service/tests/test_service.py
git commit -m "feat(task-12): request orchestration with discovery-first cache keys"
```

---

### Task 13: The HTTP wire contract

`GET /v1/scan/{site}` and `GET /health`. This task proves the full 2×2 matrix end to end over HTTP.

**Files:**
- Create: `service/src/radar_service/app.py`
- Create: `service/src/radar_service/main.py`
- Test: `service/tests/test_app.py`

**Interfaces:**
- Consumes: everything from Tasks 2–12.
- Produces: `app.build_app(config=None, service=None) -> FastAPI`; `main.run() -> None`.

- [ ] **Step 1: Write the failing test**

Create `service/tests/test_app.py`:

```python
import base64
import json

import pytest
from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.config import Config
from radar_service.errors import ServiceError
from radar_service.model import Metadata, RenderOptions
from radar_service.service import ScanResponse
from datetime import UTC, datetime

WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


class FakeService:
    def __init__(self) -> None:
        self.error: ServiceError | None = None
        self.last_request = None
        self.payload = b"\x89PNG\r\n\x1a\nDATA"
        self.media_type = "image/png"
        self.fmt = "png"

    def serve(self, request):
        self.last_request = request
        if self.error is not None:
            raise self.error
        # Mirrors RadarService._reject_unsupported_options just enough that a
        # test using this fake can observe whether the ROUTE computed
        # supplied_png_params correctly. Without it the parametrized
        # PNG-only test returns 200 for all six names regardless of route
        # correctness -- the test would assert nothing.
        if request.fmt == "geojson" and request.supplied_png_params:
            raise ServiceError(
                "unsupported",
                f"{sorted(request.supplied_png_params)} are not supported for format 'geojson'",
            )
        meta = Metadata(
            site="ATX", icao="KATX", source=request.source,
            product="base_reflectivity", requested_product="base_reflectivity",
            fmt=self.fmt, scan_time=WHEN, elevation_deg=0.48, vcp=35,
            bbox=[-1.0, -1.0, 1.0, 1.0], data_age_seconds=12.5,
            complete=True, service_version="test",
        )
        return ScanResponse(
            payload=self.payload, metadata=meta,
            media_type=self.media_type, cache_hit=False,
        )


@pytest.fixture
def client_and_service():
    svc = FakeService()
    app = build_app(config=Config(), service=svc)
    # raise_server_exceptions=False: a real HTTP client never raises a
    # Python exception for a 5xx, it gets a response. Starlette's
    # ServerErrorMiddleware always re-raises after invoking a registered
    # Exception handler, so the default (True) would propagate the
    # original error into the test instead of returning the 500 our
    # handler built.
    with TestClient(app, raise_server_exceptions=False) as client:
        yield client, svc


@pytest.mark.parametrize(
    "param,value",
    [
        ("width", "650"),
        ("height", "650"),
        ("range_km", "200"),
        ("center_lat", "35.0"),
        ("center_lon", "-97.0"),
        ("view", "metro"),
    ],
)
def test_every_png_only_param_is_rejected_for_geojson(client_and_service, param, value) -> None:
    """All six names, not just one.

    Measured: dropping height, range_km, center_lat and center_lon from
    _PNG_ONLY_PARAMS survived the entire 39-test file. The live behaviour
    was correct; nothing pinned it, and the regression is exactly the
    silent ignoring the design forbids -- ?format=geojson&height=650
    returning a default-geometry GeoJSON with a 200.
    """
    client, _svc = client_and_service
    resp = client.get(f"/v1/scan/ATX?format=geojson&{param}={value}")
    assert resp.status_code == 400
    assert resp.json()["error"] == "unsupported"
    assert param in resp.json()["detail"]


def test_validation_errors_never_echo_the_submitted_value(client_and_service) -> None:
    """The one place FastAPI most easily leaks caller input.

    Measured: appending pydantic's `input` field to the reshaped detail
    survived the whole file. The reshaping is correct today and uses only
    `msg` and `loc`; this is what stops that changing.
    """
    client, _svc = client_and_service
    resp = client.get("/v1/scan/ATX?center_lat=SENTINELVALUE")
    assert resp.status_code == 400
    assert "SENTINELVALUE" not in resp.text


def test_openapi_schema_is_not_served(client_and_service) -> None:
    """Disabling docs_url and redoc_url does not disable openapi_url.

    A live /openapi.json is a third public endpoint the contract never
    declared, and a schema a caller can generate a client from.
    """
    client, _svc = client_and_service
    resp = client.get("/openapi.json")
    assert resp.status_code == 404
    assert resp.json()["error"] == "unsupported"


def test_a_fault_outside_the_route_still_returns_the_envelope(
    client_and_service, monkeypatch
) -> None:
    """Everything after service.serve() is outside the route's try.

    Measured: with no Exception handler registered, a failure in response
    construction answers text/plain "Internal Server Error" -- not JSON,
    not the envelope.
    """
    def boom(self):  # type: ignore[no-untyped-def]
        raise RuntimeError("header build failed")

    client, _svc = client_and_service
    monkeypatch.setattr("radar_service.model.Metadata.to_header", boom)
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == 500
    assert resp.headers["content-type"].startswith("application/json")
    assert resp.json() == {"error": "internal", "detail": "internal error"}


def test_health_is_liveness_only(client_and_service) -> None:
    client, _svc = client_and_service
    resp = client.get("/health")
    assert resp.status_code == 200
    body = resp.json()
    assert body["status"] == "ok"
    assert "version" in body
    assert "uptime_seconds" in body


def test_raw_png_returns_image_bytes_with_a_metadata_header(client_and_service) -> None:
    client, svc = client_and_service
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == 200
    assert resp.headers["content-type"] == "image/png"
    assert resp.content == svc.payload
    meta = json.loads(resp.headers["x-radar-metadata"])
    assert meta["site"] == "ATX"
    assert meta["icao"] == "KATX"
    assert meta["vcp"] == 35
    assert meta["scan_time"].endswith("Z")


def test_metadata_header_is_single_line(client_and_service) -> None:
    client, _svc = client_and_service
    assert "\n" not in client.get("/v1/scan/ATX").headers["x-radar-metadata"]


def test_base64_encoding_returns_a_json_envelope(client_and_service) -> None:
    client, svc = client_and_service
    resp = client.get("/v1/scan/ATX", params={"encoding": "base64"})
    assert resp.status_code == 200
    assert resp.headers["content-type"].startswith("application/json")
    body = resp.json()
    assert base64.b64decode(body["data"]) == svc.payload
    assert body["metadata"]["site"] == "ATX"
    assert "x-radar-metadata" in resp.headers


def test_geojson_raw_uses_the_geo_json_media_type(client_and_service) -> None:
    client, svc = client_and_service
    svc.payload = b'{"type":"FeatureCollection","features":[]}'
    svc.media_type = "application/geo+json"
    svc.fmt = "geojson"
    resp = client.get("/v1/scan/ATX", params={"format": "geojson"})
    assert resp.status_code == 200
    assert resp.headers["content-type"] == "application/geo+json"
    assert json.loads(resp.content)["type"] == "FeatureCollection"


def test_defaults_are_l2_png_raw(client_and_service) -> None:
    client, svc = client_and_service
    client.get("/v1/scan/ATX")
    assert svc.last_request.source == "l2"
    assert svc.last_request.fmt == "png"
    assert svc.last_request.product is None


def test_query_parameters_reach_the_service(client_and_service) -> None:
    client, svc = client_and_service
    client.get(
        "/v1/scan/TLX",
        params={
            "source": "l3", "product": "N0B", "format": "geojson",
        },
    )
    assert svc.last_request.site == "TLX"
    assert svc.last_request.source == "l3"
    assert svc.last_request.product == "N0B"
    assert svc.last_request.fmt == "geojson"


def test_png_options_are_forwarded(client_and_service) -> None:
    client, svc = client_and_service
    client.get(
        "/v1/scan/ATX",
        params={"width": 600, "height": 650, "range_km": 200,
                "center_lat": 47.5, "center_lon": -122.3},
    )
    opts = svc.last_request.opts
    assert opts.width == 600
    assert opts.height == 650
    assert opts.range_km == 200.0
    assert opts.center_lat == 47.5
    assert opts.center_lon == -122.3


@pytest.mark.parametrize(
    ("code", "status"),
    [
        ("unknown_site", 400),
        ("unsupported", 400),
        ("no_recent_scan", 404),
        ("decode_failed", 502),
        ("queue_full", 503),
        ("internal", 500),
    ],
)
def test_every_error_code_maps_to_its_status(client_and_service, code, status) -> None:
    client, svc = client_and_service
    svc.error = ServiceError(code, "detail text")
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == status
    assert resp.json() == {"error": code, "detail": "detail text"}


def test_queue_full_carries_retry_after(client_and_service) -> None:
    client, svc = client_and_service
    svc.error = ServiceError("queue_full", "saturated")
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == 503
    assert resp.headers["retry-after"] == "2"


def test_unexpected_exception_becomes_internal_without_leaking(client_and_service) -> None:
    client, svc = client_and_service

    def boom(_request):
        raise RuntimeError("s3://secret-bucket/key exploded")

    svc.serve = boom  # type: ignore[assignment]
    resp = client.get("/v1/scan/ATX")
    assert resp.status_code == 500
    assert resp.json()["error"] == "internal"
    assert "secret-bucket" not in resp.text


@pytest.mark.parametrize(
    "params",
    [
        {"source": "l9"},
        {"format": "jpeg"},
        {"encoding": "rot13"},
        {"width": 10},
        {"width": 99999},
        {"range_km": 1},
        {"range_km": 9999},
        {"center_lat": 200},
        {"center_lon": -500},
    ],
)
def test_bad_parameters_are_rejected_in_the_six_code_envelope(
    client_and_service, params
) -> None:
    """Every rejection uses our envelope, including FastAPI validation ones.

    `source` and `format` must be validated in the ROUTE: the service layer
    validates them too, but a caller supplying a fake service (as this test
    does) would otherwise get a 200.
    """
    client, _svc = client_and_service
    resp = client.get("/v1/scan/ATX", params=params)
    assert resp.status_code == 400, resp.text
    body = resp.json()
    assert body["error"] == "unsupported"
    assert isinstance(body["detail"], str)


def test_view_is_forwarded(client_and_service) -> None:
    client, svc = client_and_service
    client.get("/v1/scan/ATX", params={"view": "metro"})
    assert svc.last_request.opts.view == "metro"


def test_only_named_png_params_count_as_supplied(client_and_service) -> None:
    """FastAPI fills unsupplied Query params with defaults, so values cannot
    distinguish omitted from explicitly-default. The raw query string can."""
    client, svc = client_and_service
    client.get("/v1/scan/ATX")
    assert svc.last_request.supplied_png_params == frozenset()
    client.get("/v1/scan/ATX", params={"width": 1000})  # the default value
    assert svc.last_request.supplied_png_params == frozenset({"width"})


def test_the_scan_handler_is_not_a_coroutine(client_and_service) -> None:
    """RadarService.serve() blocks for seconds. On the event loop that would
    stall /health and every cache hit; Starlette runs a sync handler in a
    threadpool instead. Asserted structurally because TestClient drives
    requests sequentially and cannot observe the stall."""
    import inspect

    client, _svc = client_and_service
    route = next(
        r for r in client.app.routes if getattr(r, "path", "") == "/v1/scan/{site}"
    )
    assert not inspect.iscoroutinefunction(route.endpoint)


def test_unknown_route_uses_the_envelope_too(client_and_service) -> None:
    client, _svc = client_and_service
    resp = client.get("/v1/nope")
    assert resp.status_code == 404
    assert set(resp.json()) == {"error", "detail"}


def test_health_reports_uptime(client_and_service) -> None:
    client, _svc = client_and_service
    body = client.get("/health").json()
    assert isinstance(body["uptime_seconds"], float)
    assert body["uptime_seconds"] >= 0.0
```

Add a second, real end-to-end module `service/tests/test_matrix.py` that exercises all four cells against the fixtures through a real `RadarService` with a stub source, since `test_app.py` uses a fake service:

```python
import gzip
import json
from datetime import UTC, datetime
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from radar_service.app import build_app
from radar_service.cache import PayloadCache
from radar_service.config import Config
from radar_service.model import ScanRef
from radar_service.renderqueue import RenderQueue
from radar_service.service import RadarService
from radar_service.sites import resolve

FIXTURES = Path(__file__).parent / "fixtures"
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


class StubSource:
    """A real decoder over a committed fixture, with S3 replaced by a file."""

    def __init__(self, name: str, site_code: str, product: str, raw: bytes, decoder) -> None:
        self.name = name
        self.products = frozenset({product})
        self.default_product = product
        self._site = resolve(site_code)
        self._raw = raw
        self._decoder = decoder

    def latest(self, site, product):
        return ScanRef(
            source=self.name, site=site, product=product, requested_product=product,
            identity="fixture", scan_time=WHEN, uploaded_at=WHEN,
            complete=True, locator=("fixture",),
        )

    def download(self, ref):
        return self._raw

    def decode(self, raw, ref):
        return self._decoder.decode(raw, ref)


@pytest.fixture
def matrix_client():
    from radar_service.sources.level2 import Level2Source
    from radar_service.sources.level3 import Level3Source

    l2_raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    l3_raw = (FIXTURES / "TLX_N0B.nids").read_bytes()

    sources = {
        "l2": StubSource(
            "l2", "ATX", "base_reflectivity", l2_raw,
            Level2Source(bucket="b", region="us-east-1", client=object()),
        ),
        "l3": StubSource(
            "l3", "TLX", "N0B", l3_raw,
            Level3Source(bucket="b", region="us-east-1", client=object()),
        ),
    }
    config = Config(discovery_ttl_seconds=0)
    queue = RenderQueue(workers=2, depth=4, timeout=30.0)
    svc = RadarService(
        config=config, sources=sources,
        cache=PayloadCache(max_bytes=200_000_000, max_entries=32), queue=queue,
    )
    with TestClient(build_app(config=config, service=svc)) as client:
        yield client
    queue.shutdown()


@pytest.mark.parametrize(
    ("site", "source", "product", "fmt", "content_type", "magic"),
    [
        ("ATX", "l2", "base_reflectivity", "png", "image/png", b"\x89PNG"),
        ("ATX", "l2", "base_reflectivity", "geojson", "application/geo+json", b'{"'),
        ("TLX", "l3", "N0B", "png", "image/png", b"\x89PNG"),
        ("TLX", "l3", "N0B", "geojson", "application/geo+json", b'{"'),
    ],
)
def test_every_matrix_cell_serves_over_http(
    matrix_client, site, source, product, fmt, content_type, magic
) -> None:
    resp = matrix_client.get(
        f"/v1/scan/{site}",
        params={"source": source, "product": product, "format": fmt},
    )
    assert resp.status_code == 200, resp.text
    assert resp.headers["content-type"] == content_type
    assert resp.content.startswith(magic)

    meta = json.loads(resp.headers["x-radar-metadata"])
    assert meta["site"] == site
    assert meta["source"] == source
    assert meta["format"] == fmt
    assert isinstance(meta["vcp"], int)
    assert meta["bbox"] is not None


def test_embedded_geojson_metadata_is_a_strict_subset_of_the_header(
    matrix_client,
) -> None:
    """The design permits a subset, not a divergence: every embedded key must
    appear in X-Radar-Metadata with an identical value."""
    resp = matrix_client.get("/v1/scan/TLX", params={"source": "l3", "format": "geojson"})
    assert resp.status_code == 200, resp.text
    header = json.loads(resp.headers["x-radar-metadata"])
    embedded = json.loads(resp.content)["metadata"]
    assert set(embedded) <= set(header)
    for key, value in embedded.items():
        assert header[key] == value, key


def test_png_options_rejected_on_the_geojson_path(matrix_client) -> None:
    resp = matrix_client.get(
        "/v1/scan/ATX", params={"format": "geojson", "width": 600}
    )
    assert resp.status_code == 400
    assert resp.json()["error"] == "unsupported"


def test_icao_and_lowercase_both_resolve(matrix_client) -> None:
    for value in ("KATX", "katx", "atx"):
        resp = matrix_client.get(f"/v1/scan/{value}")
        assert resp.status_code == 200, value
        assert json.loads(resp.headers["x-radar-metadata"])["site"] == "ATX"
```

- [ ] **Step 2: Run both to verify they fail**

Run: `cd service && uv run pytest tests/test_app.py tests/test_matrix.py -v`
Expected: FAIL — `ModuleNotFoundError: No module named 'radar_service.app'`.

- [ ] **Step 3: Implement `app.py`**

```python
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

from radar_service.config import Config
from radar_service.errors import STATUS_FOR_CODE, ServiceError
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
_PNG_ONLY_PARAMS = frozenset(
    {"width", "height", "range_km", "center_lat", "center_lon", "view"}
)

# Seconds. Small because a saturated queue drains in seconds, and the Go
# client honours integer Retry-After only.
_RETRY_AFTER_QUEUE_FULL = "2"


class _Servable(Protocol):
    def serve(self, request: ScanRequest) -> ScanResponse: ...


def build_app(
    config: Config | None = None, service: _Servable | None = None
) -> FastAPI:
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
        range_km: float = Query(
            DEFAULT_RANGE_KM, ge=DEFAULT_RANGE_MIN_KM, le=DEFAULT_RANGE_MAX_KM
        ),
        center_lat: float | None = Query(None, ge=-90.0, le=90.0),
        center_lon: float | None = Query(None, ge=-180.0, le=180.0),
        view: str | None = Query(None, max_length=32),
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
        )

        try:
            result = request.app.state.service.serve(scan_request)
        except ServiceError as exc:
            return _error(exc)
        except Exception:
            # Never leak the underlying message: it can carry bucket names
            # and keys. Log it server-side instead.
            _LOG.exception("unhandled error serving %s", site)
            return _error(ServiceError("internal", "internal error"))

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
```

- [ ] **Step 4: Implement `main.py`**

```python
"""Process entry point."""

from __future__ import annotations

import logging

import uvicorn

from radar_service.app import build_app
from radar_service.config import Config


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
    # Single worker: the cache and the render queue are in-process state.
    uvicorn.run(
        build_app(config),
        host="0.0.0.0",  # noqa: S104 - container-facing listener
        port=config.port,
        workers=1,
        limit_concurrency=512,
    )
```

- [ ] **Step 5: Run both test modules to verify they pass**

Run: `cd service && uv run pytest tests/test_app.py tests/test_matrix.py -v`
Expected: PASS. `test_every_matrix_cell_serves_over_http` has four cases and all four must pass — that is this milestone's deliverable.

- [ ] **Step 6: Boot the service and verify by hand**

Run:
```bash
cd service && uv run radar-service > /tmp/radar-boot.log 2>&1 &
PID=$!
for _ in $(seq 1 60); do curl -fsS localhost:8080/health && break; sleep 2; done
echo
curl -fsS -D /tmp/radar-headers.txt "localhost:8080/v1/scan/ATX?source=l2&format=png" -o /tmp/radar.png
grep -i x-radar-metadata /tmp/radar-headers.txt
file /tmp/radar.png
grep -i "startup footprint" /tmp/radar-boot.log
kill "$PID"
```
Expected: `/health` returns a body with `status`, `version`, and `uptime_seconds`; the `X-Radar-Metadata` header is present and single-line JSON; `file` reports `PNG image data`; the boot log carries one `startup footprint:` line. Py-ART and cartopy imports plus a 1000-slot LIST fan-out can take well over 20 seconds, which is why this polls rather than sleeping.

This step hits the real NOAA bucket. If it fails with `no_recent_scan`, try a different site before concluding anything is broken — not every radar has a recent volume at every moment. Record the outcome in the report either way.

- [ ] **Step 7: Full suite, lint, type-check**

Run: `task test && task lint`
Expected: all pass; mypy clean.

- [ ] **Step 8: Commit**

```bash
git add service/src/radar_service/app.py service/src/radar_service/main.py \
        service/tests/test_app.py service/tests/test_matrix.py
git commit -m "feat(task-13): v1 wire contract serving the full source x format matrix"
```

---

## Parked gate findings

_(Populated by the plan gate. Empty until then.)_
