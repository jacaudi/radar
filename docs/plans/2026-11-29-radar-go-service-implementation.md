# radar in Go — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the Python radar service with a Go service in `cmd/radar` that serves the same `/v1/scan/{site}` contract faster, proven against references captured from the Python service.

**Architecture:** One pipeline (`internal/pipeline.Serve`) behind two triggers (HTTP on-demand, pre-render poller); pluggable sources (`internal/source/level2`, `level3`) over our own stdlib decoders (`internal/nexrad/archive2`, `nids`); pluggable renderers (`internal/render/png` on fogleman/gg, `internal/render/geojson` with our own isobands); a byte-bounded cache and a semaphore render queue; Huma v2 HTTP layer. The Python service stays in the tree, untouched except for fixture copies, until the deferred cut-over (end of this plan).

**Tech Stack:** Go 1.25 module `github.com/jacaudi/radar`; `github.com/danielgtaylor/huma/v2` + `humago`; `github.com/spf13/viper`; `golang.org/x/sync` (errgroup, semaphore, singleflight); `github.com/fogleman/gg` v1.3.0; OpenTelemetry Go metrics + Prometheus exporter; `github.com/spf13/cobra` (radar-frames only); Python 3.12 + uv for reference capture only.

**Spec:** docs/designs/2026-11-29-radar-go-service-design.md

> **For Claude:** REQUIRED EXECUTION WORKFLOW (follow in order):
> 1. `superpowers:using-git-worktrees` — the worktree already exists; verify it, never create a second
> 2. `superpowers:subagent-driven-development` — one builder per task (batched where SDD says so), a fresh critic per task
> 3. `superpowers:test-driven-development` — every builder
> 4. `superpowers:verification-before-completion` — every task
> 5. Per-task review is SDD's own `task-reviewer-prompt.md` (built in)
> 6. After all tasks: whole-branch review by `sr-eng-review` (automatic; see the feature-workflow skill, Phase 4)
> 7. `superpowers:finishing-a-development-branch` — executes the run contract
>
> Skills carry their own model and effort settings. Do not override them; the feature-workflow skill's routing table is the only place a model is chosen.

