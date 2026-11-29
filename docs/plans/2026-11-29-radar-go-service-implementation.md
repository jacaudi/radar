# radar in Go — Implementation Plan (revision 2, after plan-gate pass 1)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the Python radar service with a Go service in `cmd/radar` that serves the same `/v1/scan/{site}` contract faster, proven against references captured from the Python service.

**Architecture:** One pipeline (`internal/pipeline`) behind two triggers (HTTP on-demand, pre-render poller); sources (`internal/source/level2`, `level3`) over our own stdlib decoders (`internal/nexrad/archive2`, `nids`); renderers (`internal/render/png` on fogleman/gg, `internal/render/geojson` with our own isobands); a byte-bounded cache and a semaphore render queue; a Huma v2 HTTP layer. The Python service stays in the tree, untouched, until the deferred cut-over.

**Tech Stack:** Go 1.25, module `github.com/jacaudi/radar`; huma/v2 + humago; viper; golang.org/x/sync; fogleman/gg v1.3.0; OpenTelemetry metrics + Prometheus exporter; cobra (radar-frames, radar-perf); go tools govulncheck and benchstat; Python 3.12 + uv for reference capture only.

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

**Run contract** (owner, 2026-11-29):
- Integration: (b) push `feat/radar-go-service` and open a **draft** PR on `jacaudi/radar` with `gh`; title from the feature name; body from the design's objective plus the handoff summary without its security lines, keeping only the `security:` counts; no reviewers.
- Base branch `main`; direct push to `main`: never. Remote `git@github.com:jacaudi/radar.git`, forge `gh`, owned by the user.
- Branch `feat/radar-go-service`; worktree `/home/agent/projects/github/radar/.worktrees/feat/radar-go-service`.
- Sanctioned test command (owner): `UV_PYTHON=3.12 task ci`. As run in this pod, see **Commands** below (ledger ruling: the per-task gate is the Go leg plus Python lint; the full command runs at Tasks 3, 30 and before the final review).
- Sanctioned environment: host toolchain in the ODE pod (no `.devcontainer/`).
- New dependencies: only with a present requirement, pinned, named in the builder's report (allowed list in Global Constraints).
- Boundaries: 8 h wall clock; dispatch cap `6 × tasks + 12 + A/B files`; 2 h without a task completing.
- Agents: owner-approved stand-ins — general agents briefed to read and follow `~/.claude/agents/sr-go-engineer.md` (builders), `sr-eng-review.md` (critics, gates), `fw-drift-check.md`, `fw-security-audit.md`, `fw-security-hunter.md`; an OpenChamber 30-minute timer wait replaces `/loop`.
- Task 1 makes `task ci` green: otel → v1.47.0, go-tricorder's findings fixed in code, `bin/custom-gcl` built from `~/projects/github/go-tricorder` through an untracked local override; the committed `.custom-gcl.yml` stays as is.
- Design approved at revision 3 without a third gate pass. Cut-over deferred (end of plan).

## Commands

Every builder runs these from the worktree root.

- **GATE** (per task): `export MISE_GOLANGCI_LINT_VERSION=2.15.0 UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python; task go:ci && task py:lint` — Expected: exit 0, output contains `0 issues.` and `No vulnerabilities found.`
- **FULL** (Tasks 3, 30, and before the final review): the same exports, then `task ci` — Expected: exit 0, `397 passed` (or more) in the pytest summary, `0 issues.`
- **PKG** (a task's own package): `CGO_ENABLED=1 go test -race -count=1 ./internal/<pkg>/...`
- One heavy job at a time: never run GATE, FULL or a fuzz run concurrently with another.

## Global Constraints

- Follow `~/.config/reference/go-standards.md`; `bin/custom-gcl run` reports `0 issues.` on every task. Never edit `.golangci.yml` or `.custom-gcl.yml` to quiet a finding; a `//nolint:<linter> // <reason>` needs a specific reason. Known rules to respect: library code logs nothing above `slog.Debug` (`libloglevel`, forbidigo) — return information on errors and log in `cmd/`; `flag` is banned (depguard) — tests use environment variables, e.g. `RADAR_UPDATE_GOLDEN=1`; `runtime.NumCPU` is banned — use `runtime.GOMAXPROCS(0)`; one-method interfaces are named with -er (`ifacename`); package-level variables only in `cmd/` (`gochecknoglobals`) — use `sync.OnceValue(s)` funcs or constants elsewhere; every `package main` declares `version`, `commit` and `date` variables (`versionvars`, go-standards §9.2) set by `-ldflags "-X main.version=… -X main.commit=… -X main.date=…"`; generated files start with `// Code generated by <tool>; DO NOT EDIT.`
- Module `github.com/jacaudi/radar`, `go 1.25.0`. New code under `cmd/` and `internal/`; the root package gains only `Site` and `Lookup` (Task 4).
- `CGO_ENABLED=0` for builds; tests run with `-race`.
- Allowed new direct dependencies (latest release on the day added unless pinned here): `github.com/danielgtaylor/huma/v2`, `github.com/spf13/viper`, `golang.org/x/sync`, `github.com/fogleman/gg` **v1.3.0**, `go.opentelemetry.io/otel/sdk/metric`, `go.opentelemetry.io/otel/exporters/prometheus`, `github.com/prometheus/client_golang`, `github.com/spf13/cobra`; go tools (`go get -tool`) `golang.org/x/vuln/cmd/govulncheck` and `golang.org/x/perf/cmd/benchstat`. Nothing else without a ledger ruling. No AWS SDK, no cgo, no PROJ, no shapefile library.
- Decoders, the S3 XML parser, the env parsers and the basemap data reader never panic on input; each has a `Fuzz` target seeded from fixtures.
- Errors cross HTTP only as the six codes: `unknown_site` 400, `unsupported` 400, `no_recent_scan` 404, `decode_failed` 502, `queue_full` 503 (+ `Retry-After: 2`), `internal` 500; body `{"error":"<code>","detail":"<text>"}`. No bucket name, key, region or URL in any detail.
- `X-Radar-Metadata` and the base64 `metadata` member are **JSON-equal** to `model.py` `Metadata.to_dict` (same keys in the same order, same values; `scan_time` formatted `2006-01-02T15:04:05Z`, no fractional seconds; `bbox` `null` when absent). Byte equality with Python's float repr (`0.0`) is not required (ledger ruling: Go's `encoding/json` writes `0`; every consumer parses JSON).
- The service version is a string from `cmd/radar`'s `version` variable, passed explicitly to the pipeline, PNG renderer (footer), readiness and server. Default `development`.
- Every env var of `service/src/radar_service/config.py` and `renderers/style.py` keeps its name, default and validation (design §10).
- `GO_PKGS` / `GO_FMT_PATHS` in `.taskfiles/go.yml` list only directories that exist; Task 29 adds `./cmd/...` / `cmd` when it creates `cmd/`.
- Python only through uv from `service/` with `UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python`; geometric reference scripts run with `uv run --frozen --with pyproj==3.7.1` and assert `pyproj.__version__ == "3.7.1"`. Scripts under `tools/` pass `task py:lint`.
- Commits: conventional subject, signed (the pod's `~/.gitconfig-github`), trailer `Co-Authored-By: <session model> <noreply@anthropic.com>`, no session URLs. Never push to `main`.
- Reference reading only, never copied without a TDD rewrite: the spikes in `/home/agent/projects/github/radar/research_notes/Go libraries for radar migration/spikes/`; Py-ART 2.2.5 in `service/.venv/lib/python3.12/site-packages/pyart/` (BSD-3); `bwiggs/go-nexrad` (MIT; keep its notice in a file that copies code). `skysparq/grid-to-isobands`: approach only, nothing copied.
- **Parity misses are rulings, not stops.** When a parity test (Tasks 14, 22) still fails after the task's two fix rounds, the controller records `Ruling:` with the measured gaps, and the test's tolerance table gains that case at measured gap + 0.5 percentage points with a comment citing the ruling; the owner reviews it at the PR.

## Review Focus

1. **An in-progress Level II volume with a partial lowest sweep**: a sector of data, nothing painted outside it, no seam joining its edges. Tests: Task 9 `TestDecodePartialSweep`, Task 19 `TestRadarLayerPartialSweepPaintsOnlySector`, Task 21 `TestIsobandsPartialSweepSeamOpen`.
2. **A site written `tlx`, `TLX`, `KTLX`, ` ktlx `, or unknown**: the same scan for the first four; `unknown_site` before any S3 call for the last. Tests: Task 26 `TestScanSiteForms`, `TestUnknownSiteMakesNoS3Call`.
3. **Two identical concurrent requests where the first client disconnects**: the second gets its image; one render. Tests: Task 25 `TestSingleFlightLeaderDisconnect`, `TestSingleFlightJoinAfterLastLeaves`.
4. **An env value that is blank, whitespace, hex or `yes`**: blank, whitespace and hex refuse to start, naming the variable; `yes` is true. Tests: Task 5 `TestBlankGuard`, `TestParsersMatchPython`; Task 29 `TestBadEnvExitsNonZero` (`PORT=""`, `PORT=0x10`).
5. **S3 answering 503 SlowDown then succeeding, or failing for good**: success after a retry; a persistent failure is `internal` without bucket or key. Tests: Task 7 `TestRetriesSlowDown`, `TestPersistentFailureIsInternalWithoutLeak`.

## File structure

```
cmd/radar/                main.go (version vars, dispatch), serve.go, healthcheck.go, memlimit.go
cmd/radar-frames/         main.go, frames.go
cmd/radar-perf/           main.go, fetch.go, measure.go, turnover.go
internal/scan/            types.go
internal/config/          guard.go, parse.go, config.go
internal/geo/             edges.go, geodesic.go, lcc.go, beam.go
internal/s3/              client.go, list.go
internal/httpretry/       transport.go (+ Attempts hook, IsSchemeMismatch)
internal/nexrad/archive2/ volume.go, messages.go, decode.go, select.go
internal/nexrad/nids/     product.go, packet16.go
internal/source/level2/   discover.go, history.go, source.go
internal/source/level3/   source.go
internal/clutter/         mask.go, despeckle.go
internal/render/          colors.go, rangeclip.go, nwsref_table.go (generated), gen/main.go
internal/basemap/         basemap.go, generate.go, data/ (generated, committed), gen/
internal/render/png/      render.go, radar.go, furniture.go, fonts.go, layers.go, labels.go, fonts/
internal/render/geojson/  isobands.go, assemble.go, render.go
internal/cache/           cache.go
internal/queue/           queue.go
internal/pipeline/        interfaces.go, pipeline.go, discovery.go, flight.go
internal/metrics/         metrics.go
internal/readiness/       monitor.go, checks.go, smokedata/
internal/server/          server.go, errors.go, scan.go
internal/prewarm/         prewarm.go
tools/reference/          capture_fixtures.py, capture_listing.py, references.py, perf_python.py, README.md
testdata/fixtures/        KATX_test.ar2v.gz, smoke_l2.bin, smoke_l3.nids, l2_storm.bin, l2_progress.bin, n0q_2022.nids, metadata_envelope.json, PROVENANCE.md
testdata/reference/       <id>/... , lcc_grid.f64.gz, nwsref.json, metrics_python.txt, python_png/
testdata/discovery/       listing-<YYYYMMDD>.json.gz
testdata/perf/            l2.bin, l3.nids, refs.json, baseline-<arch>.txt
NOTICE
```

Reference ids (Task 3 writes, later tasks read): `katx` (KATX_test.ar2v.gz), `ktlx-smoke` (smoke_l2.bin), `l2-storm`, `l2-progress`, `tlx-n0b` (smoke_l3.nids), `n0q-2022`.

---

### Task 1: Make `task ci` green on the host
Kind: rewrite

**Files:**
- Modify: `.taskfiles/go.yml`
- Modify: `.gitignore`
- Modify: `go.mod`
- Modify: `go.sum`
- Modify: `sites_test.go`
- Modify: `radarclient/client.go`
- Modify: `radarclient/options.go`
- Modify: `radarclient/client_test.go`
- Modify: `radarclient/options_test.go`
- Modify: `radarclient/vet_test.go`
- Modify: `internal/httpretry/transport.go`
- Modify: `internal/httpretry/transport_test.go`
- and any other `.go` file Step 2's lint output names (list them in the report).

- [ ] **Step 1: Local lint override.** In `.taskfiles/go.yml` `gcl:build`: when `.custom-gcl.local.yml` exists, copy it to a new temp dir as `.custom-gcl.yml`, set its `destination:` to the absolute path of the repo's `bin/`, run `golangci-lint custom` there, and remove the temp dir; otherwise run as today. Add `.custom-gcl.local.yml` to the task's `sources:` and to `.gitignore`. In `vuln`, replace the installed-binary check with `go tool govulncheck {{.GO_PKGS}}`. Leave `GO_PKGS` and `GO_FMT_PATHS` unchanged. Create the untracked `.custom-gcl.local.yml` = `.custom-gcl.yml` with `path: /home/agent/projects/github/go-tricorder`.
- [ ] **Step 2: Run** `MISE_GOLANGCI_LINT_VERSION=2.15.0 task go:gcl:build && bin/custom-gcl run . ./radarclient/... ./internal/... | tail -3` — Expected: the build succeeds and prints a findings count (≈118; record the list).
- [ ] **Step 3: Dependencies.** `go get go.opentelemetry.io/otel/trace@v1.47.0 go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp@latest && go get -tool golang.org/x/vuln/cmd/govulncheck@latest && go mod tidy`.
- [ ] **Step 4: Fix every finding in code**, keeping test assertions unchanged: subtest names in snake_case; `gotwant`, `errstrcmp`, `rawstring`, `printfstyle`, `linebreak`, `golife`, `newval`, `ifassign`, `fatalloop`, `emptyslice`, `cmpor` per each message; `xtestfunc` by moving `TestMixingOptionFamiliesIsACompileError` into package `radarclient`. The two `ifacename` findings (`PNGOption`, `GeoJSONOption`, `radarclient/options.go`) are public API: each declaration gets `//nolint:tricorder // ifacename: exported option interface is public radarclient API; a rename breaks consumers`.
- [ ] **Step 5: Run** GATE — Expected: exit 0, `0 issues.`, `No vulnerabilities found.`
- [ ] **Step 6: Commit** `chore(ci): build the lint plugin from a local checkout, bump otel, clear tricorder findings`.

### Task 2: Copy fixtures into `testdata/`, create `NOTICE`
Kind: refactor

**Files:**
- Create: `testdata/fixtures/KATX_test.ar2v.gz`, `testdata/fixtures/smoke_l2.bin`, `testdata/fixtures/smoke_l3.nids`, `testdata/fixtures/metadata_envelope.json` (byte copies of `service/tests/fixtures/KATX_test.ar2v.gz`, `service/src/radar_service/fixtures/smoke_l2.bin`, `service/src/radar_service/fixtures/smoke_l3.nids`, `service/tests/fixtures/metadata_envelope.json`); `testdata/fixtures/PROVENANCE.md` (the text of `service/src/radar_service/fixtures/PROVENANCE.md` followed by `service/tests/fixtures/README.md`); `NOTICE` (a header line `radar includes or derives from the following third-party works.`, then Py-ART 2.2.5's BSD-3-Clause licence text from `service/.venv/lib/python3.12/site-packages/arm_pyart-2.2.5.dist-info/` with the line `Algorithms ported from Py-ART: sweep selection, gate-edge interpolation, the beam model, clutter filtering and despeckling.`); `fixtures_test.go` (root package `radar`)
- Modify: `radarclient/contract_test.go`

- [ ] **Step 1: Test** `TestFixtureCopiesMatchPython`: for each of the four copies, `sha256` equals that of its Python original; `t.Skip("service/ removed")` when the original does not exist.
- [ ] **Step 2: Run** `go test -run TestFixtureCopiesMatchPython .` — Expected: FAIL (`no such file or directory`).
- [ ] **Step 3:** Copy the files; in `radarclient/contract_test.go` line 14 change the path to `../testdata/fixtures/metadata_envelope.json`; write `NOTICE`.
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `test: copy the shared fixtures into testdata`.

### Task 3: Capture new fixtures and Python references
Kind: rewrite

**Files:**
- Create: `tools/reference/README.md`, `tools/reference/capture_fixtures.py`, `tools/reference/capture_listing.py`, `tools/reference/references.py`
- Create (outputs, committed): `testdata/fixtures/l2_storm.bin`, `testdata/fixtures/l2_progress.bin`, `testdata/fixtures/n0q_2022.nids`, `testdata/discovery/listing-<YYYYMMDD>.json.gz`, `testdata/reference/<id>/…`, `testdata/reference/lcc_grid.f64.gz`, `testdata/reference/nwsref.json`, `testdata/reference/metrics_python.txt`, `testdata/reference/python_png/{katx,tlx-n0b,l2-storm}.png`
- Modify: `testdata/fixtures/PROVENANCE.md`

Scripts are reference tooling (no TDD; each run's output is checked below). Run each from `service/` as `UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python uv run --frozen --with pyproj==3.7.1 python -I ../tools/reference/<script>.py <args>`; each asserts the pyproj version first.

**Clipping rule:** `ref`/`rho`/`az`/`el`/`range` files are the decoded selected sweep **before** the range clip. Masks, `python.geojson.gz`, `bands.json` and the Python PNGs are computed **after** `clip_to_range(scan, 230.0)`, as `service.py:150-157` does.

- [ ] **Step 1: `capture_fixtures.py`**, three modes (boto3 unsigned; the service's own `Level2Source`/`Level3Source`):
  - `storm`: for every site in `../sites.json`, 8 sites at a time (`ThreadPoolExecutor(8)`), `Level2Source.history(site, "base_reflectivity", 3)`, keep the newest ref with `complete=True` (skip the site if none); decode it, `clip_to_range(scan, 230.0)`, apply `build_clutter_filter(radar, RenderStyle(), "reflectivity")`, count unmasked gates ≥ 30 dBZ. Pick the site with the largest count (no threshold; record the count). Expected run time 10–25 minutes; print progress per site. Write the chunk bytes concatenated in locator order to `../testdata/fixtures/l2_storm.bin`.
  - `progress`: for the storm site, take the newest ref (complete or not) and write only its **first 5 chunks** (locator order; the `-S` chunk plus four `-I`), concatenated, to `l2_progress.bin` — the exact shape an in-progress volume has 20–25 s after it starts.
  - `n0q`: download `s3://unidata-nexrad-level3/TLX_N0Q_2022_09_08_13_26_57` to `n0q_2022.nids`.
  - Append to `PROVENANCE.md`: source keys, fetch time UTC, chunk counts, the storm count and site.
- [ ] **Step 2: Run** the three modes — Expected: three files written, sizes printed, `PROVENANCE.md` updated.
- [ ] **Step 3: `capture_listing.py`**: for every site, the delimiter LIST, then a LIST of every populated slot (32 concurrent per site, sites sequential). Output gzipped JSON `{"captured": <unix s>, "sites": {ICAO: {"prefixes": [raw CommonPrefixes in received order], "t": <unix s when this site's slot LISTs finished>, "slots": {slot: {"s": winning stamp, "c": chunk types of the winning stamp in chunk order as one string e.g. "SIIIE", "n": winning chunk numbers, "m": max LastModified of the winning chunks (unix s), "o": [other stamps in the slot]}}}}}`. A fake lister rebuilds keys as `{ICAO}/{slot}/{stamp}-{NNN:03d}-{T}` from `n`/`c` (LastModified = `m`) and one `{ICAO}/{slot}/{stamp}-001-I` per other stamp (LastModified = `m − 3600`).
- [ ] **Step 4: Run** it — Expected: 163 sites; the file size printed (record it; must be < 30 MB, else store only slots whose winning stamp is within 3 days of `t` and record that).
- [ ] **Step 5: `references.py`** writes, for each reference id, `testdata/reference/<id>/`:
  - `decoded.json`: `{"source","product","product_code"(l3),"sweep_index"(l2),"fixed_angle","nrays","ngates","first_gate_m","gate_spacing_m","scan_time","vcp","lat","lon","complete"}` from the service's `decode` (Py-ART's spacing; Go asserts its own 250/1000 m for L3);
  - unclipped: `ref.f32.gz` (rays×gates float32 LE, NaN where masked), `rho.f32.gz` (L2), `az.f64`, `el.f64`, `range.f64`;
  - clipped at 230 km: `mask_png.u8.gz` (`build_clutter_filter(radar, RenderStyle(), field).gate_excluded`), `mask_geojson.u8.gz` (same with `min_dbz=20.0`), `python.geojson.gz` (the GeoJSON renderer's payload), `bands.json` (per feature `{dbz_min, dbz_max, area_km2}`, area = the feature's polygons projected with pyproj `+proj=aeqd +R=6370997 +lat_0=<radar lat> +lon_0=<radar lon>` and measured with shapely);
  - `katx` only: `placement.f64.gz` (X,Y of every gate-edge vertex of the **selected sweep (index 6)**, computed as spike `exp4/ref.py` part B does but on sweep 6) and `placement.json` (`lat0`, `lon0`, `edge_shape`).
  - Once: `lcc_grid.f64.gz` (spike `exp4/ref.py` part A's 163 × 441 rows `[site_lat, site_lon, lon, lat, x, y]`, using `ccrs.Geodetic()`), `nwsref.json` (256 `[r,g,b,a]` uint8 from Py-ART's `NWSRef` colormap at `np.arange(256)`), `metrics_python.txt` (`/metrics` text of a `build_app` test client after one served request with a fake service), `python_png/{katx,tlx-n0b,l2-storm}.png` (the PNG renderer at default options).
- [ ] **Step 6: Run** it — Expected: every directory exists; the script prints per id `nrays × ngates`, finite-gate count and band count.
- [ ] **Step 7: Run** FULL — Expected: exit 0 (ruff covers `tools/reference/`).
- [ ] **Step 8: Commit** `test: capture new fixtures and Python references` (body: total added size).

### Task 4: Shared types and `radar.Lookup`
Kind: rewrite

**Files:**
- Modify: `sites.go`
- Modify: `sites_test.go`
- Create: `internal/scan/types.go`, `internal/scan/types_test.go`, `internal/geo/edges.go`, `internal/geo/edges_test.go`

**Interfaces — Produces:**
- `radar.Site struct{ Code string; ICAO string; Lat, Lon float64 }` replaces the unexported `site` (JSON tags unchanged); `func Lookup(code string) (Site, bool)` normalises with `NormalizeSite`, accepts 3-char and ICAO.
- `scan.Site = radar.Site` (alias).
- `scan.ErrorCode` (string) constants `UnknownSite`, `Unsupported`, `NoRecentScan`, `DecodeFailed`, `QueueFull`, `Internal`; `func (c ErrorCode) Status() int`; `type Error struct{ Code ErrorCode; Detail string }` implementing `error` as `Detail`.
- `scan.ScanRef struct{ Source string; Site Site; Product, RequestedProduct, Identity string; ScanTime, UploadedAt time.Time; Complete bool; Locator []string; Fallback string }` (`Fallback`: `""`, `"rotation"` or `"stale"`, set by Level II discovery).
- `scan.DecodedScan struct{ Site Site; Source, Product, RequestedProduct string; ScanTime, UploadedAt time.Time; ElevationDeg float64; VCP int; Complete bool; RadarLat, RadarLon float64; Azimuth, Elevation []float64; FirstGateM, GateSpacingM float64; NGates int; REF []float32; RHO []float32 }` (REF rays×gates row-major, NaN = no data; RHO nil when absent); `NRays() int`; `Spans360() bool` = `geo.Spans360(d.Azimuth)`.
- `scan.RenderOptions struct{ Width, Height int; RangeKM float64; CenterLat, CenterLon *float64; View string }`; `DefaultRenderOptions()` = 1000, 1100, 150.0.
- `scan.Metadata` with the 13 fields of `model.py` `Metadata`, JSON tags in `to_dict` order (`format` for the format; `scan_time` a custom type marshalling `2006-01-02T15:04:05Z`; `bbox` `[]float64`, `null` when nil); `func (m Metadata) Header() string` (compact JSON).
- `geo.Spans360(az []float64) bool`: a full port of Py-ART 2.2.5 `correct/despeckle.py` `_check_for_360` with `delta = 5.0`, including the max−min and the two sine checks.

- [ ] **Step 1: Tests**: `TestLookupForms` (`"tlx"`, `"TLX"`, `"KTLX"`, `" ktlx "` → Code `TLX`, ICAO `KTLX`, Lat 35.333361, ok; `"ZZZ"`, `""` → not ok); `TestMetadataHeaderJSONEqualsContract` (unmarshal `testdata/fixtures/metadata_envelope.json`, `Header()`, unmarshal both into `map[string]any` and compare equal; key order of `Header()` equals the file's); `TestScanTimeFormat` (a time with 123 ms marshals as `"…:41Z"`); `TestErrorCodeStatus` (400, 400, 404, 502, 503, 500); `TestSpans360` (720 rays at 0.5° steps → true; 120 rays from 153.2° to 212.7° → false; 0–355.5° at 0.5° → true; 0–355° at 1° → false).
- [ ] **Step 2: Run** `go test ./internal/scan/... ./internal/geo/... .` — Expected: FAIL with `undefined: Lookup` (and the other new names).
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(scan): shared types, error codes and radar.Lookup`.

### Task 5: Configuration
Kind: rewrite

**Files:**
- Create: `internal/config/guard.go`, `internal/config/parse.go`, `internal/config/config.go` + `_test.go` files
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces — Produces:** `config.Config` (one field per env var of `config.py` and `style.py` — the style fields grouped in `config.Style` — plus `AdminPort int`, `PrewarmTargets []Target`, `PrewarmInterval`, `PrewarmMinRerender`, `ShutdownDrain`, `ShutdownTimeout time.Duration`); `type Target struct{ Site radar.Site; Source, Format string }`; `func KnownKeys() []string`; `func Load(lookup func(string) (string, bool), cpus int) (Config, error)`; `func SlogLevel(name string) slog.Level`.

Loading (design §10): (1) blank guard over `KnownKeys()` using `lookup`: trimmed value empty → `fmt.Errorf("%s is set but empty; unset it to use the default", key)`. (2) Build `map[string]any` of the keys present via `lookup`; `v := viper.NewWithOptions(viper.ExperimentalBindStruct())`; `v.MergeConfigMap(m)`; `v.Unmarshal(&raw, viper.DecodeHook(hooks))` into a struct whose `mapstructure` tags are the env names. Hooks call the parsers; a parser error is wrapped `fmt.Errorf("%s: %w", key, err)` (the hook receives the raw string; the validation pass maps it back to its key via the tag). (3) Validation pass: every minimum and range of `config.py`/`style.py`, `PORT ≤ 65535`, `RANGE_LIMIT_KM` in [10, 460], `GEOJSON_MIN_DBZ` in [−32, 95], `0.1 ≤ RENDER_QUEUE_TIMEOUT ≤ 40`, `LOG_LEVEL` in `DEBUG INFO WARNING ERROR CRITICAL`, `RENDER_CMAP == "NWSRef"`, `PREWARM_TARGETS` entries `SITE:l2|l3:png|geojson` with a known site, deduplicated by (ICAO, source, format). (4) Computed defaults when unset: `RENDER_WORKERS = min(4, cpus)`, `RENDER_QUEUE_DEPTH = 2 × workers`. `cpus` is `runtime.GOMAXPROCS(0)` (Go 1.25 sets it from the cgroup CPU limit; ledger ruling replacing `_cpu_quota`).

Parsers (plain functions used by hooks and tests): `parseInt` (trim; Python `int()` rules: optional sign, single underscores between digits, any Unicode `Nd` digits mapped to ASCII by `'0' + (r − zero of its 10-rune block)`; base 10 only), `parseFloat` (trim; Python `float()` rules incl. underscores and Unicode digits; reject `nan`, `inf`, `infinity` in any case and hex floats), `parseBool` (trim, case-insensitive; `1 true yes on` / `0 false no off`), `parseLevels` (`start:stop:step`, each part by `parseInt`, as `config.py:204-221`), `parseSources` (as `config.py:224-240`).

- [ ] **Step 1: Tests**: `TestLoadMatchesPythonConfig` — table rows porting every case in `service/tests/test_config.py` and `service/tests/test_renderer_support.py:8-65`; `TestBlankGuard` (`"   "` for each of `KnownKeys()` → error containing the key); `TestParsersMatchPython` rows: int `015`→15, `+5`→5, `1_000`→1000, `١٥`→15, `0x10` error, `1__0` error; float `nan`/`Inf`/`-INF`/`0x1p4` error, ` 2.5 `→2.5, `1_0.5`→10.5; bool `yes`/`ON`/`1` true, `off`/`0`/`No` false, `t`/`f`/`2` error; levels `20:80:5`→(20,80,5); `TestPrewarmTargets` (`KATX:l2:png,ATX:l2:png,KATX:l2:geojson,TLX:l3:geojson` → 3 targets; `ZZZ:l2:png`, `KATX:l4:png`, `KATX:l2:gif` → errors naming `PREWARM_TARGETS`); `TestComputedDefaults` (cpus 2 → workers 2, depth 4; `RENDER_WORKERS=3` → depth 6; cpus 16 → workers 4); `TestQueueTimeoutBounds` (`41` → error); `TestSlogLevel` (`WARNING`→`slog.LevelWarn`, `CRITICAL`→`slog.LevelError+4`); `FuzzParsers`.
- [ ] **Step 2: Run** `go test ./internal/config/...` — Expected: FAIL (`undefined: Load`).
- [ ] **Step 3: Implement**; `go get github.com/spf13/viper@latest && go mod tidy`.
- [ ] **Step 4: Run** `go test -run XXX -fuzz FuzzParsers -fuzztime 20s ./internal/config/` — Expected: PASS. Then GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(config): env loading with Python-identical parsing`.

### Task 6: Geometry
Kind: rewrite

**Files:**
- Create: `internal/geo/geodesic.go`, `internal/geo/lcc.go`, `internal/geo/beam.go` + tests
- Modify: `internal/geo/edges.go`
- Modify: `internal/geo/edges_test.go`

**Interfaces — Produces:** `geo.Direct(lat1, lon1, azRad, s float64) (lat2, lon2 float64)`; `geo.Inverse(lat1, lon1, lat2, lon2 float64) (azRad, s float64)` (WGS84, Vincenty iterated to 1e-12; coincident points → 0, 0); `type LCC`; `geo.NewLCC(lat0, lon0 float64) LCC` (standard parallels 33 and 45); `(LCC) Forward(lon, lat float64) (x, y float64)`; `(LCC) Inverse(x, y float64) (lon, lat float64, ok bool)` (false when undefined or |lat| > 90); `geo.AntennaToXY(rangeM, azDeg, elDeg float64) (x, y float64)` (Py-ART `antenna_to_cartesian`); `geo.SlantRange(groundM, elDeg float64) float64`; `geo.RangeEdges`, `geo.ElevationEdges`, `geo.AzimuthEdges(v []float64) []float64` (Py-ART `_interpolate_*_edges` with their clamps).

- [ ] **Step 1: Tests**: `TestLCCMatchesPROJ` (every row of `testdata/reference/lcc_grid.f64.gz`: `NewLCC(site_lat, site_lon).Forward(lon, lat)` within 1 m of (x, y)); `TestLCCRoundTrip` (Inverse∘Forward within 1e-9° on the same rows); `TestGeodesicRoundTrip` (200 pairs from a fixed-seed `math/rand/v2` source, distances 1–1000 km: Direct then Inverse recovers az within 1e-9 rad and s within 1 mm); `TestGatePlacementMatchesReference` (`katx` az/el/range → edges → AntennaToXY → Direct from (lat0, lon0) → `NewLCC(lat0, lon0).Forward` within 1 m of `placement.f64.gz`, max error logged); `TestSlantRangeInvertsBeam` (el 0.5°, ranges 2–460 km: within 1 mm); `TestAzimuthEdgesWrap` (edges of `[359.5, 0.5]` are `[359, 0, 1]`).
- [ ] **Step 2: Run** `go test ./internal/geo/...` — Expected: FAIL (`undefined: NewLCC`).
- [ ] **Step 3: Implement** (Snyder eqs. 14-15, 15-1, 15-2, 15-7 to 15-11, 7-9; Vincenty 1975).
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(geo): WGS84 geodesic, LCC and the Py-ART beam model`.

### Task 7: S3 client and retry table
Kind: rewrite

**Files:**
- Modify: `internal/httpretry/transport.go`
- Modify: `internal/httpretry/transport_test.go`
- Create: `internal/s3/client.go`, `internal/s3/list.go` + tests

**Interfaces — Produces:** `httpretry.Transport.Attempts func(*http.Response, error) int` (nil → the existing table, unchanged); `httpretry.IsSchemeMismatch(err error) bool` (exported wrapper of today's check); `s3.New(bucket, region string, opts ...Option) *Client`; `s3.WithBaseURL(u string) Option`; `type Object struct{ Key string; LastModified time.Time; Size int64 }`; `(*Client) List(ctx, prefix, delimiter string) ([]Object, []string, error)` (follows continuation tokens); `(*Client) Probe(ctx) error` (one `ListObjectsV2` with `max-keys=1`); `(*Client) Get(ctx, key string) ([]byte, error)`. Errors: `*scan.Error{Internal, "object listing failed"}` / `"object download failed"`, wrapping an unexported error that carries the S3 `<Code>` (log nothing here).

Endpoint `https://{bucket}.s3.{region}.amazonaws.com`. Transport: clone of `http.DefaultTransport`, TLS 1.3 minimum, dial 5 s, TLS handshake 5 s, `ResponseHeaderTimeout` 30 s, `MaxConnsPerHost` 64, `MaxIdleConnsPerHost` 64, `ForceAttemptHTTP2` false, wrapped in `httpretry.Transport{Attempts: s3Attempts, InitialBackoff: 200 * time.Millisecond, MaxBackoff: 2 * time.Second, PerAttemptTimeout: 60 * time.Second}`; `s3Attempts`: 3 for 500, 502, 503, 504 and network errors except `IsSchemeMismatch`; 1 otherwise.

- [ ] **Step 1: Tests** (`httptest`): `TestListParsesAndPaginates` (two pages via `NextContinuationToken`; `CommonPrefixes` returned); `TestProbeSendsMaxKeysOne`; `TestRetriesSlowDown` (503 with `<Code>SlowDown</Code>` once, then 200 → success after 2 requests); `TestPersistentFailureIsInternalWithoutLeak` (always 500 → 3 requests; `Code == Internal`; `err.Error()` contains neither bucket nor key); `TestNoRetryOn404`; httpretry `TestAttemptsNilKeepsDefaultTable`; `FuzzListXML`.
- [ ] **Step 2: Run** `go test ./internal/s3/... ./internal/httpretry/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(s3): anonymous S3 client with an S3 retry table`.

### Task 8: Level II decoder — container and moments

**Files:** Create `internal/nexrad/archive2/volume.go`, `messages.go`, `decode.go` + tests

**Interfaces — Produces:** `archive2.Decode(ctx context.Context, raw []byte) (*Volume, error)` (gzip or raw archive/chunk bytes); `type Volume struct{ VCP int; FixedAngles []float64; Sweeps []Sweep; Lat, Lon float64; Start time.Time }`; `type Sweep struct{ ElevationNumber int; Radials []Radial }`; `type Radial struct{ Azimuth, Elevation float64; Time time.Time; REF, VEL, RHO *Moment }`; `type Moment struct{ Gates int; FirstGateM, GateSpacingM float64; Values []float32 }` (NaN for raw codes 0 and 1). Structural failure → `*scan.Error{DecodeFailed, "could not read Level II volume"}`. `ctx.Err()` checked once per LDM record.

- [ ] **Step 1: Tests**: `TestDecodeKATXMatchesPyART` (14 sweeps; radial counts 720 for sweeps 0–7 and 360 for 8–13; sweep 6 REF and RHO equal `katx/ref.f32.gz`, `rho.f32.gz` bit for bit incl. NaN positions; azimuths equal `az.f64` as float32); `TestDecodeDates` (`Start` = 2026-05-01T18:09:41Z); `TestFixedAnglesFromMessage5` (rounded to 0.01: `[0.48 0.48 0.88 0.88 1.32 1.32 0.48 0.48 1.8 2.42 3.12 4 5.1 6.42]`); `TestDecodeStormAndProgress` (`l2-storm`, `l2-progress`: the sweep at `decoded.json` `sweep_index` equals its `ref.f32.gz`); `TestTruncatedInputs` (every prefix of `smoke_l2.bin` in steps of 997 bytes: error or a valid volume, no panic); `FuzzDecode` (seeds: the four L2 fixtures).
- [ ] **Step 2: Run** `go test ./internal/nexrad/archive2/...` — Expected: FAIL (`undefined: Decode`).
- [ ] **Step 3: Implement** (ICD 2620002; bwiggs `archive2` as reference: its `Message31Header.Date()` omits the day-1 offset — do not copy it).
- [ ] **Step 4: Run** `go test -run XXX -fuzz FuzzDecode -fuzztime 30s ./internal/nexrad/archive2/` — Expected: PASS; then GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(archive2): Level II decoder`.

### Task 9: Level II decoder — sweep selection, early stop, parallel unpacking
Kind: rewrite

**Files:**
- Create: `internal/nexrad/archive2/select.go`, `internal/nexrad/archive2/select_test.go`
- Modify: `internal/nexrad/archive2/decode.go`
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces — Produces:** `archive2.DecodeLowest(ctx context.Context, raw []byte) (*Selected, error)`; `type Selected struct{ VCP int; SweepIndex int; FixedAngle float64; Radials []Radial; Lat, Lon float64; Start time.Time }`. Selection = `level2.py:238-283` (tolerance 0.15°; last candidate with REF and no VEL data, else last with REF, else last). LDM records decompressed concurrently (`errgroup`, `SetLimit(runtime.GOMAXPROCS(0))`), consumed in record order; stop after the last candidate sweep ends or at the end of data. No VCP → `DecodeFailed` "volume header carries no VCP".

- [ ] **Step 1: Tests**: `TestSelectSweepKATX` (index 6, not 7); `TestDecodeLowestEqualsFullDecode` (four L2 fixtures); `TestDecodePartialSweep` (`ktlx-smoke`: index 0, 120 radials, `geo.Spans360` false); `TestEarlyStopReadsFewerRecords` (a test hook counting decompressed records: fewer than `Decode`); `BenchmarkDecodeLowestKATX`.
- [ ] **Step 2: Run** `go test ./internal/nexrad/archive2/...` — Expected: FAIL (`undefined: DecodeLowest`).
- [ ] **Step 3: Implement**; `go get golang.org/x/sync@latest && go mod tidy`.
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(archive2): lowest-sweep selection with early stop`.

### Task 10: Level III decoder

**Files:** Create `internal/nexrad/nids/product.go`, `packet16.go` + tests

**Interfaces — Produces:** `nids.Decode(ctx context.Context, raw []byte) (*Product, error)`; `type Product struct{ Code int; Lat, Lon float64; ScanTime time.Time; Elevation float64; VCP int; Radials []Radial; GateSpacingM float64; NGates int }`; `type Radial struct{ Start, Delta float64; Values []float32 }`. Spacing: code 153 → 250 m; 94 → 1000 m; other codes → `DecodeFailed` "unsupported product". bzip2 or uncompressed symbology. `ctx.Err()` once per radial.

- [ ] **Step 1: Tests**: `TestDecodeN0BMatchesPyART` (`tlx-n0b`: 720 × 1840; values, NaN positions, starts, scan time 2026-07-20T16:30:55Z, elevation 0.5 equal the reference; `GateSpacingM` 250); `TestDecodeN0QMatchesPyART` (`n0q-2022`; spacing 1000); `TestUnsupportedProductCode`; `TestTruncatedInputs`; `FuzzDecode` (two seeds).
- [ ] **Step 2: Run** `go test ./internal/nexrad/nids/...` — Expected: FAIL (`undefined: Decode`).
- [ ] **Step 3: Implement** (ICD 2620001; spike `exp2-l3/l3/l3.go` as reading).
- [ ] **Step 4: Run** `go test -run XXX -fuzz FuzzDecode -fuzztime 30s ./internal/nexrad/nids/` then GATE — Expected: PASS; exit 0.
- [ ] **Step 5: Commit** `feat(nids): Level III decoder for N0B and N0Q`.

### Task 11: Level II discovery search

**Files:** Create `internal/source/level2/discover.go`, `discover_test.go`, `listing_test.go`

**Interfaces — Produces:** `type Lister interface{ List(ctx context.Context, prefix, delimiter string) ([]s3.Object, []string, error) }`; `level2.Latest(ctx context.Context, l Lister, site radar.Site, now time.Time) (*scan.ScanRef, error)` — nil ref means no scan; `ref.Fallback` is `""`, `"rotation"` or `"stale"`.

Algorithm: design §6.2 steps 1–6 exactly (prefix parsing; 32 samples at `⌊k·|I|/32⌋`; empty sampled slot dropped; last tie wins; round 1 requires exactly one circular descent at `s_i→s_{i+1}`, else full fan-out with `Fallback="rotation"`; header-only newest → walk back in batches of 32; freshness guard: chosen volume's max `LastModified` older than `now − 20 min` → full fan-out with `Fallback="stale"`). `ScanRef` as `level2.py:_ref_for` (identity = winning stamp; scan time from it, UTC; uploaded = max LastModified; complete = any `-E`; locator = winning keys sorted; product and requested product `base_reflectivity`).

- [ ] **Step 1: Test helpers** (in `listing_test.go`): `loadListing(t) map[string]siteListing` reading `testdata/discovery/listing-*.json.gz`; `fakeLister` serving it with a call counter; `oldFanOut(l, site) *scan.ScanRef` — a direct port of `level2.py:history(…, 1)` over every slot.
- [ ] **Step 2: Tests**: `TestLatestEqualsFanOutAllSites` (each of 163 sites, `now` = that site's `t`: identity equals `oldFanOut`; when `Fallback == ""`, calls ≤ 1 + 64 + 32); `TestLatestSynthetic` rows `full_ring_999`, `head_mid_run`, `head_999_next_1`, `slot_mid_overwrite`, `header_only_newest`, `header_only_newest_and_predecessor` (returns newest−2), `two_runs_both_sampled` (returns the newest), `short_newer_run_between_samples` (`Fallback "stale"`, returns the newer run's head), `empty_sampled_slot` (`Fallback ""`), `lexical_prefixes_with_query_prefix`; each asserts identity and `Fallback`. `BenchmarkLatestPAIH`.
- [ ] **Step 3: Run** `go test ./internal/source/level2/...` — Expected: FAIL (`undefined: Latest`).
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** GATE — Expected: exit 0.
- [ ] **Step 6: Commit** `feat(level2): sampled ring search with rotation and freshness guards`.

### Task 12: Level II source — History, download, decode
Kind: rewrite

**Files:**
- Create: `internal/source/level2/history.go`, `internal/source/level2/source.go` + tests
- Modify: `internal/source/level2/discover.go`

**Interfaces — Produces:** `level2.New(c *s3.Client) *Source`; methods `Name() string` (`"l2"`), `Products() []string` (`["base_reflectivity"]`), `DefaultProduct() string`, `Latest(ctx, site radar.Site, product string) (*scan.ScanRef, error)` (unknown product → `Unsupported` `product %q is not a Level II product` before any S3 call; calls `level2.Latest` with `time.Now()`), `History(ctx, site, product string, n int) ([]scan.ScanRef, error)` (design §6.2; oldest first; after a fallback, ranks the full listing by stamp), `Download(ctx, ref scan.ScanRef) ([]byte, error)` (32 concurrent, concatenated in locator order), `Decode(ctx, raw []byte, ref scan.ScanRef) (*scan.DecodedScan, error)` (via `DecodeLowest`; `ElevationDeg` = fixed angle; `ScanTime` = first radial of the selected sweep; every field filled).

- [ ] **Step 1: Tests**: `TestHistoryEqualsFanOut` (n=5, all sites); `TestHistoryAfterFallbackRanksFullListing`; `TestUnknownProductMakesNoS3Call`; `TestDecodeFillsScan` (`katx`: ElevationDeg 0.48, VCP 35, NRays 720, ScanTime = sweep 6's first radial); `TestDownloadOrder`.
- [ ] **Step 2: Run** `go test ./internal/source/level2/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(level2): history, download and decode`.

### Task 13: Level III source

**Files:** Create `internal/source/level3/source.go` + test

**Interfaces — Produces:** `level3.New(c *s3.Client) *Source` with Task 12's method set; `Name() == "l3"`, products `["N0B","N0Q"]`, default `N0B`. `Latest`/`History` port `level3.py` (`_history_for`; two LISTs: yesterday's and today's prefix; key `{CODE}_{PRODUCT}_{YYYY_MM_DD_HH_MM_SS}`; scan time from the key) **without** the N0B→N0Q fallback (`RequestedProduct == Product`); `Decode` via `nids.Decode` (`GateSpacingM` from the product: 250 or 1000).

- [ ] **Step 1: Tests**: port every case of `service/tests/test_level3.py` except `test_n0b_falls_back_to_n0q_and_reports_what_it_served` and `test_n0q_never_falls_back_further`; `TestNoFallbackToN0Q` (only N0Q keys exist → nil ref after exactly two LISTs, both with an `_N0B_` prefix); `TestDecodeFillsScanN0Q` (spacing 1000).
- [ ] **Step 2: Run** `go test ./internal/source/level3/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(level3): Level III source without the N0Q fallback`.

### Task 14: Range clip and clutter mask

**Files:** Create `internal/render/rangeclip.go`, `internal/clutter/mask.go`, `internal/clutter/despeckle.go` + tests

**Interfaces — Produces:** `render.ClipToRange(d *scan.DecodedScan, limitKM float64)` (port `rangeclip.py`: gates beyond the limit become NaN in REF and RHO; shape unchanged); `clutter.Mask(ctx context.Context, d *scan.DecodedScan, minDBZ, minRHO float64, despeckle int, enabled bool) ([]bool, error)` (rays×gates, true = excluded; design §6.6). Despeckle: a literal port of Py-ART 2.2.5 `correct/despeckle.py` — `find_objects` with a 3×3 structure and `_adjust_for_periodic_boundary` (double the rays, label, relabel, keep the first half) applied only when `d.Spans360()`; features smaller than `despeckle` gates excluded. `ctx.Err()` once per ray.

- [ ] **Step 1: Tests**: `TestClipToRange` (port `service/tests/test_rangeclip.py`); `TestMaskMatchesPyART` — for every reference id, after `ClipToRange(d, 230)`: `Mask(…, 15.0, 0.85, 10, true)` equals `mask_png.u8.gz`; `Mask(…, 20.0, 0.85, 10, true)` equals `mask_geojson.u8.gz`; on failure print the count and first 10 mismatching (ray, gate); `TestDisabledMasksOnlyInvalid`; `TestSeamJoinedOnlyFor360` (two 2-gate pieces at rays 0 and n−1, despeckle 4: kept on a 360° sweep, removed on a 350° sweep); `BenchmarkMaskStorm`.
- [ ] **Step 2: Run** `go test ./internal/clutter/... ./internal/render/...` — Expected: FAIL (`undefined: Mask`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0 (parity misses follow the Global Constraint).
- [ ] **Step 5: Commit** `feat(clutter): range clip and Py-ART-identical clutter mask`.

### Task 15: Colours

**Files:** Create `internal/render/gen/main.go`, `internal/render/generate.go` (`//go:generate go run ./gen`), `internal/render/nwsref_table.go` (generated), `internal/render/colors.go` + tests

**Interfaces — Produces:** `render.ColorFor(v, vmin, vmax float64) color.RGBA` (index `int((v−vmin)/(vmax−vmin)×256)` clamped to [0, 255] into the 256-entry table); `render.BandFill(lower, upper, vmin, vmax float64) string` (`#rrggbb` of `ColorFor((lower+upper)/2, …)`). The generator reads `testdata/reference/nwsref.json` and writes `nwsref_table.go` (`// Code generated by internal/render/gen; DO NOT EDIT.`, citing Py-ART BSD-3).

- [ ] **Step 1: Tests**: `TestColorForIndexes` (vmin 5, vmax 75: v=5 → entry 0; 20 → entry 54; 37.5 → entry 118; 75 → entry 255; 80 → entry 255; each compared with `nwsref.json`); `TestBandFillMatchesPython` (for every feature of every `python.geojson.gz`, `BandFill(dbz_min, dbz_max, 5, 75)` equals its `fill`).
- [ ] **Step 2: Run** `go test ./internal/render/...` — Expected: FAIL (`undefined: ColorFor`).
- [ ] **Step 3: Implement**; `go generate ./internal/render/`. **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(render): NWSRef colours`.

### Task 16: Payload cache

**Files:** Create `internal/cache/cache.go` + test

**Interfaces — Produces:** `cache.New(maxBytes int64, maxEntries int) (*Cache, error)` (bounds < 1 → error); `Get(key string) (Entry, bool)`; `Set(key string, e Entry)`; `Clear()`; `Bytes() int64`; `Len() int`; `Evictions() int64`; `type Entry struct{ Payload []byte; Metadata scan.Metadata; MediaType string }`.

- [ ] **Step 1: Tests**: port all 12 tests of `service/tests/test_cache.py`; `TestEvictionsCounted`.
- [ ] **Step 2: Run** `go test ./internal/cache/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement** (stdlib `container/list`, map, mutex). **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(cache): byte-bounded LRU`.

### Task 17: Render queue

**Files:** Create `internal/queue/queue.go` + test

**Interfaces — Produces:** `queue.New(workers, depth int, timeout time.Duration) (*Queue, error)`; `(*Queue) Admit(ctx context.Context) (release func(), err error)` — capacity `TryAcquire(1)` fails → `*scan.Error{QueueFull, "render queue is saturated"}`; worker `Acquire` under `context.WithTimeout(ctx, timeout)`: timeout → `{QueueFull, "no render worker became available in time"}`; `ctx` cancelled before a worker → `{QueueFull, "request ended while waiting for a render worker"}`; `(*Queue) AdmitIdle() (release func(), ok bool)` (design §6.11: `TryAcquire(capacity)`, `Release(capacity−1)`, `TryAcquire(1)` on workers); `SaturatedSince() (time.Time, bool)`; `UnsaturatedSince() (time.Time, bool)`; `Depth() int`; `Busy() int`; `Capacity() int`.

- [ ] **Step 1: Tests**: port every test of `service/tests/test_renderqueue.py` and the queue-mark tests of `service/tests/test_readiness_queue.py`; `TestAdmitIdleOnlyWhenEmpty`; `TestAdmitIdleDoesNotBlockOnDemand` (workers 4: after `AdmitIdle`, 3 `Admit`s succeed at once); `TestCancelledWhileWaitingIsQueueFull`.
- [ ] **Step 2: Run** `go test ./internal/queue/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement** (`golang.org/x/sync/semaphore`). **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(queue): semaphore admission with an idle-only mode`.

### Task 18: Basemap data
Kind: rewrite

**Files:**
- Create: `internal/basemap/gen/main.go`, `internal/basemap/gen/shp.go`, `internal/basemap/gen/sources.go`, `internal/basemap/gen/gen_test.go`, `internal/basemap/basemap.go`, `internal/basemap/generate.go`, `internal/basemap/basemap_test.go`, `internal/basemap/data/*` (generated, committed)
- Modify: `NOTICE`

**Interfaces — Produces:** `basemap.Load() (*Data, error)` (decodes the embedded data once via a `sync.OnceValues` func); `type Data struct{ Land, Lakes, LakesNA []Polygon; Counties, States, Coastline, Borders, Interstates, Secondary []Line; Places []Place }`; `type Polygon [][][2]float64` (rings, lon/lat); `type Line [][2]float64`; `type Place struct{ Name string; Lon, Lat float64; ScaleRank int }`; `basemap.Covered(lon, lat float64) bool` (lon −180…−50 & lat 5…75, or lon 135…155 & lat 5…25).

Generator (`go generate ./internal/basemap/` → `go run ./gen`): downloads `.shp` and `.dbf` for these files from `https://raw.githubusercontent.com/nvkelso/natural-earth-vector/v5.1.2/<path>`: `10m_physical/ne_10m_land`, `10m_physical/ne_10m_lakes`, `10m_physical/ne_10m_lakes_north_america`, `10m_cultural/ne_10m_admin_2_counties_lakes`, `50m_cultural/ne_50m_admin_1_states_provinces_lakes` (cartopy `STATES`), `50m_physical/ne_50m_coastline`, `50m_cultural/ne_50m_admin_0_boundary_lines_land` (cartopy `BORDERS`), `10m_cultural/ne_10m_roads`, `10m_cultural/ne_10m_populated_places`; verifies a sha256 per file from `sources.go` (the builder downloads once, computes the 18 hashes, commits them; a mismatch fails); reads them with **our own stdlib SHP/DBF reader** in `shp.go` (shape types 1, 3, 5; DBF character and numeric fields); keeps roads of `type` Major Highway, Secondary Highway, Beltway, Bypass (interstate = Major Highway + Beltway) and places' `NAME`/`SCALERANK`; clips to the two boxes; writes one gzipped little-endian file per layer with a 4-byte magic and a format version. NOTICE gains `Natural Earth: public domain (naturalearthdata.com), v5.1.2.`

- [ ] **Step 1: Tests**: `TestGenRejectsBadHash`; `TestShpReaderPolygonPolylinePoint` (a hand-built 3-record SHP/DBF in the test); `TestLoadEmbedded` (a point-in-polygon on `Land`: Seattle 47.61,−122.33 inside, 47.5,−124.5 outside; `len(States) ≥ 49`; `Places` include `Seattle` and `Oklahoma City`; `t.Logf` the embedded size); `TestCovered` (Guam 13.45,144.8 true; 0,0 false); `FuzzLoadLayer` (the layer reader never panics).
- [ ] **Step 2: Run** `go test ./internal/basemap/...` — Expected: FAIL (`undefined: Load`).
- [ ] **Step 3: Implement; run** `go generate ./internal/basemap/` — Expected: 9 layer files written. If `du -sb internal/basemap/data | cut -f1` > 52428800, add Douglas–Peucker at 50 m tolerance in the generator, regenerate, record it.
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(basemap): embedded Natural Earth layers`.

### Task 19: PNG renderer — frame, radar layer, colour bar, footer
Kind: rewrite

**Files:**
- Create: `internal/render/png/render.go`, `radar.go`, `furniture.go`, `fonts.go` + tests; `internal/render/png/fonts/DejaVuSans.ttf`, `DejaVuSans-Bold.ttf`, `LICENSE_DEJAVU` (copied from `service/.venv/lib/python3.12/site-packages/matplotlib/mpl-data/fonts/ttf/`)
- Modify: `NOTICE`
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces — Produces:** `png.New(style config.Style, version string) (*Renderer, error)`; `(*Renderer) Name() string` (`"png"`), `MediaType()` (`"image/png"`), `AcceptsViewOptions()` (true), `AcceptsMinDBZ()` (false); `(*Renderer) Render(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error)` (payload, bbox).

This task draws: water background, land fill, lake fills (from `basemap.Load`), the radar layer, the map frame, the colour bar strip and the footer line, with the layout of `png.py`/`furniture.py` (design §6.7). Radar layer: per pixel, LCC inverse (no data when `ok` false or `!basemap.Covered` for the basemap; radar drawn regardless) → `geo.Inverse` from the radar → `geo.SlantRange` with the ray's elevation → ray via a 36,000-bin (0.01°) table built from `geo.AzimuthEdges`, bins no ray covers = no data → gate via `geo.RangeEdges` binary search; colour `render.ColorFor`; excluded gates not drawn; no antialiasing. Fonts: TTFs parsed once (`sync.OnceValues`); faces created per render. `bbox` = [min lon, min lat, max lon, max lat] of finite gates **before** `excluded` (`png.py:299-320`). NOTICE gains the Bitstream Vera/DejaVu licence and the FreeType licence (`github.com/golang/freetype`, chosen over GPLv2).

- [ ] **Step 1: Tests**: `TestRenderSizes` (default: 1000 × (1100 + strips per `_strip_heights`); footer off; colour bar off; `RENDER_DPI` 50); `TestRegistration` (for `katx` and `tlx-n0b`: the pixel of the radar site via `NewLCC(center).Forward` equals the pixel whose inverse lands within one gate of range 0, within 1 px); `TestRadarLayerPartialSweepPaintsOnlySector` (`ktlx-smoke`: no radar-coloured pixel whose azimuth from the radar is outside 152.2°–213.7°); `TestTrueSizeGates` (synthetic 360-ray sweep with one valid gate: every painted pixel's centre maps into that gate); `TestFooterLines` (port the `scan_lines` cases of `service/tests/test_png.py`, version string `test`); `TestConcurrentRenders` (4 goroutines, `tlx-n0b`, under `-race`); `BenchmarkRenderTLX` (reports `allocs/op` and `B/op`).
- [ ] **Step 2: Run** `go test ./internal/render/png/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement**; `go get github.com/fogleman/gg@v1.3.0 && go mod tidy`.
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(png): frame, radar layer, colour bar and footer`.

### Task 20: PNG renderer — lines, markers, labels, toggles, goldens
Kind: rewrite

**Files:**
- Create: `internal/render/png/layers.go`, `labels.go` + tests; `internal/render/png/testdata/golden/katx.png`, `tlx-n0b.png`, `l2-storm.png`
- Modify: `internal/render/png/render.go`
- Modify: `internal/render/png/furniture.go`

Adds, in design §6.7's draw order: counties, states, coastline, borders, lake outlines, roads (colours and widths from `basemap.py`/`png.py`), city dots, peaks (`basemap.py` `_PEAKS_BY_STATION`, KATX only), radar marker, 20 km true-distance scale bar, north arrow, labels (greedy, 8 candidates, obstacles = markers, north arrow, placed labels; `RENDER_DECONFLICT_LABELS=false` → default offsets, no avoidance), all `RENDER_SHOW_*` toggles. Lines densified at 0.05°. Text drawn after `ResetClip`. `(*Renderer) LabelsDropped() int64`.

- [ ] **Step 1: Tests**: `TestNoOverlappingLabels` (`katx`, `tlx-n0b`, `l2-storm`: zero overlapping label boxes; `katx` labels 13 cities and 4 peaks); `TestDeconflictOff`; `TestToggles` (one row per `RENDER_SHOW_*`: with it false, no pixel in the map area has that layer's exact colour — counties `#d0d0d0`, interstates `#b04a3a`, secondary roads `#888888`, lake outline `#4a6da7`, …; for text layers, the label count drops); `TestRadarAboveLakeFills` (synthetic echoes over Lake Washington paint radar colours there); `TestGolden` (render equals `testdata/golden/<id>.png`: at most 0.1% of pixels differ, and none by more than 8 on any channel; `RADAR_UPDATE_GOLDEN=1` rewrites the files; version string `test`); `BenchmarkRenderStorm` (reports `B/op`).
- [ ] **Step 2: Run** `go test ./internal/render/png/...` — Expected: FAIL (`undefined: LabelsDropped`).
- [ ] **Step 3: Implement.** Generate goldens only after `TestRegistration` passes: `RADAR_UPDATE_GOLDEN=1 go test -run TestGolden ./internal/render/png/`.
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(png): basemap lines, labels, furniture and goldens` (body: the golden paths, for the owner's sign-off).

### Task 21: Isobands

**Files:** Create `internal/render/geojson/isobands.go`, `assemble.go` + tests

**Interfaces — Produces:** `geojson.Isobands(ctx context.Context, values []float32, nrays, ngates int, excluded []bool, levels []float64, wrap bool) ([]Band, error)`; `type Band struct{ Lower, Upper float64; Polygons []Polygon }`; `type Polygon struct{ Outer Ring; Holes []Ring }`; `type Ring [][2]float64` in index space (x = gate index, y = ray index, fractional).

Marching-squares isobands written from the published algorithm (no code copied): membership `lower < v ≤ upper`, the lowest band `lower ≤ v ≤ upper`; values above the top level in no band; NaN or excluded = no data; when `wrap`, ray n−1 is adjacent to ray 0; rings assembled into polygons, holes assigned to the smallest containing shell, islands in holes as their own polygons. `ctx.Err()` once per ray row.

- [ ] **Step 1: Tests**: `TestBandMembershipBoundaries` (cells of exactly 20, 25, 25.5: 25 in 20–25, 25.5 in 25–30, 20 in the lowest band 20–25); `TestHoleAndIsland`; `TestIsobandsPartialSweepSeamOpen` (`wrap=false`: no ring has vertices at both y < 0.5 and y > n−1.5); `TestSeamClosedWhenWrapped` (a blob across ray 0 is one polygon); `TestRingsValid` (every ring of every reference scan: closed, ≥ 4 points, no self-intersection); `BenchmarkIsobandsStorm`.
- [ ] **Step 2: Run** `go test ./internal/render/geojson/...` — Expected: FAIL (`undefined: Isobands`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(geojson): isobands in polar index space`.

### Task 22: GeoJSON renderer
Kind: rewrite

**Files:**
- Create: `internal/render/geojson/render.go` + test
- Modify: `internal/render/geojson/isobands.go`

**Interfaces — Produces:** `geojson.New(levels []float64, decimate int, vmin, vmax float64) *Renderer`; `Name()` `"geojson"`, `MediaType()` `"application/geo+json"`, `AcceptsViewOptions()` false, `AcceptsMinDBZ()` true; `Render(ctx, d, excluded, opts) ([]byte, []float64, error)`.

Decimation in index space (`[::n, ::n]` of rays and gates, as `geojson.py:236-239`) before contouring. Vertex mapping: fractional ray y → azimuth by linear interpolation between neighbouring ray azimuths (shortest arc; wrapping to ray 0 when `wrap`), elevation of the nearest ray; fractional gate x → range by linear interpolation between gate centres; then `geo.AntennaToXY` → `geo.Direct` from the radar → lon/lat rounded to 5 decimals. Output per `geojson.py`: feature properties, their order and formats as in `python.geojson.gz`; `fill` = `render.BandFill`; RFC 7946 winding; embedded `metadata` subset; the empty-collection contract; `bbox` = finite non-excluded gates.

- [ ] **Step 1: Tests**: `TestBandAreasWithinOnePercent` (every reference id, after `ClipToRange(230)` and the GeoJSON mask: each band's area — rings converted back to ground distance and azimuth from the radar with `geo.Inverse`, polygon area in that plane in km² — within 1% of `bands.json` for bands with Python area ≥ 100 km²; smaller bands logged; tolerance table per the parity Global Constraint); `TestPropertiesMatchPython`; `TestWindingRFC7946`; `TestEmptyCollection` (port the empty cases of `service/tests/test_geojson_edges.py`); `TestMetadataSubset`; `BenchmarkRenderGeoJSONStorm`.
- [ ] **Step 2: Run** `go test ./internal/render/geojson/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(geojson): GeoJSON renderer`.

### Task 23: Metrics
Kind: rewrite

**Files:**
- Create: `internal/metrics/metrics.go` + test
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces — Produces:** `metrics.New() (*Instruments, http.Handler, error)`; methods `Request(source, format, outcome string)`, `RenderDuration(source, format string, d time.Duration)` (buckets 0.5, 1, 2, 5, 10, 15, 20, 30, 45, 60, 90, 120 s, `metrics.py:36`), `Prewarm(site, source, format, outcome string)`, `DiscoveryDuration(source string, d time.Duration)`, `DiscoveryFallback(source, reason string)`; `RegisterObservables(o Observables) error` with `type Observables struct{ Dependencies func() map[string]bool; Queue *queue.Queue; Cache *cache.Cache; LabelsDropped func() int64; PublishedAge func() map[[3]string]float64 }`.

- [ ] **Step 1: Tests**: port the 5 tests of `service/tests/test_metrics.py`; `TestExpositionNamesMatchPython` (metric family names after one recorded request, minus the design §8 additions, equal those in `testdata/reference/metrics_python.txt`; differences printed); `TestNewMetricsPresent` (`radar_cache_bytes`, `radar_cache_entries`, `radar_prewarm_total`, `radar_prewarm_published_age_seconds`, `radar_discovery_duration_seconds`, `radar_discovery_fallback_total`, `radar_labels_dropped_total`, with exporter suffixes).
- [ ] **Step 2: Run** `go test ./internal/metrics/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement**; `go get go.opentelemetry.io/otel/sdk/metric@latest go.opentelemetry.io/otel/exporters/prometheus@latest github.com/prometheus/client_golang@latest && go mod tidy`.
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(metrics): OTel instruments with Python-compatible names`.

### Task 24: Pipeline core

**Files:** Create `internal/pipeline/interfaces.go`, `pipeline.go`, `discovery.go` + tests

**Interfaces — Produces:**
- `type Source interface{ Name() string; Products() []string; DefaultProduct() string; Latest(ctx context.Context, site radar.Site, product string) (*scan.ScanRef, error); Download(ctx context.Context, ref scan.ScanRef) ([]byte, error); Decode(ctx context.Context, raw []byte, ref scan.ScanRef) (*scan.DecodedScan, error) }`; `type Renderer interface{ Name() string; MediaType() string; AcceptsViewOptions() bool; AcceptsMinDBZ() bool; Render(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error) }`.
- `pipeline.New(cfg config.Config, version string, sources map[string]Source, renderers map[string]Renderer, c *cache.Cache, q *queue.Queue, m *metrics.Instruments, root context.Context) *Pipeline`.
- `type Request struct{ Site, Source, Product, Format string; Opts scan.RenderOptions; SuppliedPNGParams []string; MinDBZ *float64 }`; `type Response struct{ Payload []byte; Metadata scan.Metadata; MediaType string; CacheHit bool }`.
- `(*Pipeline) Serve(ctx context.Context, r Request) (Response, error)`.
- For the poller (Task 27): `DiscoverFresh(ctx, source string, site radar.Site, product string) (*scan.ScanRef, error)` (uncached); `KeyFor(ref scan.ScanRef, format string, opts scan.RenderOptions, minDBZ float64) string`; `Cached(key string) bool`; `Publish(t config.Target, ref scan.ScanRef, at time.Time)`; `Confirm(t config.Target, at time.Time)`; `PublishedAges(now time.Time) map[[3]string]float64`.

Behaviour (design §6.1, §6.9): site via `radar.Lookup` (`unknown_site`); source and renderer resolution; PNG-only params / `min_dbz` rejection; product validated before any discovery key; view presets (`renderers/views.py`: `ATX`/`metro` → 47.61, −122.33, 70 km; unknown view → radar-centred); discovery TTL cache (`DISCOVERY_TTL_SECONDS`, no-scan results cached too; a ref with `Fallback == "stale"` cached 10 minutes) and `singleflight` per (source, site, product); `m.DiscoveryDuration` per discovery and `m.DiscoveryFallback(source, ref.Fallback)` when non-empty; the published entry used when the request's resolved options equal `DefaultRenderOptions()` and the target was confirmed within `PrewarmMinRerender + 2×PrewarmInterval + PrewarmInterval×(len(targets)−1)`; cache key = `_cache_key` fields; hit → `data_age_seconds` recomputed; miss → `q.Admit` → download → decode → `ClipToRange(RANGE_LIMIT_KM)` → `clutter.Mask` (PNG floor `RENDER_CLUTTER_MIN_DBZ`; GeoJSON floor `MinDBZ` or `GEOJSON_MIN_DBZ`) → render → over `MAX_PAYLOAD_BYTES` → `internal`, not cached → cache → metadata (`version`). This task renders without single-flight (Task 25 adds it).

- [ ] **Step 1: Tests** (fake Source/Renderer with counters): port the 31 tests of `service/tests/test_service.py` except `test_requested_product_is_part_of_the_cache_key`'s fallback-served half (keep its direct-request assertion); `TestProductValidatedBeforeDiscovery`; `TestStaleFallbackCachedTenMinutes`; `TestFallbackCounted`; `TestPublishedEntryUsedWhenFresh`; `TestPublishedEntryIgnoredWhenStale` (1 target, defaults: confirmed 181 s ago → normal discovery); `TestNonDefaultOptionsIgnorePublished`.
- [ ] **Step 2: Run** `go test ./internal/pipeline/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(pipeline): request pipeline core`.

### Task 25: Pipeline single-flight and deadlines
Kind: rewrite

**Files:**
- Create: `internal/pipeline/flight.go`, `internal/pipeline/flight_test.go`
- Modify: `internal/pipeline/pipeline.go`

**Interfaces — Produces:** `(*Pipeline) InFlight(key string) bool`; `(*Pipeline) RenderIdle(ctx context.Context, ref scan.ScanRef, format string) (rendered, spans360 bool, err error)` (pre-render mode via `q.AdmitIdle`; `rendered` false when not idle; `spans360` of the decoded sweep).

Behaviour (design §6.1): render single-flight per cache key with the waiter protocol (one mutex over a map key → {waiters, cancel}; join = increment + `DoChan` under the lock; leave = decrement, at zero `cancel()`, `group.Forget(key)`, delete, under the lock); flight context derived from `root` with its own deadline `RENDER_QUEUE_TIMEOUT + 60 s` (discovery flights: 30 s); each caller selects on its own `ctx.Done()`; cancellation of the flight only while it waits for admission/worker — once `Admit` returns, the render runs to completion under its deadline; after admission, re-check the cache; when a caller's ctx ends first it gets `*scan.Error{QueueFull,…}` if the flight had not yet been admitted, else `*scan.Error{Internal, "request deadline exceeded"}`.

- [ ] **Step 1: Tests**: `TestSingleFlightLeaderDisconnect` (two callers, first cancels after admission; second gets the payload; renderer called once); `TestSingleFlightJoinAfterLastLeaves` (`-race`, 1,000 iterations: last waiter leaves while a new caller joins; no `context.Canceled` reaches the new caller); `TestCancelBeforeWorkerOnly`; `TestCacheRecheckAfterAdmission`; `TestCallerDeadlineCodes` (deadline before admission → `queue_full`; after → `internal`; cache filled afterwards); `TestRenderIdleWhenBusy` (`rendered` false while an on-demand render is admitted).
- [ ] **Step 2: Run** `go test ./internal/pipeline/...` — Expected: FAIL (`undefined: (*Pipeline).RenderIdle`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(pipeline): single-flight without shared cancellation`.

### Task 26: HTTP API
Kind: rewrite

**Files:**
- Create: `internal/server/server.go`, `errors.go`, `scan.go` + tests
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces — Produces:** `server.New(p *pipeline.Pipeline, ready http.Handler, m *metrics.Instruments, version string, opts ...Option) http.Handler`; `server.WithHandlerDeadline(d time.Duration) Option` (default 50 s).

Huma v2 on `humago`: `GET /v1/scan/{site}` (query parameters, bounds and defaults exactly `app.py:181-201`; `encoding`, `source`, `format` validated in that order before the site, `app.py:202-211`; supplied PNG-only keys from the raw query; raw and base64 encodings `app.py:267-281`; `X-Radar-Metadata` on both; `m.Request` and `m.RenderDuration` recorded as `app.py:241-265`), `GET /health` and `GET /ready` (`app.py:118-156`, `Cache-Control: no-store` on `/ready`); spec at `/openapi.json`, docs at `/docs`; OpenAPI description states that views outside the basemap coverage boxes render without basemap layers (design §6.7.2). Overrides: no `$schema` in error bodies; validation failures → 400 `unsupported`, detail `invalid <field>: <msg>`; router 404/405 → envelope `unsupported` with the router's status; panics → `internal`. Handler context deadline from the option.

- [ ] **Step 1: Tests**: port every test of `service/tests/test_app.py`, `test_ready_route.py`, `test_metadata_contract.py`, and `test_matrix.py` (with fake sources/renderers); `TestScanSiteForms`; `TestUnknownSiteMakesNoS3Call`; `TestHumaOverrides` (no `$schema`; `width=10` → 400 `unsupported`; `/nope` → 404 envelope; `POST /health` → 405 envelope); `TestOpenAPIServed` (3.1, lists `/v1/scan/{site}`); `TestRadarclientAgainstServer` (`httptest` + `radarclient`: PNG, GeoJSON, base64 equivalence, a 400 → `ErrUnsupported`); `TestDeadlineReturnsEnvelope` (`WithHandlerDeadline(50ms)`, a blocked fake render → 503 `queue_full` envelope).
- [ ] **Step 2: Run** `go test ./internal/server/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement**; `go get github.com/danielgtaylor/huma/v2@latest && go mod tidy`.
- [ ] **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(server): Huma API with the v1 contract`.

### Task 27: Pre-render poller

**Files:** Create `internal/prewarm/prewarm.go` + test

**Interfaces — Produces:** `type Pipeline interface{ DiscoverFresh(ctx context.Context, source string, site radar.Site, product string) (*scan.ScanRef, error); KeyFor(ref scan.ScanRef, format string, opts scan.RenderOptions, minDBZ float64) string; Cached(key string) bool; InFlight(key string) bool; RenderIdle(ctx context.Context, ref scan.ScanRef, format string) (rendered, spans360 bool, err error); Publish(t config.Target, ref scan.ScanRef, at time.Time); Confirm(t config.Target, at time.Time) }` (declared here; `*pipeline.Pipeline` satisfies it); `type Recorder interface{ Prewarm(site, source, format, outcome string) }`; `prewarm.Run(ctx context.Context, p Pipeline, targets []config.Target, products map[string]string, interval, minRerender time.Duration, rec Recorder, now func() time.Time)` (products: source → default product; returns when ctx is done).

Behaviour: design §6.9 steps 1–5 (one target at a time; `Confirm` after every successful discovery; render when the identity changed, `complete` flipped, the locator grew and the last render's `spans360` was false, or the locator grew and `minRerender` passed since the last render **start**; cached → publish; in flight → outcome `in_flight`; `RenderIdle` not rendered → `skipped_busy`; nil ref → `no_scan`; error → `error`; success → `published`; nothing changed → `unchanged`; cycles never overlap). GeoJSON targets use `GEOJSON_MIN_DBZ` in `KeyFor`.

- [ ] **Step 1: Tests** (fake Pipeline, fake clock): `TestPublishesAfterRender`; `TestUnchangedConfirmsWithoutRender`; `TestPartialSweepRerendersEveryCycle`; `TestThrottleAfterFullSweep` (grown locator, `spans360` true: no render before 120 s from last render start; render after); `TestSkippedBusy`; `TestInFlightDefersPublish`; `TestNoScanAndError`; `TestOneTargetAtATime`; `TestStopsOnContextCancel`.
- [ ] **Step 2: Run** `go test ./internal/prewarm/...` — Expected: FAIL (`undefined: Run`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(prewarm): pre-render poller that publishes discovery`.

### Task 28: Readiness

**Files:** Create `internal/readiness/monitor.go`, `checks.go` + tests; `internal/readiness/smokedata/smoke_l2.bin`, `smoke_l3.nids` (copies of `testdata/fixtures/`, embedded)

**Interfaces — Produces:** `readiness.New(cfg config.Config, version string, q *queue.Queue, checks []Check) *Monitor`; `type Check struct{ Name, Kind string; Required bool; Run func(ctx context.Context) error }`; `(*Monitor) Start(ctx)`, `Snapshot() Document`, `Handler() http.Handler` (200 when ready, else 503, `Cache-Control: no-store`), `SetDraining()` (forces not ready), `Dependencies() map[string]bool`; check constructors `SitesTable()`, `BasemapData()`, `S3(name string, c *s3.Client, required bool)` (via `Probe`), `SmokeDecodeL2(required bool)`, `SmokeRender(png *png.Renderer)`, plus the built-in `render_queue` and `bootstrap`. Semantics and document shape as `readiness/*.py` (`READY_CACHE_SECONDS`, `READY_FAIL_ON_QUEUE_FULL`, `READY_QUEUE_SATURATED_SECONDS`, `READY_REQUIRE_SOURCES`).

- [ ] **Step 1: Tests**: port the tests of `service/tests/test_readiness_checks.py`, `test_readiness_model.py`, `test_readiness_monitor.py`, `test_readiness_wiring.py`, except those about `pyart_import`, `mpl_configdir`, `cartopy_cache`; `TestDrainingIsNotReady`.
- [ ] **Step 2: Run** `go test ./internal/readiness/...` — Expected: FAIL (`undefined: New`).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0.
- [ ] **Step 5: Commit** `feat(readiness): readiness monitor`.

### Task 29: The `radar` binary
Kind: rewrite

**Files:**
- Create: `cmd/radar/main.go`, `serve.go`, `healthcheck.go`, `memlimit.go` + tests
- Modify: `.taskfiles/go.yml`

`main.go` declares `var (version = "development"; commit = ""; date = "")`; `os.Args[1]` dispatch: `healthcheck` (GET `http://127.0.0.1:$PORT/health`, exit 0/1), `version` (prints `version`, `--json` prints `{"version","commit","date"}`), otherwise serve. `serve.go`: `config.Load(os.LookupEnv, runtime.GOMAXPROCS(0))` (error → stderr, exit 1); `slog` JSON handler at `config.SlogLevel`; `memlimit.go`: when `GOMEMLIMIT` is unset and `/sys/fs/cgroup/memory.max` holds a number, `debug.SetMemoryLimit(85%)` (go-standards §9.3; ledger ruling: set in code, not in the Dockerfile, because only the process can read its cgroup limit); startup log line with `main.py`'s footprint arithmetic using `const perRenderBytes` = the `B/op` of `BenchmarkRenderStorm` (Task 20) rounded up to the next 50 MiB; warning when `RENDER_WORKERS == 1` and `RENDER_QUEUE_TIMEOUT < 5s`; wiring of every package; API server on `PORT` (timeouts 5/10/55/120 s) and admin server on `ADMIN_PORT` (`/metrics`, 5/10/10/120 s); readiness `Start`; `prewarm.Run` when targets exist. Shutdown on SIGTERM/SIGINT: `SetDraining` → sleep `ShutdownDrain` → cancel the poller → `Shutdown` both servers with `ShutdownTimeout` → cancel the root context → exit 0. `.taskfiles/go.yml`: `GO_PKGS` += `./cmd/...`, `GO_FMT_PATHS` += `cmd`.

- [ ] **Step 1: Tests**: `TestBadEnvExitsNonZero` (build the binary in `t.TempDir()`; `PORT=""` and `PORT=0x10` → non-zero exit, stderr names `PORT`); `TestHealthcheckSubcommand` (against an `httptest` `/health` on a chosen port: exit 0; nothing listening: exit 1); `TestVersionJSON`; `TestShutdownSequence` (the serve function with fake listeners and a 1 s drain: `/ready` turns 503 before the listener closes; an in-flight request completes); `TestMemLimitFromCgroup` (a temp file standing in for `memory.max`: `1073741824` → 912680550; `max` → unchanged).
- [ ] **Step 2: Run** `go test ./cmd/radar/...` — Expected: FAIL (`no Go files` / undefined).
- [ ] **Step 3: Implement.** **Step 4: Run** GATE — Expected: exit 0 (now including `./cmd/...`).
- [ ] **Step 5: Commit** `feat(cmd): radar binary with graceful shutdown`.

### Task 30: Image, smoke and `radar-frames`
Kind: rewrite

**Files:**
- Create: `cmd/radar-frames/main.go`, `frames.go` + test
- Modify: `Dockerfile`
- Modify: `taskfile.yml`
- Modify: `.dockerignore`
- Modify: `go.mod`
- Modify: `go.sum`

`cmd/radar-frames` (cobra; `version`/`commit`/`date` vars): flags `--site` (default `KSGF`), `--frames` (default 20), `--from <base-url>`, `--out` (default `tools/viewer/frames`). Same outputs as `tools/viewer/frames.py`: clears `*.geojson` in `--out`; `--from` fetches one frame `f00.geojson` from `/v1/scan/<site>?source=l3&format=geojson` (checks 200 and `application/geo+json`); otherwise `level2.Source.History(site, base_reflectivity, frames)` and, per ref, download → decode → `ClipToRange(RANGE_LIMIT_KM default 230)` → `clutter.Mask` (GeoJSON floor 20) → `geojson.Render`, files `fNN.geojson`; `frames.json` = `{"site","icao","lat","lon","frames":[{"file","time","bbox","complete"}]}` with `indent=1`-equivalent formatting. The history consumer declares `type historyLister interface{ History(ctx context.Context, site radar.Site, product string, n int) ([]scan.ScanRef, error) }`.

`Dockerfile`: `golang:1.25` builder (`CGO_ENABLED=0`, `-trimpath`, `-ldflags "-s -w -X main.version=${RADAR_SERVICE_VERSION}"`, builds `./cmd/radar`) → `gcr.io/distroless/static-debian13:nonroot`; copies `/radar` and `NOTICE`; `EXPOSE 8080 9090`; `HEALTHCHECK CMD ["/radar","healthcheck"]`; `ENTRYPOINT ["/radar"]`. `.dockerignore`: stop excluding `go.mod`, `go.sum`, `*.go`, `internal/`, `radarclient/`, `cmd/`, `sites.json`; exclude `service/`, `tools/viewer/node_modules`, `testdata/`, `bin/`.

`taskfile.yml` edits: vars `CONTAINER_CLI` (default `docker`), `VIEWER_PORT` overridable (unchanged default); `build`: `{{.CONTAINER_CLI}} build -t {{.IMAGE}} .` (no `--platform`); `smoke:up`: `{{.CONTAINER_CLI}} run -d --name … -p {{.PORT}}:8080 -p 9090:9090 --stop-timeout 60 {{.IMAGE}}` (no `--platform`); `smoke:down` uses `{{.CONTAINER_CLI}}`; `smoke:wire`: `/metrics` probed at `http://localhost:9090/metrics`; the PNG check becomes `[ "$(head -c 4 /tmp/smoke.png | tail -c 3)" = "PNG" ]`; the bad-config check runs `{{.CONTAINER_CLI}} run --rm -e PORT=notanumber {{.IMAGE}}` (no `--platform`); `smoke:viewer`: `go run ./cmd/radar-frames --site {{.SITE}} --frames 1 --from http://localhost:{{.PORT}}` instead of `frames.py`, and the whole leg is skipped when `SMOKE_VIEWER=false`; `viewer`: `go run ./cmd/radar-frames --site {{.SITE}} --frames {{.FRAMES}}`.

- [ ] **Step 1: Test** `TestFramesFromHTTP` (`httptest` serving one GeoJSON with `X-Radar-Metadata`: `f00.geojson` equals the body; `frames.json` has the keys above and one entry).
- [ ] **Step 2: Run** `go test ./cmd/radar-frames/...` — Expected: FAIL (undefined).
- [ ] **Step 3: Implement**; `go get github.com/spf13/cobra@latest && go mod tidy`.
- [ ] **Step 4: Run** `for a in amd64 arm64; do GOOS=linux GOARCH=$a CGO_ENABLED=0 go build -o /dev/null ./cmd/...; done` — Expected: exit 0.
- [ ] **Step 5: Run** `CONTAINER_CLI=podman SMOKE_VIEWER=false task smoke` — Expected (ledger ruling: the pod has no browser for the viewer leg; the owner runs it on the Mac) these lines, in order: `ok  /health`, `ok  /ready reports ready`, `ok  /ready enumerates its dependencies`, `ok  /metrics exports dependency gauges`, `ok  real PNG …`, `ok  error envelope`, `ok  min_dbz rejected on png`, `ok  bad config exits non-zero`, then the client leg's passing tests. Read `/tmp/smoke.png` and describe it in the report.
- [ ] **Step 6: Run** FULL — Expected: exit 0.
- [ ] **Step 7: Commit** `feat(image): Go image, smoke and radar-frames`.

### Task 31: Performance gates
Kind: rewrite

**Files:**
- Create: `cmd/radar-perf/main.go`, `fetch.go`, `measure.go`, `turnover.go` + test; `tools/reference/perf_python.py`; `testdata/perf/l2.bin`, `l3.nids`, `refs.json`, `baseline-<arch>.txt`
- Modify: `taskfile.yml`
- Modify: `go.mod`
- Modify: `go.sum`

`cmd/radar-perf` (cobra; version vars): `fetch` (current complete L2 volume for KTLX via `level2.Source.History(…, 3)` newest complete, and the latest TLX N0B, to `testdata/perf/` with `refs.json`); `measure --runs 10` (per source × format: discovery live, download live, decode and render on the pinned bytes; prints Go benchmark-format lines `BenchmarkMiss/<source>-<format>/<stage> 1 <ns> ns/op` and the architecture); `turnover --minutes 10` (in-process pipeline with `PREWARM_TARGETS=KATX:l2:png,TLX:l3:geojson` against live S3; prints cache bytes, entries and evictions per minute). `tools/reference/perf_python.py` prints the same lines for the Python service on the same pinned bytes. `taskfile.yml`: `perf` (`go run ./cmd/radar-perf measure`), `perf:python`, `perf:compare` (alternates them 10 times into `go.txt` / `py.txt`, runs `go tool benchstat -format csv py.txt go.txt`), `perf:check` (`go test -run XXX -bench . -count 10 ./internal/... > new.txt`; `go tool benchstat -format csv testdata/perf/baseline-$(uname -m).txt new.txt`; fails when a row's delta is > +10% with p < 0.05; prints `no baseline for <arch>` and exits 0 when missing).

- [ ] **Step 1: Test** `TestCompareRowFails` (the CSV parser used by `perf:check`: a +12% p=0.01 row fails; +12% p=0.2 passes; −20% passes).
- [ ] **Step 2: Run** `go test ./cmd/radar-perf/...` — Expected: FAIL (undefined).
- [ ] **Step 3: Implement**; `go get -tool golang.org/x/perf/cmd/benchstat@latest && go mod tidy`.
- [ ] **Step 4: Run** `go run ./cmd/radar-perf fetch && task perf:compare` — Expected: a table for 4 source × format pairs × 4 stages. Gate (design §2 goal 2): no stage of Go significantly slower than Python (p < 0.05 and > 5%). A failure is recorded as a ledger ruling with the table and the run continues (the gate decides the deferred cut-over, not this run).
- [ ] **Step 5: Run** `go run ./cmd/radar-perf turnover --minutes 10` — Expected: per-minute lines; copy them into the report.
- [ ] **Step 6: Run** `go test -run XXX -bench . -count 10 ./internal/... > testdata/perf/baseline-$(uname -m).txt && task perf:check` — Expected: exit 0. Update `perRenderBytes` in `cmd/radar/serve.go` if `BenchmarkRenderStorm`'s `B/op` changed.
- [ ] **Step 7: Run** GATE — Expected: exit 0. **Commit** `perf: no-regression gates and benchmark baseline`.

---

## Deferred: cut-over (not part of this run)

Design §11 item 7 runs after the Task 31 comparison passes and the owner signs off the golden images (Task 20) at the PR review. It deletes `service/`, the Python legs of `taskfile.yml`, `uv.lock`, `tools/viewer/frames.py`, and updates `.claude/CLAUDE.md` and `docs/running-the-container.md`; it is planned separately.

## Parked gate findings

- Plan gate pass 1, Significant 11 (byte-for-byte metadata): resolved by relaxing Global Constraint to JSON-equal; reason: Python's `0.0` float repr has no Go equivalent in `encoding/json`, and every consumer parses JSON.
- Plan gate pass 1, Minor 8 (PNG ≤ 2 s asserted nowhere): measured and reported by Task 31, not asserted in a unit test (timing on shared hardware is noise).