**Run contract** (owner, 2026-11-29, verbatim from the approval):
- Integration: (b) push `feat/radar-go-service` and open a **draft** PR on `jacaudi/radar` with `gh`; title from the feature name; body from the design's objective plus the handoff summary without its security lines, keeping only the `security:` counts; no reviewers.
- Base branch: `main`. Direct push to `main`: never.
- Remote and forge: `git@github.com:jacaudi/radar.git`, `gh`. Repository owned by the user: yes.
- Branch: `feat/radar-go-service`; worktree `.worktrees/feat/radar-go-service` (created without `--relative-paths`: git 2.47.3 in the pod lacks it, and there is no devcontainer).
- Sanctioned test command: `UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python task ci` (the pod exports `UV_PYTHON=3.14`, which the project's `==3.12.*` rejects).
- Sanctioned environment: host toolchain in the ODE pod (no `.devcontainer/`).
- New dependencies: only with a present requirement, pinned, named in the builder's report.
- Boundaries: 8 hours wall clock; dispatch cap `6 × tasks + 12 + A/B files`; 2 hours without a task completing.
- Worktree after merge: not applicable (option b).
- Agents: owner-approved stand-ins — general agents briefed to read and follow `~/.claude/agents/sr-go-engineer.md` (builders), `sr-eng-review.md` (critics, gates), `fw-drift-check.md`, `fw-security-audit.md`, `fw-security-hunter.md`; an OpenChamber 30-minute timer wait replaces `/loop`.
- Task 1 makes `task ci` green: otel → v1.47.0, fix go-tricorder's findings in code, build `bin/custom-gcl` from `~/projects/github/go-tricorder` through an untracked local override; the committed `.custom-gcl.yml` stays as is.
- Design approved at revision 3 without a third gate pass.

## Global Constraints

- Follow `~/.config/reference/go-standards.md`; `bin/custom-gcl run` must report `0 issues.` on every task. Never edit `.golangci.yml` or `.custom-gcl.yml` to quiet a finding; a `//nolint:<linter> // <reason>` needs a specific reason.
- Module `github.com/jacaudi/radar`, `go 1.25.0` (unchanged). New code lives under `cmd/` and `internal/`; the root package `radar` gains only `Lookup` (Task 4).
- Builds use `CGO_ENABLED=0`; tests run with `-race` (`CGO_ENABLED=1`, as `.taskfiles/go.yml` does).
- Allowed new direct dependencies, pinned at the latest release on the day they are added unless a version is given: `github.com/danielgtaylor/huma/v2`, `github.com/spf13/viper`, `golang.org/x/sync`, `github.com/fogleman/gg` **v1.3.0**, `go.opentelemetry.io/otel/sdk/metric`, `go.opentelemetry.io/otel/exporters/prometheus`, `github.com/prometheus/client_golang` (only as the exporter's registry), `github.com/spf13/cobra`, and one pure-Go shapefile reader if Task 18 chooses one. Anything else needs a ruling in the ledger.
- No AWS SDK; no cgo; no PROJ.
- Decoders (`internal/nexrad/...`), the S3 XML parser and the env parsers never panic on input; each has a `Fuzz` target with a seed corpus from the fixtures.
- Errors cross the HTTP boundary only as the six codes: `unknown_site` 400, `unsupported` 400, `no_recent_scan` 404, `decode_failed` 502, `queue_full` 503 (+ `Retry-After: 2`), `internal` 500; body `{"error":"<code>","detail":"<text>"}`. Bucket names, keys, regions and URLs never appear in a detail.
- `X-Radar-Metadata` and the base64 envelope match `service/src/radar_service/model.py` `Metadata.to_dict`/`to_header` byte-for-byte in field order and formatting (`scan_time` as `YYYY-MM-DDTHH:MM:SSZ`, compact JSON).
- Service version string: `internal/buildinfo.Version`, default `development`, set with `-ldflags "-X github.com/jacaudi/radar/internal/buildinfo.Version=<v>"`.
- Every env var of `service/src/radar_service/config.py` and `renderers/style.py` keeps its name, default and validation (design §10).
- `GO_PKGS` in `.taskfiles/go.yml` names packages explicitly (never `./...`); Task 1 sets it to `. ./radarclient/... ./internal/... ./cmd/...` and `GO_FMT_PATHS` to `*.go radarclient internal cmd`.
- Python is run only through `uv` from `service/` with `UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python`; reference scripts that touch geometry use `uv run --frozen --with pyproj==3.7.1` and assert `pyproj.__version__ == "3.7.1"`.
- Commits: conventional subject, signed (the pod's `~/.gitconfig-github`), trailer `Co-Authored-By: <session model> <noreply@anthropic.com>`, no session URLs. Never push to `main`.
- The spikes in `/home/agent/projects/github/radar/research_notes/Go libraries for radar migration/spikes/` (main checkout, untracked) are reference reading only; copy no code from them without rewriting under TDD. `skysparq/grid-to-isobands` is read for approach only; copy nothing.
- One heavy job at a time in the pod (no parallel `go test -race`, lint and pytest).

## Review Focus

1. **An in-progress Level II volume with a partial lowest sweep** (S + a few I chunks): a person expects a sector of data, nothing painted outside it, and no seam joining its edges. Pinned in Task 9 (`TestDecodePartialSweep`), Task 19 (`TestRadarLayerPartialSweepPaintsOnlySector`) and Task 21 (`TestIsobandsPartialSweepSeamOpen`).
2. **A site written as `tlx`, `TLX`, `KTLX` or ` ktlx `, and an unknown one**: same scan for the first four; `unknown_site` before any S3 call for the last. Pinned in Task 25 (`TestScanSiteForms`, `TestUnknownSiteMakesNoS3Call`).
3. **Two identical concurrent requests where the first client disconnects**: the second still gets its image; the render runs once. Pinned in Task 24 (`TestSingleFlightLeaderDisconnect`, `TestSingleFlightJoinAfterLastLeaves`).
4. **A deployment env value that is blank, whitespace, hex or `yes`**: blank/whitespace and hex refuse to start, naming the variable; `yes` is true. Pinned in Task 5 (`TestBlankGuard`, `TestParsersMatchPython`).
5. **S3 answering 503 SlowDown, then succeeding; or failing for good**: the request succeeds after a retry; a persistent failure is `internal` with no bucket or key in the detail. Pinned in Task 7 (`TestRetriesSlowDown`, `TestPersistentFailureIsInternalWithoutLeak`).

## File structure

```
cmd/radar/                 main.go, serve.go (wiring, servers, shutdown), healthcheck.go, version.go
cmd/radar-frames/          main.go (cobra), frames.go
internal/buildinfo/        version.go
internal/scan/             types.go (Site, ScanRef, DecodedScan, RenderOptions, Metadata, Error)
internal/config/           guard.go, parse.go, config.go
internal/geo/              geodesic.go, lcc.go, beam.go, edges.go
internal/s3/               client.go, list.go
internal/httpretry/        transport.go (+ Attempts field)
internal/nexrad/archive2/  volume.go, messages.go, decode.go, select.go
internal/nexrad/nids/      product.go, packet16.go
internal/source/level2/    discover.go, history.go, source.go
internal/source/level3/    source.go
internal/clutter/          mask.go, despeckle.go
internal/render/           nwsref_table.go (generated), colors.go, rangeclip.go
internal/basemap/          basemap.go, data/ (generated, committed); gen/ (go generate tool)
internal/render/png/       render.go, radar.go, layers.go, labels.go, furniture.go, fonts/ (embedded TTF + licence)
internal/render/geojson/   isobands.go, assemble.go, render.go
internal/cache/            cache.go
internal/queue/            queue.go
internal/pipeline/         pipeline.go, flight.go, interfaces.go
internal/metrics/          metrics.go
internal/readiness/        monitor.go, checks.go, smokedata/ (embedded fixtures)
internal/server/           server.go, errors.go, scan.go
internal/prewarm/          prewarm.go
tools/reference/           capture_fixtures.py, capture_listing.py, references.py, perf_python.py
testdata/fixtures/         KATX_test.ar2v.gz, smoke_l2.bin, smoke_l3.nids, l2_storm.bin, l2_progress.bin, n0q_2022.nids, metadata_envelope.json, PROVENANCE.md
testdata/reference/<id>/   golden files (Task 3)
testdata/discovery/        listing-<date>.json.gz (Task 3)
testdata/perf/             pinned objects, baseline-<arch>.txt (Task 29)
NOTICE
```

Reference ids (Task 3 writes them; later tasks read them): `katx` (KATX_test.ar2v.gz), `ktlx-smoke` (smoke_l2.bin), `l2-storm`, `l2-progress`, `tlx-n0b` (smoke_l3.nids), `n0q-2022`.

---

### Task 1: Make `task ci` green on the host
Kind: rewrite

**Files:**
- Modify: `.taskfiles/go.yml`
- Modify: `.gitignore`
- Modify: `go.mod`
- Modify: `go.sum`
- Modify: every Go file `bin/custom-gcl run` flags (today 118 findings: 78 `subtestname`, 10 `gotwant`, 9 `errstrcmp`, 4 `rawstring`, 4 `printfstyle`, 2 `xtestfunc`, 2 `linebreak`, 2 `ifacename`, 2 `golife`, and one each of `newval`, `ifassign`, `fatalloop`, `emptyslice`, `cmpor`) — mainly `sites_test.go`, `radarclient/*_test.go`, `radarclient/options.go`, `radarclient/client.go`, `internal/httpretry/*.go`

**Interfaces:** Produces a working `task ci` for every later task.

- [ ] **Step 1: Local lint override.** In `.taskfiles/go.yml` `gcl:build`: if `.custom-gcl.local.yml` exists, copy it to a fresh temp dir as `.custom-gcl.yml`, rewrite its `destination:` to the absolute `bin/` path, and run `golangci-lint custom` there; else run as today. Add `.custom-gcl.local.yml` to `sources:` and to `.gitignore`. Set `GO_PKGS` and `GO_FMT_PATHS` per Global Constraints. Create the untracked `.custom-gcl.local.yml` = `.custom-gcl.yml` with `path: /home/agent/projects/github/go-tricorder`.
- [ ] **Step 2: Run** `MISE_GOLANGCI_LINT_VERSION=2.15.0 task go:gcl:build && bin/custom-gcl run . ./radarclient/... ./internal/... | tail -3` — Expected: builds; prints `118 issues:` (or the current count; record it).
- [ ] **Step 3: Vulnerability.** `go get go.opentelemetry.io/otel/trace@v1.47.0 && go mod tidy` (and any otel module the tidy requires at v1.47.0).
- [ ] **Step 4: Fix every finding in code**, keeping test assertions unchanged: subtest names without spaces (snake_case); `gotwant` and `errstrcmp` per each rule's message; `xtestfunc` by moving `TestMixingOptionFamiliesIsACompileError` into package `radarclient`. The two `ifacename` findings (`PNGOption`, `GeoJSONOption` in `radarclient/options.go`) are public API that consumers will import, so they are not renamed: each declaration gets `//nolint:tricorder // ifacename: exported option interface is public radarclient API; a rename breaks consumers`. Every other finding is fixed in code.
- [ ] **Step 5: Run** `MISE_GOLANGCI_LINT_VERSION=2.15.0 UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python task ci` — Expected: exit 0; output contains `0 issues.` and `No vulnerabilities found.`
- [ ] **Step 6: Commit** `chore(ci): build the lint plugin from a local checkout, bump otel, clear tricorder findings`.

Note for every later task: the sanctioned test command needs `MISE_GOLANGCI_LINT_VERSION=2.15.0` in this pod as well (the mise shim has no default version); the controller adds it to every dispatch.

### Task 2: Copy fixtures into `testdata/`
Kind: refactor

**Files:**
- Create: `testdata/fixtures/{KATX_test.ar2v.gz, smoke_l2.bin, smoke_l3.nids, metadata_envelope.json, PROVENANCE.md}` (copies of `service/tests/fixtures/KATX_test.ar2v.gz`, `service/src/radar_service/fixtures/smoke_l2.bin`, `smoke_l3.nids`, `service/tests/fixtures/metadata_envelope.json`; PROVENANCE.md merges `service/src/radar_service/fixtures/PROVENANCE.md` and `service/tests/fixtures/README.md`)
- Modify: `radarclient/contract_test.go` (line 14: the path becomes ../testdata/fixtures/metadata_envelope.json)
- Test: `fixtures_test.go` in the root package `radar`

Python keeps its own copies until the cut-over (design §11 item 1; copying rather than moving keeps the Python suite and its wheel unchanged).

- [ ] **Step 1: Test** `TestFixtureCopiesMatchPython`: for each of the four files, `sha256` of `testdata/fixtures/<f>` equals that of the Python copy; skipped with `t.Skip("service/ removed")` when the Python copy does not exist.
- [ ] **Step 2: Run** `go test -run TestFixtureCopiesMatchPython .` — Expected: FAIL (files missing).
- [ ] **Step 3: Copy the files; update the contract test path.**
- [ ] **Step 4: Run** the sanctioned test command — Expected: PASS.
- [ ] **Step 5: Commit** `test: copy the shared fixtures into testdata`.

### Task 3: Capture new fixtures and Python references

**Files:**
- Create: `tools/reference/README.md`, `tools/reference/capture_fixtures.py`, `tools/reference/capture_listing.py`, `tools/reference/references.py`
- Create (outputs, committed): `testdata/fixtures/{l2_storm.bin, l2_progress.bin, n0q_2022.nids}` + PROVENANCE.md entries; `testdata/discovery/listing-<YYYYMMDD>.json.gz`; `testdata/reference/<id>/...`; `internal/render/nwsref_table.go`; `testdata/reference/metrics_python.txt`; `testdata/reference/python_png/<id>.png`

Scripts are reference tooling, not product code: no TDD; each script's output is checked by the commands below. Run from `service/` as `UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python uv run --frozen --with pyproj==3.7.1 python -I ../tools/reference/<script>.py <args>`.

- [ ] **Step 1: `capture_fixtures.py`** (boto3 unsigned, the service's own `Level2Source`/`Level3Source`):
  - `storm`: for every site in `sites.json`, take `Level2Source.latest`, skip incomplete volumes, decode with `Level2Source.decode`, count gates ≥ 30 dBZ after `build_clutter_filter`; take the site with the most (it must be ≥ 20,000; if none, exit 2 and print the top five). Write its concatenated chunks to `l2_storm.bin`.
  - `progress`: poll `Level2Source.latest` for the storm site every 15 s (max 10 min) until a volume has no `-E` chunk and 3–8 chunks; write them to `l2_progress.bin`.
  - `n0q`: list `unidata-nexrad-level3` prefix `TLX_N0Q_2022_08`, take the last key, write `n0q_2022.nids`.
  - Append source keys, fetch time, chunk counts to `PROVENANCE.md`.
- [ ] **Step 2: Run** the three modes — Expected: three files written; `PROVENANCE.md` updated.
- [ ] **Step 3: `capture_listing.py`**: for every site in `sites.json`, the delimiter LIST, then a LIST of every populated slot (32 concurrent). Per slot store `{"s": winning stamp, "c": chunk types of the winning stamp in chunk order as one string like "SIIIE", "n": winning chunk numbers as a list, "m": max LastModified of the winning chunks (unix seconds), "o": other stamps in the slot}`; plus per site the raw delimiter prefixes in received order. Write gzipped JSON `testdata/discovery/listing-<YYYYMMDD>.json.gz`; print its size.
- [ ] **Step 4: Run** it — Expected: 163 sites written; size printed (record it in the report).
- [ ] **Step 5: `references.py`**, for each reference id, writes `testdata/reference/<id>/`:
  - `decoded.json`: `{"source","product","product_code"(l3),"sweep_index"(l2),"fixed_angle","nrays","ngates","first_gate_m","gate_spacing_m","scan_time","vcp","lat","lon","complete"}` from the service's own `decode` (`select_sweep` applied);
  - `ref.f32.gz` (rays × gates, float32 LE, NaN where masked), `rho.f32.gz` (L2 only), `az.f64`, `el.f64`, `range.f64`;
  - `mask_png.u8.gz` and `mask_geojson.u8.gz`: `build_clutter_filter(...).gate_excluded` with the default style (PNG floor) and with `min_dbz=GEOJSON_MIN_DBZ` (20.0);
  - `python.geojson.gz`: the GeoJSON renderer's output; `bands.json`: per band `{dbz_min, dbz_max, area_km2}` with area computed as design §6.8 says (polygons projected to a radar-centred azimuthal-equidistant plane on Py-ART's sphere, R = 6,370,997 m, with pyproj `+proj=aeqd +R=6370997`);
  - for `katx` only: `placement.f64.gz` (gate-edge vertices X,Y in the renderer's LambertConformal, computed as `exp4/ref.py` part B does) and `placement.json` (`lat0`, `lon0`, `edge_shape`).
  - Once: `internal/render/nwsref_table.go` (`package render`, `var nwsRef = [256][4]uint8{...}` from `matplotlib.colormaps` of Py-ART's `NWSRef` sampled at `np.arange(256)`, header comment naming the generator and Py-ART's BSD-3 licence); `testdata/reference/metrics_python.txt` (the `/metrics` exposition of a `build_app` test client after one served request); `testdata/reference/python_png/<id>.png` for `katx`, `tlx-n0b`, `l2-storm`.
- [ ] **Step 6: Run** it — Expected: every directory exists; `python -c` check prints, per id, nrays × ngates and the count of finite gates; `gofmt -l internal/render/nwsref_table.go` prints nothing.
- [ ] **Step 7: Commit** `test: capture new fixtures and Python references` (record total added size in the commit body).

### Task 4: Shared types and `radar.Lookup`
Kind: rewrite

**Files:**
- Modify: `sites.go`
- Modify: `sites_test.go`
- Create: `internal/scan/types.go`, `internal/scan/types_test.go`, `internal/buildinfo/version.go`, `internal/geo/edges.go`, `internal/geo/edges_test.go`

**Interfaces — Produces:**
- `radar.Site struct{ Code, ICAO string; Lat, Lon float64 }`; `func Lookup(code string) (Site, bool)` (normalises with `NormalizeSite`; accepts 3-char and ICAO).
- `scan.Site` = `radar.Site` (type alias).
- `scan.ErrorCode string` with constants `UnknownSite, Unsupported, NoRecentScan, DecodeFailed, QueueFull, Internal`; `type Error struct{ Code ErrorCode; Detail string }` implementing `error`; `func (c ErrorCode) Status() int` (400/400/404/502/503/500).
- `scan.ScanRef struct{ Source string; Site Site; Product, RequestedProduct, Identity string; ScanTime, UploadedAt time.Time; Complete bool; Locator []string }`.
- `scan.DecodedScan struct{ Site Site; Source, Product, RequestedProduct string; ScanTime time.Time; ElevationDeg float64; VCP int; Complete bool; UploadedAt time.Time; RadarLat, RadarLon float64; Azimuth, Elevation []float64 (per ray); FirstGateM, GateSpacingM float64; NGates int; REF []float32 (rays×gates, NaN = no data); RHO []float32 (nil when absent) }` with `func (d *DecodedScan) NRays() int` and `func (d *DecodedScan) Spans360() bool`, which returns `geo.Spans360(d.Azimuth)`.
- `geo.Spans360(az []float64) bool` in `internal/geo/edges.go`: Py-ART 2.2.5 `correct/despeckle.py` `_check_for_360` with delta 5° (Task 6 adds the rest of `internal/geo`).
- `scan.RenderOptions struct{ Width, Height int; RangeKM float64; CenterLat, CenterLon *float64; View string }` with `DefaultRenderOptions()` = 1000, 1100, 150.0.
- `scan.Metadata struct` with the 13 fields of `model.py` `Metadata`, JSON tags in `to_dict` order (`format` for the format field, `bbox` as `[]float64` encoding `null` when nil), and `func (m Metadata) Header() string` (compact JSON).
- `buildinfo.Version = "development"`.

- [ ] **Step 1: Tests**: `TestLookupForms` (`Lookup("tlx")`, `"TLX"`, `"KTLX"`, `" ktlx "` all return Code `TLX`, ICAO `KTLX`, lat 35.333…, ok; `Lookup("ZZZ")` not ok; `Lookup("")` not ok); `TestMetadataHeaderMatchesContract` (unmarshal `testdata/fixtures/metadata_envelope.json` into `scan.Metadata`, `Header()` re-encodes to exactly the fixture's compact form: `json.Compact` of the file); `TestErrorCodeStatus` (the six statuses); `TestSpans360` (720 rays at 0.5° → true; 120 rays 153.2–212.7° → false; rays covering 0–355° at 1° with a 5° gap → true per delta 5°, 0–354° → false).
- [ ] **Step 2: Run** `go test ./internal/scan/... ./internal/geo/... .` — Expected: FAIL (undefined).
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run** the sanctioned test command — Expected: PASS.
- [ ] **Step 5: Commit** `feat(scan): shared types, error codes and radar.Lookup`.

### Task 5: Configuration

**Files:**
- Create: `internal/config/{guard.go, parse.go, config.go}` + tests

**Interfaces — Produces:** `config.Config` struct (one field per env var of `config.py` and `style.py` plus design §10's new ones: `AdminPort`, `PrewarmTargets []Target`, `PrewarmIntervalSeconds`, `PrewarmMinRerenderSeconds`, `ShutdownDrainSeconds`, `ShutdownTimeoutSeconds`); `type Target struct{ Site radar.Site; Source, Format string }`; `func Load(lookup func(string) (string, bool), cpuQuota int) (Config, error)` — `lookup` is `os.LookupEnv` in production; `cpuQuota` comes from `cmd/radar` (Task 27 computes it from `/sys/fs/cgroup/cpu.max` and `runtime.NumCPU` as `config.py:_cpu_quota` does).

Loading order (design §10): blank guard over every known key (trimmed value empty → `fmt.Errorf("%s is set but empty; unset it to use the default", key)`), then viper (`viper.NewWithOptions(viper.ExperimentalBindStruct())`, `AutomaticEnv`, decode hooks = the parsers below), then the validation pass (every minimum and range of `config.py`/`style.py`; `PORT ≤ 65535`; `RANGE_LIMIT_KM` in [10, 460]; `GEOJSON_MIN_DBZ` in [−32, 95]; `RENDER_QUEUE_TIMEOUT` ≥ 0.1 and ≤ 40; `RENDER_CMAP == "NWSRef"`; `PREWARM_TARGETS` entries `SITE:l2|l3:png|geojson`, site known via `radar.Lookup`, deduplicated by ICAO), then computed defaults (`RENDER_WORKERS = min(4, cpuQuota)`, `RENDER_QUEUE_DEPTH = 2 × workers` when unset).

- [ ] **Step 1: Tests**: port every case of `service/tests/test_config.py` (and the style cases in `test_png.py` that exercise `RenderStyle.from_env`) as table rows of `TestLoadMatchesPythonConfig`; plus `TestBlankGuard` (`"   "` for every key → error naming the key), `TestParsersMatchPython` rows: `int "015"→15`, `"+5"→5`, `"1_000"→1000`, `"١٥"→15`, `"0x10"→error`, `float "nan"/"Inf"/"-INF"/"0x1p4"→error`, `" 2.5 "→2.5`, `bool "yes"/"ON"/"1"→true`, `"off"/"0"/"No"→false`, `"t"/"f"/"2"→error`, levels `"20:80:5"→(20,80,5)`; `TestPrewarmTargets` (`"KATX:l2:png,ATX:l2:png,TLX:l3:geojson"` → 2 targets; `"ZZZ:l2:png"`, `"KATX:l4:png"`, `"KATX:l2:gif"` → errors); `TestComputedDefaults` (cpuQuota 2 → workers 2, depth 4; `RENDER_WORKERS=3` → depth 6); `TestLogLevelMapping` (`WARNING`→`slog.LevelWarn`, `CRITICAL`→`slog.LevelError+4`).
- [ ] **Step 2: Run** `go test ./internal/config/...` — Expected: FAIL (undefined).
- [ ] **Step 3: Implement.** The parsers are plain functions (`parseInt(key, raw string) (int, error)`, `parseFloat`, `parseBool`, `parseLevels`, `parseSources`) used by both the decode hooks and the tests. Non-ASCII decimal digits: every Unicode `Nd` range is a run of ten consecutive code points starting at that script's zero, so map a rune `r` with `unicode.IsDigit(r)` to `'0' + (r - zero)`, where `zero` is the start of the 10-rune block of `unicode.Nd` that contains `r`; then `strconv.ParseInt(…, 10, 64)`. Underscores follow Python's rule (single underscores only between digits).
- [ ] **Step 4: Fuzz** `FuzzParsers` (any string never panics). Run `go test -run TestLoad -fuzz FuzzParsers -fuzztime 20s ./internal/config/` — Expected: PASS.
- [ ] **Step 5: Run** the sanctioned test command — Expected: PASS. **Commit** `feat(config): env loading with Python-identical parsing`.

### Task 6: Geometry
Kind: rewrite

**Files:**
- Create: `internal/geo/{geodesic.go, lcc.go, beam.go}` + tests
- Modify: `internal/geo/edges.go`
- Modify: `internal/geo/edges_test.go`

**Interfaces — Produces:** `geo.Direct(lat1, lon1, azRad, s float64) (lat2, lon2 float64)`; `geo.Inverse(lat1, lon1, lat2, lon2 float64) (azRad, s float64)` (WGS84, Vincenty iterated to 1e-12, coincident points → 0,0); `type LCC struct{...}`; `geo.NewLCC(lat0, lon0 float64) LCC` (parallels 33/45 fixed); `(LCC) Forward(lon, lat float64) (x, y float64)`; `(LCC) Inverse(x, y float64) (lon, lat float64, ok bool)` (ok false when undefined or |lat| > 90); `geo.AntennaToXY(rangeM, azDeg, elDeg float64) (x, y float64)`; `geo.SlantRange(groundM, elDeg float64) float64`; `geo.RangeEdges([]float64) []float64`, `geo.ElevationEdges([]float64) []float64`, `geo.AzimuthEdges([]float64) []float64` (Py-ART `_interpolate_*`, incl. clamps); `geo.Spans360` (from Task 4).

- [ ] **Step 1: Tests**: `TestLCCMatchesPROJ` — LCC alone, on a table of 12 (site, lon, lat, x, y) rows the builder generates **once** with `uvx --with pyproj==3.7.1 python -I -c` using `+proj=lcc +lat_1=33 +lat_2=45 +lat_0=<site lat> +lon_0=<site lon> +ellps=WGS84` (rows: KATX, KTLX, PAIH, PGUA, TJUA, PHKI × centre and ±300 km corner) and pastes into the test; tolerance 1 m; `TestLCCRoundTrip` (Inverse∘Forward within 1e-9°); `TestGeodesicRoundTrip` (Direct then Inverse recovers az within 1e-9 rad and s within 1 mm for 20 random pairs with a fixed seed); `TestGatePlacementMatchesReference` (read `testdata/reference/katx/{az,el,range}` and `placement.*`; compute edges → AntennaToXY → Direct → Forward; max error ≤ 1 m); `TestSlantRangeInvertsBeam` (for el 0.5° and ranges 2–460 km, `SlantRange(ground(AntennaToXY(r)))` within 1 mm of r); `TestAzimuthEdgesWrap` (edges of [359.5, 0.5] straddle 0).
- [ ] **Step 2–4:** fail, implement (Snyder eqs. 14-15, 15-1, 15-2, 15-7…15-11, 7-9; Vincenty), pass with the sanctioned command.
- [ ] **Step 5: Commit** `feat(geo): WGS84 geodesic, LCC and the Py-ART beam model`.

### Task 7: S3 client and retry table
Kind: rewrite

**Files:**
- Modify: `internal/httpretry/transport.go`
- Modify: `internal/httpretry/transport_test.go`
- Create: `internal/s3/{client.go, list.go}` + tests

**Interfaces — Produces:** `httpretry.Transport.Attempts func(*http.Response, error) int` (nil → today's `attemptsFor`; existing behaviour unchanged); `s3.New(bucket, region string, opts ...Option) *Client`, `s3.WithBaseURL(string) Option`; `(*Client) List(ctx, prefix, delimiter string) (keys []Object, prefixes []string, err error)` following continuation tokens; `type Object struct{ Key string; LastModified time.Time; Size int64 }`; `(*Client) Get(ctx, key string) ([]byte, error)`. Errors returned are `*scan.Error{Code: Internal, Detail: "object listing failed" | "object download failed"}`; the S3 XML `<Code>` is logged at warn level with slog.

Transport: clone of `http.DefaultTransport` with TLS 1.3 minimum, dial 5 s, TLS handshake 5 s, `ResponseHeaderTimeout` 30 s, `MaxConnsPerHost` 64, `MaxIdleConnsPerHost` 64, `ForceAttemptHTTP2` false; wrapped in `httpretry.Transport{Attempts: s3Attempts, InitialBackoff: 200ms, MaxBackoff: 2s, PerAttemptTimeout: 60s}` with `s3Attempts` = 3 for network errors (except scheme mismatch), 500, 502, 503, 504; 1 otherwise.

- [ ] **Step 1: Tests** (`httptest` server): `TestListParsesAndPaginates` (two pages via `NextContinuationToken`; prefixes from `CommonPrefixes`); `TestRetriesSlowDown` (503 `<Code>SlowDown</Code>` once, then 200 → success, 2 requests); `TestPersistentFailureIsInternalWithoutLeak` (always 500 → 3 attempts; error `Code == Internal`, `Error()` contains neither the bucket name nor the key); `TestNoRetryOn404`; `TestAttemptsNilKeepsDefaultTable` in httpretry (existing table still governs); `FuzzListXML` (any body never panics).
- [ ] **Step 2–4:** fail, implement, pass.
- [ ] **Step 5: Commit** `feat(s3): anonymous S3 client with an S3 retry table`.

### Task 8: Level II decoder — container and moments

**Files:** Create `internal/nexrad/archive2/{volume.go, messages.go, decode.go}` + tests

**Interfaces — Produces:** `archive2.Decode(ctx context.Context, raw []byte) (*Volume, error)` (gzip or raw archive/chunk bytes); `type Volume struct{ VCP int; FixedAngles []float64 (Message 5 cut list, degrees); Sweeps []Sweep; Lat, Lon float64; Start time.Time }`; `type Sweep struct{ ElevationNumber int; Radials []Radial }`; `type Radial struct{ Azimuth, Elevation float64; Time time.Time; REF, VEL, RHO *Moment }`; `type Moment struct{ Gates int; FirstGateM, GateSpacingM float64; Values []float32 (NaN for codes 0,1) }`. Errors: `*scan.Error{Code: DecodeFailed, Detail: "could not read Level II volume"}` for any structural failure.

- [ ] **Step 1: Tests**: `TestDecodeKATXMatchesPyART` (for every sweep: radial count equals Py-ART's per-sweep count — 720 for sweeps 0–7, 360 for 8–13; sweep 6's REF and RHO equal `testdata/reference/katx/{ref,rho}.f32.gz` bit for bit, NaN positions equal; azimuths equal `az.f64` as float32); `TestDecodeDates` (volume start 2026-05-01T18:09:41Z, not 05-02); `TestFixedAnglesFromMessage5` (KATX: `[0.48 0.48 0.88 0.88 1.32 1.32 0.48 0.48 1.8 2.42 3.12 4.0 5.1 6.42]` rounded to 0.01); `TestDecodeStormAndProgress` (`l2-storm`, `l2-progress` selected-sweep REF equal their references); `TestTruncatedInputErrors` (every prefix length of `smoke_l2.bin` in steps of 997 bytes returns an error or a valid volume, never panics); `FuzzDecode` seeded with the four L2 fixtures.
- [ ] **Step 2–4:** fail, implement (ICD 2620002; bwiggs' `archive2` as MIT reference — keep its notice in any file that copies code), pass; `go test -fuzz FuzzDecode -fuzztime 30s ./internal/nexrad/archive2/` — Expected: PASS.
- [ ] **Step 5: Commit** `feat(archive2): Level II decoder`.

### Task 9: Level II decoder — sweep selection, early stop, parallel unpacking
Kind: rewrite

**Files:**
- Create: `internal/nexrad/archive2/select.go`, `internal/nexrad/archive2/select_test.go`
- Modify: `internal/nexrad/archive2/decode.go`

**Interfaces — Produces:** `archive2.DecodeLowest(ctx context.Context, raw []byte) (*Selected, error)`; `type Selected struct{ VCP int; SweepIndex int; FixedAngle float64; Radials []Radial; Lat, Lon float64; Start time.Time }`. Selection per design §6.3 (`select_sweep`, tolerance 0.15°). LDM records decompressed concurrently (`errgroup`, `runtime.GOMAXPROCS(0)` in flight) and consumed in order; decoding stops after the last candidate sweep ends or the data ends. Missing VCP → `DecodeFailed` "volume header carries no VCP".

- [ ] **Step 1: Tests**: `TestSelectSweepKATX` (index 6: the last surveillance cut; sweep 7 is a Doppler cut and must not win); `TestDecodeLowestEqualsFullDecode` (for all four L2 fixtures, `DecodeLowest` radials equal the full `Decode`'s selected sweep); `TestDecodePartialSweep` (`ktlx-smoke`: 120 radials, sweep 0, `geo.Spans360` false); `TestEarlyStopReadsFewerRecords` (on `katx`, a counting hook on record decompression shows fewer records than the full decode); `BenchmarkDecodeLowestKATX`.
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(archive2): lowest-sweep selection with early stop`.

### Task 10: Level III decoder

**Files:** Create `internal/nexrad/nids/{product.go, packet16.go}` + tests

**Interfaces — Produces:** `nids.Decode(raw []byte) (*Product, error)`; `type Product struct{ Code int; Lat, Lon float64; ScanTime time.Time; Elevation float64; VCP int; Radials []Radial; GateSpacingM float64; NGates int }`; `type Radial struct{ Start, Delta float64; Values []float32 }`. Spacing: code 153 → 250 m; code 94 → 1000 m; any other code → `DecodeFailed` "unsupported product". Compression: bzip2 per the product description block; uncompressed accepted.

- [ ] **Step 1: Tests**: `TestDecodeN0BMatchesPyART` (`tlx-n0b`: 720 radials × 1840 gates; values, NaN positions, starts, scan time 2026-07-20T16:30:55Z, elevation 0.5 equal the reference; spacing 250, not 249.75); `TestDecodeN0QMatchesPyART` (`n0q-2022`, spacing 1000); `TestUnsupportedProductCode`; `TestTruncatedInputErrors`; `FuzzDecode` (seeds: both fixtures).
- [ ] **Step 2–5:** fail, implement (ICD 2620001; the spike `exp2-l3/l3/l3.go` is reading material), pass, commit `feat(nids): Level III decoder for N0B and N0Q`.

### Task 11: Level II discovery search

**Files:** Create `internal/source/level2/discover.go` + `discover_test.go`, `listing_test.go` (fixture loader and the old fan-out oracle)

**Interfaces — Consumes:** `s3.Client.List`. **Produces:** `type Lister interface{ List(ctx, prefix, delimiter string) ([]s3.Object, []string, error) }` (declared here, consumer side); `level2.Latest(ctx context.Context, l Lister, site radar.Site, now time.Time) (*scan.ScanRef, Fallback, error)` with `type Fallback string` (`""`, `"rotation"`, `"stale"`); nil ref → no scan.

Algorithm: design §6.2 steps 1–6 exactly (32 samples at `⌊k·|I|/32⌋`; empty sampled slot dropped; last tie wins; exactly one circular descent at `s_i→s_{i+1}` else fallback `rotation`; header-only walk-back in batches of 32; freshness guard 20 min → fallback `stale`). `ScanRef` fields as `level2.py:_ref_for` (identity = winning stamp; scan time parsed from it in UTC; uploaded_at = max LastModified; complete = any `-E`; locator = winning keys sorted).

- [ ] **Step 1: Test helpers**: `loadListing(t, site) fakeLister` serving the recorded listing (Task 3) as `List` responses, counting calls; `oldFanOut(l, site) *scan.ScanRef` = a direct port of `level2.py:history(…, 1)` over every slot.
- [ ] **Step 2: Tests**: `TestLatestEqualsFanOutAllSites` (for all 163 sites: `Latest` == `oldFanOut`, `now` = the listing's capture time; calls ≤ 1 + 64 + 32 except where `Fallback != ""`); synthetic table `TestLatestSynthetic` with rows: `full_ring_999`, `head_mid_run`, `head_999_next_1`, `slot_mid_overwrite`, `header_only_newest`, `header_only_newest_and_predecessor` (returns newest − 2), `two_runs_both_sampled` (returns the newest), `short_newer_run_between_samples` (Fallback `stale`, returns the newer), `empty_sampled_slot` (no fallback), `lexical_prefixes_and_query_prefix` (prefix list in S3's lexical order incl. `KTLX/` itself); each row asserts the returned identity and the `Fallback`.
- [ ] **Step 3–5:** fail, implement, pass; `BenchmarkLatestPAIH` on the recorded listing.
- [ ] **Step 6: Commit** `feat(level2): sampled ring search with rotation and freshness guards`.

### Task 12: Level II source — History, download, decode

**Files:** Create `internal/source/level2/{history.go, source.go}` + tests

**Interfaces — Produces:** `level2.Source` with `Name() string` = `"l2"`, `Products() []string` = `["base_reflectivity"]`, `DefaultProduct()`; `Latest(ctx, site radar.Site, product string) (*scan.ScanRef, error)` (unknown product → `Unsupported` "product %q is not a Level II product", before any S3 call); `History(ctx, site, product, n int) ([]scan.ScanRef, error)` (design §6.2; oldest first; after a fallback, ranks the full listing); `Download(ctx, ref) ([]byte, error)` (chunks fetched 32 at a time, concatenated in locator order); `Decode(ctx, raw, ref) (*scan.DecodedScan, error)` (via `archive2.DecodeLowest`; sweep time = first radial's time; fills every `DecodedScan` field).

- [ ] **Step 1: Tests**: `TestHistoryEqualsFanOut` (5 volumes, all 163 sites, recorded listing); `TestHistoryAfterFallbackRanksFullListing` (two-run synthetic); `TestUnknownProductMakesNoS3Call`; `TestDecodeFillsScan` (`katx`: ElevationDeg 0.48 (fixed angle), VCP 35, NRays 720, scan time = sweep 6's first radial); `TestDownloadOrder` (fake client returns chunks; output = concatenation in key order).
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(level2): history, download and decode`.

### Task 13: Level III source

**Files:** Create `internal/source/level3/source.go` + tests

**Interfaces — Produces:** same method set as Task 12 with `Name() == "l3"`, products `["N0B","N0Q"]`, default `N0B`; `Latest`/`History` port `level3.py` (`_history_for`, key layout `{CODE}_{PRODUCT}_{YYYY_MM_DD_HH_MM_SS}`, scan time from the key) **without** the N0B→N0Q fallback (`RequestedProduct == Product` always); `Decode` via `nids.Decode`.

- [ ] **Step 1: Tests**: port `service/tests/test_level3.py` cases except the fallback ones; `TestNoFallbackToN0Q` (no N0B keys, N0Q keys present → nil ref, one LIST only); `TestDecodeFillsScanN0Q` (spacing 1000, first gate 0).
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(level3): Level III source without the N0Q fallback`.

### Task 14: Clutter mask

**Files:** Create `internal/clutter/{mask.go, despeckle.go}` + tests

**Interfaces — Produces:** `clutter.Mask(d *scan.DecodedScan, minDBZ, minRHO float64, despeckle int, enabled bool) []bool` (rays×gates, true = excluded; design §6.6: 8-connectivity labelling over rays×gates, seam joined only when `d.Spans360()`).

- [ ] **Step 1: Tests**: `TestMaskMatchesPyART` (for every reference id: PNG floor (15.0, 0.85, 10) equals `mask_png.u8.gz`; GeoJSON floor (20.0, 0.85, 10) equals `mask_geojson.u8.gz`; mismatching gates listed on failure); `TestDisabledMasksOnlyInvalid`; `TestSeamJoinedOnlyFor360` (a 3-gate feature split across the seam survives with size 4 on a 360° synthetic sweep and is removed on a 350° one); `BenchmarkMaskStorm`.
- [ ] **Step 2–5:** fail, implement (Py-ART 2.2.5 `correct/despeckle.py`, BSD-3, as reference), pass, commit `feat(clutter): Py-ART-identical clutter mask`.

### Task 15: Colours and range clip

**Files:** Create `internal/render/{colors.go, rangeclip.go}` + tests (uses `nwsref_table.go` from Task 3)

**Interfaces — Produces:** `render.ColorFor(v, vmin, vmax float64) color.RGBA` (index `int((v−vmin)/(vmax−vmin)×256)` clamped to [0,255]); `render.BandFill(lower, upper, vmin, vmax float64) string` (`#rrggbb` of `ColorFor((lower+upper)/2)`); `render.ClipToRange(d *scan.DecodedScan, limitKM float64)` (port `rangeclip.py`: drops gates beyond the limit).

- [ ] **Step 1: Tests**: `TestColorForMatchesMatplotlib` (v = 5, 20, 37.5, 75, 80, NaN-free table rows from the reference GeoJSON's `fill` colours for bands 20–25 … 70–75 equal `BandFill`); `TestClipToRange` (port `test_rangeclip.py`).
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(render): NWSRef colours and range clip`.

### Task 16: Payload cache

**Files:** Create `internal/cache/cache.go` + test

**Interfaces — Produces:** `cache.New(maxBytes int64, maxEntries int) *Cache`; `(*Cache) Get(key string) (Entry, bool)`; `(*Cache) Set(key string, e Entry)`; `(*Cache) Bytes() int64`, `Len() int`; `type Entry struct{ Payload []byte; Metadata scan.Metadata; MediaType string }`.

- [ ] **Step 1: Tests**: port every case of `service/tests/test_cache.py` (incl. oversize entry is a no-op that keeps the existing entry; LRU order; byte and entry bounds; concurrent use under `-race`).
- [ ] **Step 2–5:** fail, implement (stdlib `container/list` + map + mutex), pass, commit `feat(cache): byte-bounded LRU`.

### Task 17: Render queue

**Files:** Create `internal/queue/queue.go` + test

**Interfaces — Produces:** `queue.New(workers, depth int, timeout time.Duration) *Queue`; `(*Queue) Admit(ctx context.Context) (release func(), err error)` (on-demand mode: `TryAcquire` capacity → `*scan.Error{QueueFull, "render queue is saturated"}`; then worker `Acquire` with `timeout` → `{QueueFull, "no render worker became available in time"}`); `(*Queue) AdmitIdle() (release func(), ok bool)` (pre-render mode, design §6.11: `TryAcquire(capacity)`, `Release(capacity−1)`, `TryAcquire(1)` worker); `SaturatedSince() (time.Time, bool)`, `UnsaturatedSince() (time.Time, bool)`, `Depth() int`, `Busy() int`, `Capacity() int`.

- [ ] **Step 1: Tests**: port every case of `service/tests/test_renderqueue.py` and `test_readiness_queue.py`'s queue marks; `TestAdmitIdleOnlyWhenEmpty` (one admitted on-demand → `AdmitIdle` false; none → true and holds 1 capacity + 1 worker); `TestAdmitIdleDoesNotBlockOnDemand` (workers 4: after `AdmitIdle`, 3 on-demand admits succeed at once).
- [ ] **Step 2–5:** fail, implement with `golang.org/x/sync/semaphore`, pass, commit `feat(queue): semaphore admission with an idle-only mode`.

### Task 18: Basemap data

**Files:** Create `internal/basemap/gen/main.go` (+ `gen_test.go`), `internal/basemap/{basemap.go, generate.go}` (`//go:generate go run ./gen`), `internal/basemap/data/*` (generated, committed), `NOTICE` (Natural Earth: public domain statement)

**Interfaces — Produces:** `basemap.Load() (*Data, error)` (decodes the embedded data once; `sync.OnceValues`); `type Data struct{ Land, Lakes, LakesNA [][]Ring; Counties, States, Coastline, Borders []Line; Interstates, Secondary []Line; Places []Place }` (`Ring`/`Line` = `[][2]float64` lon/lat; `Place{Name string; Lon, Lat float64; ScaleRank int}`); `basemap.Covered(lon, lat float64) bool` (the two boxes of design §6.7.2).

Generator: downloads the Natural Earth v5.1.2 zips for the nine layers of design §6.7.2 from the `nvkelso/natural-earth-vector` release, verifies a sha256 per zip recorded in `gen/sources.go` (the builder downloads once, computes and commits the hashes), reads SHP/DBF (pure-Go reader: pick a maintained permissively licensed one, or write a ~150-line reader for polygon/polyline/point + DBF strings/numbers; record which), filters roads to the four types and places to name/scalerank, clips to the two boxes, writes compact little-endian binary files with a format version header, gzipped.

- [ ] **Step 1: Tests**: `TestGenRejectsBadHash` (generator with a wrong hash fails); `TestLoadEmbedded` (land has ≥ 1 ring covering KATX's lon/lat (point-in-polygon true for Seattle 47.61,−122.33 and false for 47.5,−124.5 in the Pacific); states ≥ 49; places include `Seattle` and `Oklahoma City`); `TestCovered` (Guam 13.45,144.8 true; 0,0 false); record the committed size in the test log (`t.Logf`).
- [ ] **Step 2–4:** fail, implement, run `go generate ./internal/basemap/`, pass. If `du -sh internal/basemap/data` > 50 MB, add Douglas-Peucker at 1 px of a 50 km view (≈ 50 m) in the generator and record it.
- [ ] **Step 5: Commit** `feat(basemap): embedded Natural Earth layers`.

### Task 19: PNG renderer — frame, radar layer, colour bar, footer
Kind: rewrite

**Files:**
- Create: `internal/render/png/{render.go, radar.go, furniture.go, fonts.go}` + tests; `internal/render/png/fonts/{DejaVuSans.ttf, DejaVuSans-Bold.ttf, LICENSE}` (the TTFs from `service/.venv/lib/python3.12/site-packages/matplotlib/mpl-data/fonts/ttf/`, the licence text from the DejaVu project)
- Modify: `NOTICE` (add the Bitstream Vera licence and the FreeType licence for `github.com/golang/freetype`)

**Interfaces — Consumes:** `scan.DecodedScan`, mask from Task 14, `geo`, `render.ColorFor`, `basemap` (Task 18, for the water/land fill only in this task). **Produces:** `png.New(style Style) *Renderer`; `type Style` = the `RENDER_*` fields of `config.Config`; `(*Renderer) Render(ctx, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) (payload []byte, bbox []float64, err error)`; `Name() == "png"`, `MediaType() == "image/png"`, `AcceptsViewOptions() == true`, `AcceptsMinDBZ() == false`.

Layout and draw order per design §6.7 (this task: water background, land fill, lake fills, radar layer, frame, colour bar, footer; Task 20 adds the rest). Radar layer by inverse projection per pixel with the 0.01° azimuth table marking uncovered bins as no data. Fonts parsed once (`sync.OnceValues`); faces created per render. `bbox` = finite gates before the mask (`png.py:299-320`).

- [ ] **Step 1: Tests**: `TestRenderSizes` (port `test_png.py` size cases: width exact, height = map + strips per toggles); `TestRegistration` (the pixel of the radar site via `LCC.Forward` equals the pixel the radar layer computes for range 0 within 1 px, for `katx` and `tlx-n0b`); `TestRadarLayerPartialSweepPaintsOnlySector` (`ktlx-smoke`: no painted pixel whose azimuth from the radar is outside 153.2°–212.7° ± 1°); `TestTrueSizeGates` (a synthetic sweep with one valid gate paints only pixels whose centres fall in that gate's polygon); `TestFooterLines` (port `scan_lines` cases); `TestConcurrentRendersRace` (4 goroutines render `tlx-n0b` concurrently under `-race`); `BenchmarkRenderTLX`.
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(png): frame, radar layer, colour bar and footer`.

### Task 20: PNG renderer — basemap lines, markers, labels, toggles, goldens
Kind: rewrite

**Files:**
- Create: `internal/render/png/{layers.go, labels.go}` + tests; `internal/render/png/testdata/golden/{katx,tlx-n0b,l2-storm}.png`
- Modify: `internal/render/png/render.go`
- Modify: `internal/render/png/furniture.go`

Adds: counties, states, coastline, borders, lake outlines, roads (colours and widths of `basemap.py`/`png.py`), city dots and peaks (`_PEAKS_BY_STATION` for KATX), radar marker, 20 km true-distance scale bar, north arrow, greedy 8-position labels with obstacles (design §6.7), `RENDER_DECONFLICT_LABELS=false` places at default positions, every `RENDER_SHOW_*` toggle. Lines densified at 0.05°. Text drawn after the map clip is released. `(*Renderer) LabelsDropped() int64` (counter, read by metrics).

- [ ] **Step 1: Tests**: `TestNoOverlappingLabels` (`katx`, `tlx-n0b`, `l2-storm`: 0 overlapping label boxes; `katx` places all 13 cities and 4 peaks); `TestDeconflictOff` (labels at default offsets); `TestToggles` (each `RENDER_SHOW_*` false removes its layer: the golden-diff pixel count in that layer's colour drops to 0); `TestDrawOrderRadarAboveLakes` (a synthetic scan with echoes over Lake Washington paints radar colours there); `TestGolden` (renders equal `testdata/golden/*.png` within the recorded per-pixel tolerance; `-update` flag regenerates; goldens are generated only after `TestRegistration` passes; the version string is pinned to `test` in the footer); `BenchmarkRenderStorm`.
- [ ] **Step 2–4:** fail, implement, generate goldens with `-update`, pass.
- [ ] **Step 5: Commit** `feat(png): basemap lines, labels, furniture and goldens` (list the golden paths in the commit body for the owner's sign-off).

### Task 21: Isobands

**Files:** Create `internal/render/geojson/{isobands.go, assemble.go}` + tests

**Interfaces — Produces:** `geojson.Isobands(values []float32, nrays, ngates int, excluded []bool, levels []float64, wrap bool) []Band`; `type Band struct{ Lower, Upper float64; Polygons []Polygon }`; `type Polygon struct{ Outer Ring; Holes []Ring }`; `type Ring [][2]float64` in index space (ray, gate) — Task 22 maps to lon/lat.

Marching-squares isobands in polar index space; band membership `lower < v ≤ upper`, lowest band closed; values ≥ the top level in no band; excluded/NaN gates are no data; seam joined only when `wrap`; rings assembled into polygons, holes to the smallest containing shell, islands in holes as polygons (design §6.8). Written from the published algorithm; no code copied.

- [ ] **Step 1: Tests**: `TestBandMembershipBoundaries` (a grid of exactly 20, 25, 25.5 dBZ values: 25 is in 20–25, 25.5 in 25–30, 20 in 20–25 as the lowest band); `TestHoleAndIsland` (ring of 40 dBZ with a 10 dBZ hole containing a 40 dBZ island → one polygon with one hole + one island polygon); `TestIsobandsPartialSweepSeamOpen` (`wrap=false` on a sector: no ring touches both ray 0 and ray n−1); `TestSeamClosedWhenWrapped` (a band crossing north is one polygon); `TestRingsValid` (every ring closed, no self-intersection, on all reference scans); `BenchmarkIsobandsStorm`.
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(geojson): isobands in polar index space`.

### Task 22: GeoJSON renderer

**Files:** Create `internal/render/geojson/render.go` + tests

**Interfaces — Produces:** `geojson.New(cfg Config) *Renderer` (`Config{Levels []float64; Decimate int; MinDBZ float64; Vmin, Vmax float64}`); `Render(ctx, d, excluded, opts) (payload []byte, bbox []float64, err error)`; `Name() == "geojson"`, `MediaType() == "application/geo+json"`, `AcceptsViewOptions() == false`, `AcceptsMinDBZ() == true`.

Output contract per design §6.8 and `geojson.py`: feature properties and their formats as in `testdata/reference/*/python.geojson.gz`; `fill` = `render.BandFill`; coordinates 5 decimals; RFC 7946 winding; embedded `metadata` subset; empty collection contract; `bbox` after the mask.

- [ ] **Step 1: Tests**: `TestBandAreasWithinOnePercent` (for every reference id: each band's area, computed by projecting rings to a radar-centred azimuthal-equidistant plane on WGS84 via `geo.Inverse` distance/azimuth, is within 1% of `bands.json`; failures print the measured gap); `TestPropertiesMatchPython` (feature property names and value types equal the reference's); `TestWindingRFC7946`; `TestEmptyCollection` (port `test_geojson_edges.py` empty cases); `TestMetadataSubset` (port `test_metadata_contract.py`'s subset check); `BenchmarkRenderGeoJSONStorm`.
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(geojson): GeoJSON renderer`.

### Task 23: Metrics

**Files:** Create `internal/metrics/metrics.go` + test

**Interfaces — Produces:** `metrics.New() (*Instruments, http.Handler, error)`; `Instruments` methods `Request(source, format, outcome string)`, `RenderDuration(source, format string, d time.Duration)`, `Prewarm(site, source, format, outcome string)`, `DiscoveryDuration(source string, d time.Duration)`, `DiscoveryFallback(source, reason string)`; `RegisterObservables(dep func() map[string]bool, q *queue.Queue, c *cache.Cache, labelsDropped func() int64, publishedAge func() map[[3]string]float64) error`.

- [ ] **Step 1: Tests**: `TestExpositionNamesMatchPython` (serve one request through the instruments; the set of metric family names in the handler's output, minus the design §8 new ones, equals the set in `testdata/reference/metrics_python.txt`; differences are printed); `TestNewMetricsPresent` (the seven new names of design §8).
- [ ] **Step 2–5:** fail, implement (OTel SDK meter provider + Prometheus exporter, pinned), pass, commit `feat(metrics): OTel instruments with Python-compatible names`.

### Task 24: Pipeline

**Files:** Create `internal/pipeline/{interfaces.go, pipeline.go, flight.go}` + tests

**Interfaces — Consumes:** Tasks 4, 12, 13, 14, 15, 16, 17, 19, 22, 23. **Produces:**
- `type Source interface{ Name() string; Products() []string; DefaultProduct() string; Latest(ctx, radar.Site, string) (*scan.ScanRef, error); Download(ctx, scan.ScanRef) ([]byte, error); Decode(ctx, []byte, scan.ScanRef) (*scan.DecodedScan, error) }`; `type Renderer interface{ Name(), MediaType() string; AcceptsViewOptions(), AcceptsMinDBZ() bool; Render(ctx, *scan.DecodedScan, []bool, scan.RenderOptions) ([]byte, []float64, error) }`.
- `pipeline.New(cfg config.Config, sources map[string]Source, renderers map[string]Renderer, c *cache.Cache, q *queue.Queue, m *metrics.Instruments, root context.Context) *Pipeline`.
- `type Request struct{ Site, Source, Product, Format string; Opts scan.RenderOptions; SuppliedPNGParams []string; MinDBZ *float64 }`; `type Response struct{ Payload []byte; Metadata scan.Metadata; MediaType string; CacheHit bool }`.
- `(*Pipeline) Serve(ctx context.Context, r Request) (Response, error)` (on-demand mode).
- For Task 26: `(*Pipeline) Discover(ctx, src Source, site radar.Site, product string) (*scan.ScanRef, error)` (uncached, private); `(*Pipeline) KeyFor(ref scan.ScanRef, format string, opts scan.RenderOptions, minDBZ float64) string`; `(*Pipeline) Cached(key string) bool`; `(*Pipeline) InFlight(key string) bool`; `(*Pipeline) RenderIdle(ctx, ref scan.ScanRef, format string) (rendered bool, err error)` (pre-render mode via `queue.AdmitIdle`); `(*Pipeline) Publish(t config.Target, ref scan.ScanRef, confirmedAt time.Time)`; `(*Pipeline) Confirm(t config.Target, at time.Time)`; `(*Pipeline) PublishedAges() map[[3]string]float64`.

Behaviour: design §6.1 (validation order; view presets from `renderers/views.py`; discovery TTL + single-flight per (source, site, product), no-scan cached; published entry used for default-option requests on a watched target within the staleness bound of design §6.9; cache key per `_cache_key`; render single-flight with the waiter protocol, root-context flights, cancel only before a worker is held, cache re-check after admission; payload size check; metadata with `data_age_seconds` recomputed on hits; handler deadline is applied by the server, Task 25).

- [ ] **Step 1: Tests** (fake Source/Renderer with call counters and gates): port every case of `service/tests/test_service.py`; `TestSingleFlightLeaderDisconnect` (two callers same key, first cancels its ctx after admission; second gets the payload; renderer called once); `TestSingleFlightJoinAfterLastLeaves` (`-race`: last waiter leaves while a new caller arrives; the new caller never gets `context.Canceled`); `TestCancelBeforeWorkerOnly` (sole waiter leaves while queued → renderer not called; sole waiter leaves after the worker is held → render completes and the cache holds the key); `TestCacheRecheckAfterAdmission`; `TestPublishedEntryUsedWhenFresh` and `TestPublishedEntryIgnoredWhenStale` (bound per design §6.9 with 1 target = 180 s); `TestNonDefaultOptionsIgnorePublished`; `TestValidationOrder` (bad encoding/source/format reported before an unknown site; product validated before any discovery key is created).
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(pipeline): request pipeline with safe single-flight`.

### Task 25: HTTP API

**Files:** Create `internal/server/{server.go, errors.go, scan.go}` + tests

**Interfaces — Produces:** `server.New(p *pipeline.Pipeline, readiness http.Handler, cfg config.Config) http.Handler` — Huma v2 on `humago` with `GET /v1/scan/{site}`, `GET /health`, `GET /ready`; OpenAPI served at `/openapi.json` and Huma's docs page at `/docs` (decision 5); error overrides: no `$schema` in error bodies, validation failures → 400 `unsupported` with `invalid <field>: <msg>`, router 404/405 → envelope with `unsupported` and the router's status; handler context deadline `WriteTimeout − 5s` (50 s) → `queue_full` while waiting for admission, else `internal`. Query parameters, bounds and defaults exactly as `app.py:181-201`; raw and base64 encodings as `app.py:267-281`; `X-Radar-Metadata` on both; `/health` and `/ready` documents as `app.py:118-156`.

- [ ] **Step 1: Tests**: port every case of `service/tests/test_app.py`, `test_ready_route.py`, `test_matrix.py` (with fakes) and `test_metadata_contract.py`; `TestScanSiteForms`; `TestUnknownSiteMakesNoS3Call`; `TestHumaOverrides` (no `$schema` key; `width=10` → 400 `unsupported`; `/nope` → 404 envelope; `POST /health` → 405 envelope); `TestOpenAPIServed` (`/openapi.json` is OpenAPI 3.1 and lists `/v1/scan/{site}`); `TestRadarclientAgainstServer` (an `httptest` server with fake sources; `radarclient.New` → `PNG`, `GeoJSON`, base64 equivalence, a 400 decoded into `ErrUnsupported`); `TestDeadlineReturnsEnvelope`.
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(server): Huma API with the v1 contract`.

### Task 26: Pre-render poller

**Files:** Create `internal/prewarm/prewarm.go` + test

**Interfaces — Produces:** `prewarm.Run(ctx context.Context, p *pipeline.Pipeline, targets []config.Target, interval, minRerender time.Duration, m *metrics.Instruments, clock func() time.Time)` (returns when ctx is done).

Behaviour: design §6.9 cycle steps 1–5 exactly (one target at a time; confirm on every successful discovery; re-render rule including the partial-sweep exception and "last render start"; cached → publish; in flight → `outcome="in_flight"`; `RenderIdle` false → `skipped_busy`; no scan / error → nothing published; cycles never overlap).

- [ ] **Step 1: Tests** (fake pipeline surface via the Task 24 methods, fake clock): `TestPublishesAfterRender`; `TestUnchangedConfirmsWithoutRender`; `TestPartialSweepRerendersEveryCycle`; `TestThrottleAfterFullSweep` (no re-render before 120 s for a grown locator once the sweep spans 360°); `TestSkippedBusy`; `TestInFlightDefersPublish`; `TestOneTargetAtATime`; `TestStopsOnContextCancel`.
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(prewarm): pre-render poller that publishes discovery`.

### Task 27: Readiness and the `radar` binary

**Files:** Create `internal/readiness/{monitor.go, checks.go}`, `internal/readiness/smokedata/{smoke_l2.bin, smoke_l3.nids}` (copies of `testdata/fixtures/`), `cmd/radar/{main.go, serve.go, healthcheck.go, version.go}` + tests

**Interfaces — Produces:** `readiness.New(cfg, q, checks...) *Monitor` with `Start(ctx)`, `Snapshot()`, `Handler() http.Handler`; checks `sites_table`, `basemap_data`, `s3_l2`, `s3_l3`, `smoke_decode_l2`, `smoke_render`, `render_queue`, `bootstrap` (design §7; semantics of `readiness/*.py`). `cmd/radar` (cobra not needed: `os.Args[1]` dispatch for `healthcheck` and `version`; default serves): loads config with `config.Load(os.LookupEnv, cpuQuota())`, builds everything, starts the API server (`PORT`, timeouts 5/10/55/120 s) and admin server (`ADMIN_PORT`, `/metrics`, 5/10/10/120 s), readiness, prewarm (when targets), logs the startup footprint, sets `GOMEMLIMIT` handling per go-standards §9.3 (respect an env-provided value; otherwise 90% of the cgroup memory limit when one is set), warns when `RENDER_WORKERS=1` and `RENDER_QUEUE_TIMEOUT < 5s`, and shuts down per design §7 (not ready → drain `SHUTDOWN_DRAIN_SECONDS` → stop poller → `Shutdown` with `SHUTDOWN_TIMEOUT_SECONDS` → cancel the root context → exit).

- [ ] **Step 1: Tests**: port `test_readiness_checks.py`, `test_readiness_model.py`, `test_readiness_monitor.py`, `test_readiness_wiring.py` cases that apply (drop `pyart_import`, `mpl_configdir`, `cartopy_cache`); `TestShutdownSequence` (fake clock/listeners: readiness flips to 503 before the listener closes; in-flight request completes within the timeout); `TestHealthcheckSubcommand` (exit 0 against a live `/health`, 1 when down); `TestBlankEnvExitsNonZero` (`PORT=""` → exit status non-zero, message names `PORT`).
- [ ] **Step 2–5:** fail, implement, pass, commit `feat(cmd): radar binary with readiness and graceful shutdown`.

### Task 28: Image, smoke, viewer and `radar-frames`
Kind: rewrite

**Files:**
- Modify: `Dockerfile`
- Modify: `taskfile.yml`
- Modify: `.dockerignore`
- Create: `cmd/radar-frames/{main.go, frames.go}` + test

`tools/viewer/index.html` and `smoke.mjs` are not changed: `radar-frames` writes exactly the files `frames.py` writes. `taskfile.yml` gains `CONTAINER_CLI` (default `docker`); every container command uses `{{.CONTAINER_CLI}}`; in the pod the controller runs smoke with `CONTAINER_CLI=podman` (`CONTAINER_HOST` is set).

`Dockerfile`: replace with a Go multi-stage build (`golang:1.25` builder, `CGO_ENABLED=0`, `-trimpath`, `-ldflags "-s -w -X …buildinfo.Version=${RADAR_SERVICE_VERSION}"`) → `gcr.io/distroless/static-debian13:nonroot`, `NOTICE` copied, `HEALTHCHECK CMD ["/radar","healthcheck"]`, `EXPOSE 8080 9090`. `taskfile.yml`: `build` builds for the host platform (no `--platform linux/amd64`); `smoke:up` runs with `-p {{.PORT}}:8080 -p 9090:9090`; `smoke:wire` probes `/metrics` on 9090; `smoke:viewer` runs `go run ./cmd/radar-frames --from http://localhost:{{.PORT}} …` instead of `uv run … frames.py`; `viewer` runs `go run ./cmd/radar-frames --live --site {{.SITE}} --count N`. The Python service stays buildable from git history only; its smoke leg is replaced.

`cmd/radar-frames` (cobra): `--from <base-url>` fetches GeoJSON frames over HTTP for `--site` (site lookup via `radar.Lookup`); `--live --count N` uses `level2.Source.History` (declares its own `type historian interface{ History(...) }`); writes the files `tools/viewer/index.html` reads today (read `tools/viewer/frames.py` for names and format).

- [ ] **Step 1: Test**: `TestFramesFromHTTP` (`httptest` server serving two GeoJSON scans → the frame files written match `frames.py`'s format: same file names, same JSON keys).
- [ ] **Step 2–4:** fail, implement, pass.
- [ ] **Step 5: Run** `CONTAINER_CLI=podman task smoke` — Expected: all 11 checks print `ok`; then read `/tmp/smoke.png` and `tools/viewer/viewer-smoke.png` and describe them in the report.
- [ ] **Step 6: Commit** `feat(image): Go image, smoke and radar-frames`.

### Task 29: Performance gates
Kind: rewrite

**Files:**
- Create: `tools/reference/perf_python.py`, `cmd/radar-perf/main.go` (the `task perf` driver), `testdata/perf/{l2.bin, l3.nids, refs.json, baseline-<arch>.txt}`
- Modify: `taskfile.yml` (adds `perf`, `perf:python`, `perf:compare`, `perf:check`)

- [ ] **Step 1: Pin scans**: download one current L2 volume (complete) and one N0B product into `testdata/perf/` with their `ScanRef` JSON.
- [ ] **Step 2: `task perf`**: per source × format, 10 runs: discovery live (the Go search), download live, decode and render on the pinned bytes; prints a `benchstat`-format table and the architecture. **`task perf:python`**: the same through the Python service (`perf_python.py`, run with uv from `service/`), interleaved with `task perf` by a wrapper `task perf:compare` that alternates them 10 times and runs `benchstat`.
- [ ] **Step 3: Run** `task perf:compare` — Expected: for all four source × format pairs and every stage, Go is not significantly slower (p < 0.05 and > 5%) than Python; print and save the table to the report. If any stage is slower, `PLAN: BLOCKED` is **not** used: record a ruling with the numbers and continue (the owner decides at the final review; design §2 goal 2 is a gate for the cut-over, which is deferred).
- [ ] **Step 4: Benchmarks baseline**: `go test -run XXX -bench . -count 10 ./internal/... > testdata/perf/baseline-$(uname -m).txt`; `task perf:check` reruns and fails on a significant slowdown > 10% against the same-architecture baseline (prints a message when none exists).
- [ ] **Step 5: Commit** `perf: no-regression gates and benchmark baseline`.

---

## Deferred: cut-over (not part of the unattended run)

Design §11 item 7 runs only after the §2 cut-over gate (Task 29) passes and the owner has signed off on the golden images (Task 20). Both happen after this run, at the owner's review of the draft PR. It then deletes `service/`, the Python legs of `taskfile.yml`, `uv.lock`, the Python bits of `.dockerignore`, `tools/viewer/frames.py`, and updates `.claude/CLAUDE.md` and `docs/running-the-container.md`; `TestFixtureCopiesMatchPython` then skips. It is planned separately after sign-off.

## Parked gate findings

(none yet)
