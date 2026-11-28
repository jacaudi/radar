# radar Go client — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship `github.com/jacaudi/radar/radarclient` (`package radarclient`) — a typed Go client for the v1 wire contract, with the site table embedded, the six-code error model, a per-status retry table, and both encodings — so DRAS and Stormglass can compile against it today via a `replace` directive.

**Architecture:** A root `package radar` owns `//go:embed sites.json` and the site table, because `go:embed` cannot reach a parent directory and `sites.json` must stay at the repository root for the Python wheel. `package radarclient` in `radarclient/` imports it and re-exports three functions. Options are functional and write straight into `url.Values`, so key presence *is* the "was it supplied" fact — that is how `min_dbz`'s tri-state is expressed with no pointers. Two sealed option interfaces (`PNGOption`, `GeoJSONOption`) make a format/parameter mismatch a compile error; the constructors return concrete struct types that satisfy one or both. The transport stack is `otelhttp.NewTransport(httpretry.New(base))`, where `internal/httpretry` is a structural port of DRAS's retry transport: its global `MaxAttempts` is replaced by a per-status attempt table.

**Tech Stack:** Go 1.25 (module targets `go 1.25`; the host toolchain is 1.27.1), `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp`, `golangci-lint` v2 built with the go-tricorder plugin (`bin/custom-gcl`, go-standards §8.5), `govulncheck`, `go-task`. Python side unchanged: 3.12, `uv`, pytest.

**Spec:** docs/designs/2026-09-22-radar-go-client-design.md

**Run contract:**
- Integration when the branch is done: **(a) merge locally into the base branch**, then remove the worktree. Executed by `superpowers:finishing-a-development-branch` in the workflow's Phase 5, **not** by a task in this plan.
- Base branch: `main`
- Remote and forge: **none — this repository has no `origin` remote**; option (b) is unavailable and no push may be attempted.
- Repository the user owns: yes (`github.com/jacaudi/radar`), but with no remote configured.
- Direct push to the base branch: **never**
- Branch name: `feat/radar-go-client`; worktree at `.worktrees/feat/radar-go-client`
- Sanctioned test command: `task test`
- Sanctioned environment: host toolchain (no `.devcontainer/`)
- New dependencies: **allowed, pinned, named in each builder's report.** Exactly one *direct* module dependency: `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.71.0`. `go.opentelemetry.io/otel`, `go.opentelemetry.io/otel/metric` and `go.opentelemetry.io/otel/trace` (all `v1.46.0`) arrive as **indirect** requirements of it — the run contract named them as dependencies, and the measured resolution (Task 7) shows the client imports none of them directly. Host tools `golangci-lint` (2.13.2) and `govulncheck` are already installed, and the go-tricorder checkout is at `/Users/acaudill/Projects/github/go-tricorder`; `bin/custom-gcl` is built inside the repository by `task go:gcl:build`. Nothing is installed on the host.
- Boundaries: 8 hours wall clock; dispatch cap `6 × tasks + 6` = **72**; 2 hours without a task completing
- Worktree after merge: remove it

---

## Amendment 2026-09-30 — go-standards.md is binding

**Read this before any task. Where it and the text below disagree, this section wins.**

During execution the controller ruled that the plan's literal code beat `~/.config/reference/go-standards.md` where the two disagreed (the standard was revised on 2026-09-27, after this plan's gate). The user reversed that ruling: **"go-standards.md is the standard, follow it."** The plan's Go code had been gated against stock `golangci-lint` with six linters. Assembled in a scratch module and linted with go-tricorder's baseline — the config go-standards §8.5 names — it produced **81 findings**. This amendment brings the plan in line.

### Decisions the user made (2026-09-30)

| Question | Decision |
|---|---|
| `package radarclient` in `client/` fails `package-directory-mismatch` | **The directory is `radarclient/`.** The import path is `github.com/jacaudi/radar/radarclient`; the package identifier is unchanged |
| Five approved design choices fail the baseline | **Change the code to conform.** Details in the next table |
| How the plan is revised | **Amend, one narrow re-gate, continue.** No full rewrite, no three-way re-gate |
| Taskfile scope | **The Go leg plus `task ci`.** `.taskfiles/go.yml`, included as `go:`; Python tasks stay in `taskfile.yml`. `.taskfiles/repo.yml` and a Python taskfile are a later github-actions-align pass |

### What changed in the design, and what did not

| Finding | Resolution | In task |
|---|---|---|
| `ireturn` ×8 — every `WithX` returned an interface | Constructors return three exported **struct** types: `SharedOption`, `PNGOnlyOption`, `GeoJSONOnlyOption`. Each holds one unexported func, so the interfaces stay sealed — an exported func type would let a consumer convert its own func and write any query key, including the excluded `view`. `PNG` and `GeoJSON` still **accept** `PNGOption` / `GeoJSONOption`. The design's union interface `Option` is **removed**: nothing accepts or returns it any more. The compile-error guarantee holds, and the message still contains `missing method applyGeoJSON` (measured) | 5, 9 |
| `libpanic` ×2 — `panic` in library code | The panic moves into `mustParseSites`, which tricorder exempts by name. `loadSites` stays a lazy `sync.OnceValue`, as design §8 says | 1 |
| `gochecknoglobals` on `loadSites` | One justified `//nolint:gochecknoglobals` — memoization needs one package-level value, and go-standards §5.4 names the pure `var x = f()` form | 1 |
| `gochecknoglobals` on `sentinelForCode` | The map becomes the function `sentinelFor(code string) error`, a `switch` whose default is `ErrInternal`. Task 3's `len(sentinelForCode)` assertion is removed with it; the six-row and unrecognized-code tests already cover the mapping | 3 |
| `gocyclo` — `RoundTrip` is 23 as copied, the limit is 15 | Three blocks move out of `RoundTrip` unchanged into `bufferBody`, `attempt` and `sleep`, which lands it at 15. The port is no longer line-diffable against DRAS inside that function; its exported surface and the thirteen ported tests are unchanged | 6 |
| `gocritic` `httpNoBody` — requests built with a nil body | Requests carry `http.NoBody`. The DRAS transport buffers any non-nil body, which would hide from `net/http` that the request is replayable, so `bufferBody` leaves `http.NoBody` alone — a fourteenth `httpretry` test covers it | 6, 7 |
| go-standards §11.2 — package comments live in `doc.go` | `doc.go` for `package radar` and for `httpretry`, alongside the one `radarclient` already had | 1, 6 |
| go-standards §8.1 — a `test-integration` task | `.taskfiles/go.yml` gains `test-integration`; `smoke:client` calls it | 11 |
| `httptimeout` — `http.Client` with no `Timeout` | **Kept at zero**, with `//nolint:tricorder // httptimeout: …`. A single deadline shared across retries would let one slow attempt starve the budget; `httpretry.PerAttemptTimeout` bounds each attempt | 7 |
| go-standards §15.1's `ResponseHeaderTimeout: 10s` | **Still zero.** Not lint-enforced. It would abort every PNG render (10–16 s before the first byte). This is the one place the branch knowingly departs from §15.1's template; the ruling below stands | 7 |
| go-standards §8.6 fuzzing | The plan's ruling "no fuzz targets" is **withdrawn**: `decodeMetadata` decodes untrusted bytes, so Task 4 gains `FuzzDecodeMetadata`. The "no `goleak`" half stands on §8.6's own scope — this module starts no goroutines | 4 |
| go-standards §2 / §8.1 examples | Task 7 gains one `ExampleClient_GeoJSON` in the external `radarclient_test` package with an `// Output:` comment | 7 |

### Names that changed everywhere

The text below has already been rewritten to these. They are listed so a stale reference anywhere else (a report, the design, a comment) can be translated.

| Was | Is |
|---|---|
| `client/` | `radarclient/` |
| `./client/...` | `./radarclient/...` |
| `github.com/jacaudi/radar/client` | `github.com/jacaudi/radar/radarclient` |
| `task test:go` / `lint:go` / `fmt:go` | `task go:test` / `go:lint` / `go:fmt` |
| `task test:py` / `lint:py` / `fmt:py` | `task py:test` / `py:lint` / `py:fmt` |
| `GO_PKGS` in `taskfile.yml`'s `vars:` | `GO_PKGS` and `GO_FMT_PATHS` in `.taskfiles/go.yml`'s `vars:` |
| `go vet` + stock `golangci-lint run`, "no findings" | `task go:lint` → `bin/custom-gcl run`, ending `0 issues.` |
| `go test` | `go test -race` in `task go:test`; a bare `go test` in a `Run:` line is still valid for a focused run |
| — | `task ci`: `py:lint`, `py:test`, then `go:ci` (`fmt:check`, `tidy:check`, `lint`, `vuln`, `test`) |

### How to read the code blocks now

1. **Every task carries code that was assembled, built, linted with `bin/custom-gcl` and run under `-race` in a scratch module on 2026-09-30: `0 issues.` across all three packages, 54 tests green.** Transcribe it. If the lint gate reports a finding on transcribed code, that is a defect in this plan: fix the code to satisfy the linter, keep the behaviour, and say so in the report.
2. **Task 6 works in two phases.** Its two files are copied from DRAS, which has never been linted under this config. Step 5's hunks reach a transport that is correct and tested; Step 7a then replaces `transport.go` with the lint-clean form, given in full, test-first for the one behaviour it adds.
3. **Tests keep every assertion.** A builder may change *how* a test does something to satisfy a finding — `t.Context()`, `bytes.Equal`, `exec.CommandContext`, `http.NoBody`, closing a response body, a helper's parameter order — and must not change *what* it asserts: no deleted case, no loosened bound, no added skip, no renamed test.
4. **Suppression.** A `//nolint` is allowed only where this plan names it, or for `errcheck` on a read-only `Close` or a best-effort drain (go-standards §4.4), always as `//nolint:<linter> // <why>`. For a tricorder rule the form is `//nolint:tricorder // <rule>: <why>`. Every `//nolint` a builder adds is listed in its report. **Nobody edits `.golangci.yml` or `.custom-gcl.yml` after Task 1, and nobody adds an exclusion.**
5. **Counting tests.** The Baseline table counts `func Test` declarations. Count them with `grep -c '^--- PASS: Test'` over `go test -v` output; Task 4's fuzz target and Task 7's example print their own `--- PASS:` lines and are not in the table.

### Measured, 2026-09-30

- `golangci-lint custom` with the `path:` plugin builds `bin/custom-gcl` (v2.14.0 + tricorder) in 10.5 s; it clones golangci-lint over the network.
- With every task as written below: `bin/custom-gcl run . ./radarclient/... ./internal/...` → `0 issues.`; `go vet -tags integration` clean; `go test -race` green for all three packages, 54 `Test` functions; `go mod tidy -diff` exit 0; `govulncheck` → `No vulnerabilities found.`; `FuzzDecodeMetadata` ran 11.9 M executions in 30 s with no failure.
- An independent reviewer then carried out Tasks 1–9, Task 10's Go half and Task 11 Steps 1–5 literally, one commit state at a time. That found what linting the assembled module could not: at Task 5's commit `GeoJSONOption` was named nowhere and `iface` reported it unused (fixed by Task 5's zero-value subtest), and Task 6's first split of `RoundTrip` stopped at 16.
- `internal/httpretry` as copied from DRAS: 30 findings; after Step 3 and Step 5, the remainder are all in `transport.go` (Task 6 Step 7a).
- go-tricorder is unpublished (no remote, no tags), so `.custom-gcl.yml` uses `path:` to the local checkout, as its README instructs until `v0.1.0` exists. That absolute path is machine-specific and is a follow-up to flip on publication.

### Follow-ups this amendment does not do

- `.taskfiles/repo.yml` (hadolint, yamllint, actionlint) and a Python taskfile — the rest of the github-actions-align contract.
- A repository `README.md` (go-standards §11.1); none exists today.
- Replacing `.custom-gcl.yml`'s `path:` with `version: v0.1.0` once go-tricorder is published. Until then the gate is not pinned to a go-tricorder revision: `bin/custom-gcl` is built once per change to `.custom-gcl.yml` from whatever that checkout's HEAD is, and a later go-tricorder rule could report code that is clean today. Task 1 records the revision it built from.

---

## Global Constraints

Copied from the spec and from the repo's `.claude/CLAUDE.md`. Every task's requirements implicitly include this section.

1. **`go 1.25` is the module's target, and the ceiling for language and stdlib features.** `errors.AsType[T]` (1.26) and `new(val)` (1.26) are **not available** — use `errors.As` with a declared variable, and `x := v; &x` if a pointer to a value is ever needed. Everything up to and including 1.25 *is* expected: `any`, `errors.Is`/`errors.Join`, `min`/`max`, `slices`/`maps`/`cmp`, `sync.OnceValue`, `for i := range n`, `t.Context()` in tests, `b.Loop()` in benchmarks, `strings.SplitSeq` when iterating, `wg.Go`. Note that `go get` normalises the directive to `go 1.25.0` the first time it runs (Task 7); that is expected and must be committed as written.
2. **`package radarclient` in directory `radarclient/`.** Not `package client`, and not directory `client/` — the baseline's `package-directory-mismatch` requires the two to match (amended 2026-09-30). The root package is `package radar` in the repository root directory.
3. **`sites.json` does not move.** `service/pyproject.toml:37-38` force-includes it from the repository root into the wheel. `//go:embed ../sites.json` does not compile (`invalid pattern syntax`); the embed lives in the root package.
4. **The Go package list is always explicit, never `./...`.** `task smoke` runs `npm install` under `tools/viewer/`, and the Go tool walks `node_modules/` from the repository root. The list is **staged**, because `go vet`/`go test` hard-fail on a pattern whose directory does not exist: it is `. ./radarclient/...` from Task 1, and Task 6 widens it to `. ./radarclient/... ./internal/...` in its Step 2, immediately after its Step 1 creates `internal/`. Never widen it earlier and never narrow it later.
5. **`task ci` is the merge gate across BOTH languages** and must be clean: `py:lint`, `py:test`, then `go:ci` (`fmt:check`, `tidy:check`, `lint`, `vuln`, `test`). `task test` and `task lint` remain as aggregates over a `py:` leaf and a `go:` leaf; the Python leaves keep `dir: service/` and are byte-for-byte today's commands.
6. **Pristine output on both sides.** `task py:test` passes with 0 warnings; do not widen `filterwarnings` in `service/pyproject.toml` and do not add `filterwarnings = ["error"]`. `task go:lint` runs `bin/custom-gcl run` over `GO_PKGS` and must end `0 issues.`; `task go:test` runs with `-race`.
7. **The lint gate is go-tricorder's baseline** (go-standards §8.5): `.golangci.yml` is a copy of `go-tricorder/config/golangci.yml` with goimports' `local-prefixes` set to this module, loaded by `bin/custom-gcl`, which `task go:gcl:build` builds from `.custom-gcl.yml`. The stock `golangci-lint` cannot load it. Nobody edits either file after Task 1 and nobody adds an exclusion; a finding is fixed in the code. A `//nolint` is allowed only where this plan names it, in the form `//nolint:<linter> // <why>`.
8. **TDD, every task.** Write the failing test first, show the failing output, and the test must fail *for the reason the task exists*. A test that would pass against the previous commit is not a gate.
9. **The client logs nothing.** go-standards §7 forbids package-level loggers in library code. The ported transport's `slog.Debug` call is **deleted**, not replaced by a `Logger` field.
10. **The request URL never reaches error text.** `*url.Error` embeds the full `scheme://host/path?query`; Stormglass strips the sidecar URL from everything it emits (`proxy.go:239-249`). Transport errors are wrapped as `radar GET <path>: <inner>` with the `*url.Error` shell unwrapped away, so no scheme, no query string and no full URL survives. A stdlib `*net.OpError` underneath may still name `host:port` — see the ruling below; that is deliberate and is the limit of this constraint.
11. **The client validates no ranges.** The service enforces every bound (`app.py:186-200`) and answers `400 unsupported`. Duplicating `width`/`height`/`range_km`/`center_*`/`min_dbz` bounds, or the `DEFAULT_*` values from `model.py:19-23`, across a network boundary is forbidden — they go stale in silence.
12. **`view` is not exposed.** `views.py:40-51` silently ignores an unknown station/view combination, so a typo returns 200 with a default-framed render. A caller that needs it builds the request with `net/http`.
13. **Every task ends in a commit.** A task that cannot reach its commit leaves the worktree dirty; the next task must not start until it is clean.
14. **Every `Run:` command in this plan is issued from the WORKTREE ROOT** — the directory holding `go.mod`, `taskfile.yml` and `sites.json` — unless the command itself begins with `cd`. The shell's working directory does not persist between commands in this harness, so re-establish it if you are unsure; `go test`/`go vet` resolve `./radarclient/...` relative to it, and `task` resolves each task's own `dir:`.
15. **`git -c commit.gpgsign=false` is the standing remedy if signing fails** (1Password's agent is often not reachable from this shell). Re-signing happens before the merge, not inside a task.

## Rulings already made (do not relitigate)

| Ruling | Why | Cost if wrong |
|---|---|---|
| `ResponseHeaderTimeout` on the default base transport is left at **zero (unbounded)**, despite go-standards §15.1 showing `10 * time.Second` | A PNG render takes 10–16 s native and ~40 s under Rosetta *before the first response byte*, plus up to `RENDER_QUEUE_TIMEOUT=10` s of queue wait. A 10 s response-header timeout would abort every single render. The real bound is `httpretry.Transport.PerAttemptTimeout` (60 s), which §15.1's field exists to provide | Setting it to 10 s makes the client unable to complete any PNG request; this is the single most likely way to ship a broken client |
| `http.Client.Timeout` stays **zero** | A single deadline shared across retries lets one slow attempt starve the whole budget. DRAS's existing reasoning (`client.go:49-52`), carried forward. The per-attempt deadline is the bound | Retries become useless: the first slow attempt consumes the entire budget |
| The design's "the other eight tests port unchanged" is **imprecise**: DRAS's test file has **eleven** `func Test` declarations and eleven `MaxAttempts:` literals, a field this port removes — so two need full rewrites, one needs renaming, and the remaining eight need that one line deleted | Measured against `dras/dras/internal/httpretry/transport_test.go`. Two need full rewrites (§6.1); a third, `TestRoundTrip_PerAttemptTimeoutGivesUpAfterMaxAttempts`, still passes but its name now names a field that does not exist | A builder transcribing "unchanged" gets a compile error and has to invent the fix |
| The local `IsValidSite` guard returns `&APIError{Code: "unknown_site", Status: 400}` | `STATUS_FOR_CODE["unknown_site"]` is 400 (`errors.py:24`), so a caller branching on `Status` sees the same value whether the guard fired locally or the service answered. The alternative — `Status: 0` — makes the local path distinguishable for no consumer that exists | A caller reading `Status` cannot tell a zero-round-trip rejection from a served 400; nothing today wants to |
| Only `otelhttp` is a **direct** dependency; `otel`, `otel/metric` and `otel/trace` land as indirect | Measured: a scratch module on `go 1.25` importing only `otelhttp` resolves `otelhttp v0.71.0` with `otel*/v1.46.0` marked `// indirect`. §9 defines no test that produces or inspects a span, so nothing imports them | If a later task needs a real exporter, one `go get` promotes them; nothing else changes |
| ~~`golangci-lint` config is stock v2 with six linters~~ **Superseded 2026-09-30:** the config is go-tricorder's baseline, loaded by `bin/custom-gcl` | The user: "go-standards.md is the standard, follow it." §8.5 names this config; the stock six-linter file let 81 findings through | A finding the baseline reports is fixed in code, never by editing the config |
| No `goleak` (go-standards §8.6). ~~No fuzz targets~~ **withdrawn 2026-09-30:** Task 4 adds `FuzzDecodeMetadata` | §8.6 scopes `goleak` to packages that start goroutines, and this module starts none — `httpretry` uses `time.NewTimer` and `context`, both synchronous within `RoundTrip`. §8.6 scopes fuzzing to decoders of untrusted bytes, which `decodeMetadata` is | Goroutine leaks in the transport would go uncaught; the port is code already running in DRAS |
| `Timeout` is applied as `PerAttemptTimeout` and the retry transport's `InitialBackoff`/`MaxBackoff` are fixed at 1 s / 30 s, not configurable | One policy, one caller (§6.1). YAGNI: no present consumer sets them | A consumer wanting a different backoff must fork; none does |
| The contract fixture is **committed**, not generated at test time | `go:test` must not depend on `py:test` having run; the taskfile's aggregate does not order them for that purpose | A field renamed in `model.py` without regenerating the fixture fails the Python half — which is exactly the gate |
| Transport errors keep their inner error, so a `*net.OpError` underneath may name `host:port`. Only the request URL is stripped | The design cites Stormglass's scrubber as precedent, but that scrubber **discards the inner error entirely** (`proxy.go:239-249` returns a fixed string). Stormglass is an app proxying to end users; this is a library, and destroying the chain would take `errors.Is(err, context.DeadlineExceeded)` and every other transport predicate away from both consumers. The thing the design actually asks to remove — the URL with its path and query — is removed | A consumer that logs client errors verbatim may record the sidecar's host and port. Neither consumer exposes those logs publicly, and Stormglass's own scrubber still runs on its side |
| `defaultBaseTransport` sets `MaxIdleConnsPerHost = 10`, `MaxConnsPerHost = 25`, `DialContext` at 5s and `TLSHandshakeTimeout` at 5s, beyond design §6.3's `Clone()` + TLS 1.3 | §6.3 names the TLS floor and the pool-sharing problem but not the numbers; these are go-standards §15.1's. `ResponseHeaderTimeout` is the one §15.1 field that conflicts with a 10-16s render, and it alone is left at zero | `MaxConnsPerHost = 25` caps concurrency against one service. A consumer firing more than 25 concurrent scans would queue client-side — but the service has no render coalescing and `.claude/CLAUDE.md` already says not to fire parallel requests at one site |
| `DefaultTimeout`'s application to a zero `Config.Timeout` is asserted as a **constant**, not behaviourally | The branch is `if perAttempt <= 0 { perAttempt = DefaultTimeout }`. Discriminating its outcome — a 60s per-attempt deadline — from the mutation that deletes it — `PerAttemptTimeout: 0`, which `httpretry` reads as *no* deadline — requires a test that runs for 60 seconds. `TestTimeout_BoundsEachAttemptRatherThanTheCall` proves the value flows from `Config.Timeout` into `PerAttemptTimeout`; the constant assertion pins the number. Inventing a test that passes under both readings would be worse than admitting the gap | If the defaulting branch were deleted, a caller leaving `Timeout` zero would get no per-attempt deadline at all, and one hung connection would hang the call until the caller's own context fired |
| `New` also rejects a BaseURL with no host (`http:///`), a fourth failure mode beyond design §3.1's three | §3.1 lists empty, unparseable and wrong-scheme. `http:///` parses cleanly, passes the scheme check, and then builds requests to nowhere — the error it produces without this check is a transport failure at call time rather than a message at wiring time, which is the whole reason §3.1 has `New` return an error instead of panicking | A `BaseURL` form the design did not enumerate is rejected. No caller can want it |
| `maxErrorBodyBytes = 64 KiB` caps the error-body read and the connection-reuse drain; the **payload** read stays unbounded | An ingress can answer with an arbitrarily large HTML page, and the drain exists only to return the connection to the pool. The payload's size is the service's own `MAX_PAYLOAD_BYTES` contract, and a second limit here would be that constant copied across a network boundary — the thing Global Constraint 11 forbids | A hostile or broken server can make the client allocate the whole payload. That is the same trust the caller already places in it by asking for a render |

## Failure and rollback behaviour

Applies to every task; no task repeats it.

- **`task test` goes red mid-task** and the failure is in code this task wrote: fix forward. If the failure is in a test this task did not touch, the task has broken something out of scope — `git restore` the working tree to the task's starting commit and re-approach.
- **`task lint` fails:** fix forward. `task fmt` is safe to run. `bin/custom-gcl run --fix` is **not** — it may rewrite code this plan specifies verbatim.
- **A step's `Expected:` does not match and the step has no stated branch for that outcome:** stop and report `BLOCKED` with the actual output. Do not improvise.
- **`go mod tidy` cannot reach the module proxy** (Task 7): report `BLOCKED`. Do not vendor, do not hand-write `go.sum`, do not drop `otelhttp` and ship an un-instrumented transport.
- **Docker is unreachable** (Task 11 only): `docker info` fails → commit the task's code and report `PAUSED — Docker unavailable`. Never install or start a daemon, and never mark Task 11 complete without `task smoke` having run: it is the only thing that proves the client works against real data.
- **The DRAS source repository is missing or changed** (Task 6 only): report `BLOCKED`. Task 6's Step 1 is the copy and Step 2 is the `.taskfiles/go.yml` widening, in that order, so a failure here has edited nothing. Do not write the retry transport from scratch — the port's value is that its behaviour and its tests come from code already running in DRAS.
- **`task smoke` exceeds a foreground command's limit** (Task 11): run it detached and poll its log, as that step specifies. A timed-out foreground call is not a smoke-test failure.
- **Task 1's taskfile split breaks the Python leg:** `git checkout HEAD -- taskfile.yml` restores it; nothing else in that task touches an existing file except `.dockerignore` and `.gitignore`, which are only appended to.
- **Every task ends in a commit.** A task that cannot reach its commit leaves the worktree dirty.

## Baseline

`task py:test` is green at the branch point with **370 tests, 0 warnings** (`task test` on `main` at `a7e1879`). Every task's Python expectation is "370 passed" until Task 10, which adds one.

Go test counts by task, cumulative, counted from the `func Test` declarations in this document:

| After task | Go tests added | Go total |
|---|---|---|
| 1 | 2 | 2 |
| 2 | 5 | 7 |
| 3 | 4 | 11 |
| 4 | 5 | 16 |
| 5 | 5 | 21 |
| 6 | 14 | 35 |
| 7 | 16 | 51 |
| 8 | 1 | 52 |
| 9 | 1 | 53 |
| 10 | 1 (+1 Python) | 54 |
| 11 | 0 (1 more behind `//go:build integration`, so 55 declared, 54 run) | 54 |

A *lower* count than the table is a stop; a higher one should be explained in the report. Count with `grep -c '^--- PASS: Test'`: Task 4's `FuzzDecodeMetadata` and Task 7's `ExampleClient_GeoJSON` print their own `--- PASS:` lines and are not in this table.

---

## File structure

| File | Responsibility |
|---|---|
| `go.mod`, `go.sum` | The module, `go 1.25`, one direct dependency |
| `.golangci.yml`, `.custom-gcl.yml` | go-tricorder's baseline config, and the recipe that builds `bin/custom-gcl` to load it |
| `.taskfiles/go.yml` | The Go leg: `GO_PKGS`, `go:lint`, `go:test`, `go:fmt`, `go:ci` |
| `sites.go`, `sites_test.go` | `package radar`: the embed, the table, `NearestSite`, `IsValidSite` |
| `radarclient/errors.go` | The six sentinels, `APIError`, `sentinelFor` |
| `radarclient/metadata.go` | `Metadata` and the one decoder both encodings use |
| `radarclient/options.go` | `Source`, `Encoding`, the two option interfaces, the three concrete option types, eight `WithX` |
| `radarclient/fuzz_test.go`, `radarclient/example_test.go` | `FuzzDecodeMetadata` (go-standards §8.6) and `ExampleClient_GeoJSON` (§8.1) |
| `radarclient/client.go` | `Config`, `New`, the transport stack, `PNG`, `GeoJSON`, `Scan`, response decoding |
| `radarclient/sites.go` | Three one-line re-exports of the root package |
| `radarclient/testdata/badopts/` | A package that must NOT compile; drives §9.5's `go vet` assertion |
| `radarclient/client_integration_test.go` | `//go:build integration`; the `smoke:client` leg (go-standards §8.1's suffix) |
| `internal/httpretry/transport.go` | The ported transport with the per-status attempt table |
| `taskfile.yml` | `py:` leaves, the `go:` include, the aggregates, `ci`; `smoke:client` |
| `service/tests/fixtures/metadata_envelope.json` | The committed contract fixture |
| `service/tests/test_metadata_contract.py` | The Python half of the contract test |

---

### Task 1: The module, the embed, the lint gate, and the two-language taskfile

**Kind:** rewrite — Step 10 replaces `taskfile.yml`'s four gate tasks wholesale. `.dockerignore` and `.gitignore` are appended to. Everything else is new.

*Rewritten 2026-09-30 by the conformance amendment: the lint gate is go-tricorder's baseline through `bin/custom-gcl`, the Go tasks live in `.taskfiles/go.yml`, and the client package directory is `radarclient/`.*

**Files:**
- Create: `go.mod`
- Create: `.custom-gcl.yml`
- Create: `.golangci.yml` (a copy of go-tricorder's baseline, one line changed)
- Create: `.taskfiles/go.yml`
- Create: `doc.go`
- Create: `sites.go`
- Create: `radarclient/doc.go`
- Test: `sites_test.go`
- Modify: `taskfile.yml` (the `test`, `lint`, `fmt`, `sync` tasks; a new `includes:` block; a new `ci` task)
- Modify: `.dockerignore`
- Modify: `.gitignore`

**Files: Modify:** `taskfile.yml`, `.dockerignore`, `.gitignore`

**Interfaces:**
- Consumes: nothing.
- Produces: module path `github.com/jacaudi/radar`; `package radar` at the repository root with an unexported `loadSites` (a `sync.OnceValue` returning `siteTable`), the unexported `mustParseSites(raw []byte) siteTable` it calls, and the unexported types `site{Code, ICAO string; Lat, Lon float64}` and `siteTable{ordered []site; index map[string]site}`; and `package radarclient` in `radarclient/`, holding only its package comment. Task 2 adds the distance helper, the normalizer and the exported lookups. `task go:test`, `task go:lint`, `task go:fmt`, `task go:fmt:check`, `task go:tidy:check`, `task go:vuln`, `task go:ci`, `task ci` and the variables `GO_PKGS` / `GO_FMT_PATHS` (in `.taskfiles/go.yml`) become available to every later task.

- [ ] **Step 1: Create the module file**

Create `go.mod` with exactly this content:

```
module github.com/jacaudi/radar

go 1.25
```

- [ ] **Step 2: Create the lint gate's two config files**

go-standards §8.5: the linter is `golangci-lint` built with the go-tricorder plugin. The stock binary cannot load the baseline config (`plugin "tricorder" not found`).

Create `.custom-gcl.yml` with exactly this content:

```yaml
# Builds bin/custom-gcl: golangci-lint with the go-tricorder plugin (go-standards §8.5).
# `path:` points at a local go-tricorder checkout because the module is not published yet;
# replace that line with `version: v0.1.0` once it is (go-tricorder README, Quick Start).
# Keep `version:` in step with go-tricorder's pins.
version: v2.14.0
name: custom-gcl
destination: ./bin
plugins:
  - module: github.com/jacaudi/go-tricorder
    import: github.com/jacaudi/go-tricorder/plugin
    path: /Users/acaudill/Projects/github/go-tricorder
```

Then create `.golangci.yml` by copying the baseline and pointing goimports at this module. Both commands, from the worktree root:

```bash
cp /Users/acaudill/Projects/github/go-tricorder/config/golangci.yml .golangci.yml
perl -pi -e 's#^(\s+- )github\.com/jacaudi/go-tricorder$#${1}github.com/jacaudi/radar#' .golangci.yml
```

Run: `rtk proxy sh -c "diff /Users/acaudill/Projects/github/go-tricorder/config/golangci.yml .golangci.yml"`
Expected: exactly one changed line, under `formatters.settings.goimports.local-prefixes` — `- github.com/jacaudi/go-tricorder` became `- github.com/jacaudi/radar`. `diff` exits 1 when files differ; that is the expected exit here. Any other difference means the copy was edited by hand: redo it.

If `/Users/acaudill/Projects/github/go-tricorder/config/golangci.yml` does not exist, report BLOCKED. Do not write a linter config from memory.

`path:` does not pin a revision of go-tricorder, so record which one this gate is built from.

Run: `git -C /Users/acaudill/Projects/github/go-tricorder rev-parse --short HEAD`
Expected: a short SHA. Put it in your report, together with whether `git -C /Users/acaudill/Projects/github/go-tricorder status --short` printed anything. Neither is a stop.

- [ ] **Step 3: Create the Go taskfile**

Create `.taskfiles/go.yml` with exactly this content:

```yaml
# Go module — checks fail on drift, never fix it. From the github-actions-align template, with
# two deliberate deviations: lint and fmt run through bin/custom-gcl (golangci-lint built with
# the go-tricorder plugin, go-standards §8.5), and every command names its packages explicitly.
version: '3'

vars:
  # Explicit, never ./... — task smoke runs npm install under tools/viewer/ and the Go tool
  # would walk node_modules/ from the repository root.
  #
  # `go vet`/`go test` HARD-FAIL on a pattern whose directory does not exist
  # ("lstat ./internal/: no such file or directory", exit 1) — unlike a directory that merely
  # holds no .go files, which is a warning and exit 0. So this list names only what exists;
  # Task 6 widens it when it creates internal/.
  GO_PKGS: ". ./radarclient/..."
  # The same set as files and directories, for the formatter. Widened alongside GO_PKGS.
  GO_FMT_PATHS: "*.go radarclient"

tasks:
  ci:
    desc: All Go checks
    cmds:
      - task: fmt:check
      - task: tidy:check
      - task: lint
      - task: vuln
      - task: test

  gcl:build:
    desc: Build bin/custom-gcl (golangci-lint + tricorder) when .custom-gcl.yml changes
    sources:
      - .custom-gcl.yml
    generates:
      - bin/custom-gcl
    cmds:
      # Clones golangci-lint over the network; sources/generates skip it when nothing changed.
      # After pulling go-tricorder, delete bin/custom-gcl to force a rebuild.
      - golangci-lint custom

  lint:
    desc: golangci-lint with the tricorder plugin
    deps: [gcl:build]
    cmds:
      - bin/custom-gcl run {{.GO_PKGS}}

  fmt:
    desc: Format Go sources
    deps: [gcl:build]
    cmds:
      - bin/custom-gcl fmt {{.GO_FMT_PATHS}}

  fmt:check:
    desc: Fail if sources are unformatted
    deps: [gcl:build]
    cmds:
      - bin/custom-gcl fmt --diff {{.GO_FMT_PATHS}}

  tidy:check:
    desc: Fail if go.mod/go.sum are not tidy
    cmds:
      - go mod tidy -diff   # -diff exits non-zero; a bare `tidy` MUTATES go.mod in CI

  vuln:
    desc: Scan dependencies for known vulnerabilities
    cmds:
      - |
        set -eu
        command -v govulncheck >/dev/null \
          || { echo "govulncheck not installed: go install golang.org/x/vuln/cmd/govulncheck@latest" >&2; exit 1; }
        govulncheck {{.GO_PKGS}}

  test:
    desc: Run tests with the race detector
    env:
      CGO_ENABLED: '1'
    cmds:
      - go test -race {{.GO_PKGS}}

  sync:
    desc: Download Go module dependencies
    cmds:
      - go mod download
```

- [ ] **Step 4: Write the failing test**

Create `sites_test.go`:

```go
package radar

import "testing"

// The table is compile-time embedded content, so a load failure is
// unreachable for any consumer of a build that passed this test. That is
// what makes the panic in mustParseSites acceptable (design §8).
func TestLoadSites_Has163Entries(t *testing.T) {
	tbl := loadSites()
	if got := len(tbl.ordered); got != 163 {
		t.Fatalf("len(ordered) = %d, want 163", got)
	}
}

func TestLoadSites_IndexesBothIdentifierForms(t *testing.T) {
	tbl := loadSites()
	// Two entries per site: the 3-char code and the 4-char ICAO. They never
	// collide, so the index is exactly twice the table.
	if got, want := len(tbl.index), 2*len(tbl.ordered); got != want {
		t.Fatalf("len(index) = %d, want %d", got, want)
	}
	for _, key := range []string{"TLX", "KTLX", "ABC", "PABC"} {
		if _, ok := tbl.index[key]; !ok {
			t.Errorf("index is missing %q", key)
		}
	}
}
```

- [ ] **Step 5: Run the test to verify it fails**

Run: `go test .`
Expected: FAIL — `undefined: loadSites` (and `undefined: siteTable` if the compiler reaches it).

- [ ] **Step 6: Write the implementation**

The package comment goes in its own file (go-standards §11.2). Create `doc.go`:

```go
// Package radar embeds the WSR-88D site table and exposes lookups over it.
//
// The embed lives here, at the repository root, for two reasons that are not
// independent. sites.json must stay at the root because
// service/pyproject.toml:37-38 force-includes it from there into the Python
// wheel; and //go:embed cannot reach a parent directory ("Patterns may not
// contain '.' or '..'"), so a radarclient/ package cannot embed it. package
// radarclient in radarclient/ imports this package and re-exports NearestSite
// and IsValidSite, so a consumer still imports exactly one package.
package radar
```

Create `sites.go`:

```go
package radar

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed sites.json
var sitesJSON []byte

// site is one WSR-88D radar under both of its identifiers. The JSON tags
// mirror sites.json's columns.
type site struct {
	Code string  `json:"code"` // 3-char, e.g. "TLX"
	ICAO string  `json:"icao"` // 4-char, e.g. "KTLX"
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}

// siteTable is the parsed table: ordered for the nearest-site sweep (table
// order is what breaks a distance tie, exactly as sites.py:87-96 does), and
// indexed under both identifier forms for validation.
type siteTable struct {
	ordered []site
	index   map[string]site
}

// loadSites parses the embedded table once, on first use. sync.OnceValue
// re-panics on every subsequent call if the parse panicked, which is the
// correct behaviour here.
//
//nolint:gochecknoglobals // memoizes an immutable lookup table; a pure var expression (go-standards §5.4)
var loadSites = sync.OnceValue(func() siteTable { return mustParseSites(sitesJSON) })

// mustParseSites parses the embedded table and indexes it under both
// identifier forms.
//
// It panics on a malformed or empty table, deliberately. IsValidSite and
// NearestSite have no error channel, so a load failure can only be a panic or
// silence, and silence is what the Python counterpart explicitly refuses
// (sites.py:57-58 raises ValueError("sites.json is empty")). The input is
// compile-time embedded content, which is the case go-standards §4.5 reserves
// Must functions for; the panic is unreachable for any consumer of a build
// whose tests ran.
func mustParseSites(raw []byte) siteTable {
	var rows []site
	if err := json.Unmarshal(raw, &rows); err != nil {
		panic(fmt.Sprintf("radar: parse embedded sites.json: %v", err))
	}
	if len(rows) == 0 {
		panic("radar: embedded sites.json is empty")
	}
	index := make(map[string]site, 2*len(rows))
	for _, r := range rows {
		index[r.Code] = r
		index[r.ICAO] = r
	}
	return siteTable{ordered: rows, index: index}
}
```

The distance helper, the normalizer and `earthRadiusKM` are NOT written here:
they have no caller until Task 2, and `unused` would flag all three, making
this task commit against a red `task go:lint`. They arrive with their first
callers.

- [ ] **Step 7: Run the test to verify it passes**

Run: `go test -race .`
Expected: `ok  	github.com/jacaudi/radar` and 2 tests pass under `go test -v .`

- [ ] **Step 8: Create the client package directory**

`git` cannot commit an empty directory, and `./radarclient/...` does not resolve
without one, so the package gets its doc file now — which is where a package
comment belongs anyway (go-standards §11.2).

Create `radarclient/doc.go`:

```go
// Package radarclient is a Go client for the radar service's v1 wire
// contract: GET /v1/scan/{site}, rendered as a PNG or as GeoJSON isobands,
// under either the raw or the base64 encoding.
package radarclient
```

- [ ] **Step 9: Ignore the built linter binary**

Edit `.gitignore`, appending:

```
# Go: the custom golangci-lint binary built by `task go:gcl:build`, and
# task's checksum cache for its sources/generates check.
/bin/
.task/
```

- [ ] **Step 10: Split the taskfile**

Edit `taskfile.yml`. Insert this block between the `vars:` block (which ends with `SITE: KSGF`) and `tasks:`, with one blank line on each side:

```yaml
includes:
  go:
    taskfile: .taskfiles/go.yml
```

Then replace the whole `test:`, `lint:`, `fmt:` and `sync:` task blocks (the four blocks between `default:` and `build:`; delete them by name, not by line number, and leave the blank line before `build:`) with:

```yaml
  ci:
    desc: Everything CI runs, both languages. Run this before merging.
    cmds:
      - task: py:lint
      - task: py:test
      - task: go:ci

  test:
    desc: Run both test suites — half the merge gate
    cmds:
      - task: py:test
      - task: go:test

  py:test:
    desc: Run the Python test suite
    dir: "{{.SERVICE_DIR}}"
    cmds:
      - uv run pytest -v

  lint:
    desc: Lint and type-check both languages — the other half of the merge gate
    cmds:
      - task: py:lint
      - task: go:lint

  py:lint:
    desc: Lint and type-check the Python service
    dir: "{{.SERVICE_DIR}}"
    cmds:
      - uv run ruff check .
      - uv run ruff format --check .
      - uv run mypy src
      # tools/ ships with the repo, so it is held to the same bar. mypy stays
      # scoped to src: the tools are scripts, not the service's typed surface.
      - uv run ruff check ../tools
      - uv run ruff format --check ../tools

  fmt:
    desc: Format both languages
    cmds:
      - task: py:fmt
      - task: go:fmt

  py:fmt:
    desc: Format the Python service
    dir: "{{.SERVICE_DIR}}"
    cmds:
      - uv run ruff format .
      - uv run ruff check --fix .
      - uv run ruff format ../tools
      - uv run ruff check --fix ../tools

  sync:
    desc: Install/refresh dependencies for both languages
    cmds:
      - task: py:sync
      - task: go:sync

  py:sync:
    desc: Install/refresh Python dependencies
    dir: "{{.SERVICE_DIR}}"
    cmds:
      - uv sync
```

The Python leaves are byte-for-byte today's commands; only their names changed. `build`, every `smoke*` task and `viewer` are untouched.

- [ ] **Step 11: Verify the Go leg**

Run: `task go:lint`
Expected: the first run builds the linter — a line `task: [go:gcl:build] golangci-lint custom`, about 10-15 seconds, network required — and then `0 issues.` with exit 0. If the build cannot reach the network, report BLOCKED; do not fall back to the stock `golangci-lint`. If a finding is reported, fix the code, never the config.

Run: `task go:test`
Expected: exit 0, two lines:

```
ok  	github.com/jacaudi/radar	1.2s
?   	github.com/jacaudi/radar/radarclient	[no test files]
```

The timing varies, and reads `(cached)` if Step 7 already ran the same test. `radarclient/doc.go` is a real `.go` file, so `./radarclient/...` matches a package that simply has no tests — `[no test files]`, not a "matched no packages" warning. If instead you see `lstat ./radarclient/: no such file or directory`, Step 8 was skipped.

Run: `task go:fmt:check`
Expected: exit 0, no diff printed.

Run: `task go:tidy:check`
Expected: exit 0, no diff printed.

Run: `task go:vuln`
Expected: `No vulnerabilities found.`

- [ ] **Step 12: Verify the Python leg is unchanged**

Run: `task py:test`
Expected: `370 passed` with 0 warnings.

Run: `task py:lint`
Expected: clean, exit 0.

- [ ] **Step 13: Exclude Go sources from the Python image context**

Edit `.dockerignore`, appending:

```
# The Go client module. The build context is the repository root and none of
# this belongs in the Python image. sites.json is NOT excluded — the wheel
# force-includes it.
go.mod
go.sum
*.go
radarclient/
internal/
.golangci.yml
.custom-gcl.yml
.taskfiles/
.task/
bin/
```

- [ ] **Step 14: Run the whole gate once**

Run: `task ci`
Expected: exit 0 — `py:lint` clean, `370 passed`, then `go:ci`'s five checks in order (`fmt:check`, `tidy:check`, `lint` with `0 issues.`, `vuln` with `No vulnerabilities found.`, `test` with the two lines from Step 11).

Run: `git status --short`
Expected: `bin/` and `.task/` do **not** appear — Step 9 ignored them.

- [ ] **Step 15: Commit**

```bash
git add go.mod .custom-gcl.yml .golangci.yml .taskfiles/go.yml doc.go sites.go sites_test.go radarclient/doc.go taskfile.yml .dockerignore .gitignore
git commit -m "feat(client): module skeleton, the embedded site table, the go-tricorder lint gate, and a two-language taskfile"
```

---

### Task 2: `NearestSite` and `IsValidSite`

**Kind:** additive

**Files:**
- Modify: `sites.go` (append)
- Test: `sites_test.go` (append)

**Interfaces:**
- Consumes: `loadSites() siteTable` and the `site` / `siteTable` types from Task 1.
- Produces, all in `package radar`: `const earthRadiusKM = 6371.0`; `func haversineKM(lat1, lon1, lat2, lon2 float64) float64`; `func NormalizeSite(code string) string`; `func NearestSite(lat, lon float64) (code string, distanceKM float64)`; the unexported `nearestIn(sites []site, lat, lon float64) (string, float64)` it delegates to; and `func IsValidSite(code string) bool`. Task 7 re-exports `NearestSite`, `IsValidSite` and `NormalizeSite` from `radarclient`, and calls the latter two as the pre-request guard — `NormalizeSite` is exported precisely so the normalization rule (`sites.py:71-79`) exists in exactly one Go place.

- [ ] **Step 1: Write the failing tests**

Append to `sites_test.go`:

```go
func TestNearestSite_KnownCoordinates(t *testing.T) {
	// KTLX sits at 35.3333 / -97.2778. A point a few km away must resolve
	// to it, and the returned identifier is the 3-CHAR CODE, matching
	// Metadata.Site — not the ICAO.
	code, distance := NearestSite(35.34, -97.28)
	if code != "TLX" {
		t.Errorf("code = %q, want %q", code, "TLX")
	}
	if distance <= 0 || distance > 5 {
		t.Errorf("distance = %v km, want a small positive number", distance)
	}
}

func TestNearestIn_TieBreaksOnTableOrder(t *testing.T) {
	// sites.json has 163 DISTINCT longitudes, so an exact distance tie
	// cannot be constructed from the committed table. The rule still has to
	// hold — sites.py:87-96 uses a strict <, and the two implementations
	// must agree on a tie and not merely on the common case — so the sweep
	// is tested against a synthetic table instead.
	synthetic := []site{
		{Code: "AAA", ICAO: "KAAA", Lat: 40, Lon: -100},
		{Code: "BBB", ICAO: "KBBB", Lat: 40, Lon: -100}, // exactly equal
		{Code: "CCC", ICAO: "KCCC", Lat: 0, Lon: 0},
	}
	code, distance := nearestIn(synthetic, 40, -100)
	if code != "AAA" {
		t.Errorf("code = %q, want AAA — a strict < keeps the EARLIER entry", code)
	}
	if distance != 0 {
		t.Errorf("distance = %v, want 0", distance)
	}
	// A later entry that is strictly closer must still win.
	if code, _ := nearestIn(synthetic, 0.001, 0.001); code != "CCC" {
		t.Errorf("code = %q, want CCC", code)
	}
}

func TestSitesJSON_HasNoDuplicateLongitudes(t *testing.T) {
	// The premise of the test above. If a future table edit breaks this,
	// the synthetic test stays correct but its first comment goes stale.
	seen := map[float64]string{}
	for _, s := range loadSites().ordered {
		if prev, ok := seen[s.Lon]; ok {
			t.Errorf("%s and %s share longitude %v", prev, s.Code, s.Lon)
		}
		seen[s.Lon] = s.Code
	}
}

func TestIsValidSite_BothFormsCasingAndWhitespace(t *testing.T) {
	valid := []string{"TLX", "tlx", "KTLX", "ktlx", "  TLX  ", "\tKTLX\n"}
	for _, v := range valid {
		if !IsValidSite(v) {
			t.Errorf("IsValidSite(%q) = false, want true", v)
		}
	}
	invalid := []string{"", "   ", "ZZZ", "KZZZ", "TL", "TLXX", "T LX"}
	for _, v := range invalid {
		if IsValidSite(v) {
			t.Errorf("IsValidSite(%q) = true, want false", v)
		}
	}
}

func TestIsValidSite_NonKICAOsRoundTrip(t *testing.T) {
	// The 16 sites whose ICAO does not start with K. The 3-char form is
	// lossy for exactly these, so both forms must resolve. Enumerated
	// because the design's first draft counted 13 and the parent design
	// says 13 in one place and 14 in another; sites.json has 16.
	icaos := []string{
		"PABC", "PACG", "PAEC", "PAHG", "PAIH", "PAKC", "PAPD", "PGUA",
		"PHKI", "PHKM", "PHMO", "PHWA", "RKJK", "RKSG", "RODN", "TJUA",
	}
	tbl := loadSites()
	counted := 0
	for _, s := range tbl.ordered {
		if !strings.HasPrefix(s.ICAO, "K") {
			counted++
		}
	}
	if counted != len(icaos) {
		t.Fatalf("table has %d non-K ICAOs, this test enumerates %d", counted, len(icaos))
	}
	for _, icao := range icaos {
		if !IsValidSite(icao) {
			t.Errorf("IsValidSite(%q) = false, want true", icao)
		}
		s, ok := tbl.index[icao]
		if !ok {
			t.Fatalf("index is missing %q", icao)
		}
		if !IsValidSite(s.Code) {
			t.Errorf("IsValidSite(%q) = false for the 3-char form of %q", s.Code, icao)
		}
	}
}
```

Add `"strings"` to `sites_test.go`'s import block, so it reads:

```go
import (
	"strings"
	"testing"
)
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test .`
Expected: FAIL to compile — `undefined: NearestSite`, `undefined: nearestIn`, `undefined: IsValidSite`. `undefined: loadSites` is NOT among them (Task 1 defined it), and neither is `haversineKM`, which no test names.

- [ ] **Step 3: Write the implementation**

First widen `sites.go`'s import block to:

```go
import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
)
```

Then append to `sites.go`, leaving one blank line after the file's existing final `}` (gofmt requires it):

```go
// earthRadiusKM matches sites.py:19. Only relative ordering matters for
// NearestSite, so the exact value does not change which site wins.
const earthRadiusKM = 6371.0

// haversineKM mirrors sites.py:99-104. It is not bit-identical: CPython's
// math.radians multiplies by a once-rounded pi/180, while this computes
// (x * pi) / 180. Measured over a global grid against all 163 sites, the
// worst absolute difference is 5.5e-12 km and no nearest-site result
// differs.
func haversineKM(lat1, lon1, lat2, lon2 float64) float64 {
	phi1, phi2 := lat1*math.Pi/180, lat2*math.Pi/180
	dPhi := (lat2 - lat1) * math.Pi / 180
	dLambda := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dPhi/2)*math.Sin(dPhi/2) +
		math.Cos(phi1)*math.Cos(phi2)*math.Sin(dLambda/2)*math.Sin(dLambda/2)
	return 2 * earthRadiusKM * math.Asin(math.Sqrt(a))
}

// NormalizeSite is the canonical form of a site identifier: either the
// 3-char code or the 4-char ICAO, upper-cased, surrounding whitespace
// trimmed. It mirrors sites.py:71-79.
//
// It is EXPORTED so the rule lives in exactly one Go place. The client has
// to normalize too — the canonical form is what goes into the URL path —
// and a second inline strings.ToUpper(strings.TrimSpace(...)) there would be
// the same external contract written twice.
func NormalizeSite(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

// NearestSite returns the 3-char code of the site closest to (lat, lon) and
// the great-circle distance in km.
//
// The return is the 3-CHAR CODE, not the 4-char ICAO: it matches
// Metadata.Site, and either form is accepted as input everywhere
// (sites.py:71-79), so a caller may feed the result straight back to PNG or
// GeoJSON. Ties break on table order via a strict <, exactly as
// sites.py:87-96 does, so the Go and Python implementations agree on a tie
// and not merely on the common case.
func NearestSite(lat, lon float64) (code string, distanceKM float64) {
	return nearestIn(loadSites().ordered, lat, lon)
}

// nearestIn is the sweep itself, split out from NearestSite so the tie rule
// can be tested against a synthetic table: no two entries in sites.json share
// a longitude, so an exact tie is unconstructable from the committed data.
func nearestIn(sites []site, lat, lon float64) (code string, distanceKM float64) {
	best := sites[0]
	bestDistance := haversineKM(lat, lon, best.Lat, best.Lon)
	for _, s := range sites[1:] {
		d := haversineKM(lat, lon, s.Lat, s.Lon)
		if d < bestDistance {
			best, bestDistance = s, d
		}
	}
	return best.Code, bestDistance
}

// IsValidSite reports whether code names a known site under either
// identifier form. It mirrors sites.py:71-79: case-insensitive, surrounding
// whitespace trimmed, empty and whitespace-only invalid.
//
// This is the allowlist guard. It must run before any value reaches a URL
// path, mirroring the service's own ordering (service.py:116 resolves the
// site before any S3 call).
func IsValidSite(code string) bool {
	normalized := NormalizeSite(code)
	if normalized == "" {
		return false
	}
	_, ok := loadSites().index[normalized]
	return ok
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -v .`
Expected: PASS, 7 tests: `TestLoadSites_Has163Entries`, `TestLoadSites_IndexesBothIdentifierForms`, `TestNearestSite_KnownCoordinates`, `TestNearestIn_TieBreaksOnTableOrder`, `TestSitesJSON_HasNoDuplicateLongitudes`, `TestIsValidSite_BothFormsCasingAndWhitespace`, `TestIsValidSite_NonKICAOsRoundTrip`. No skips.

- [ ] **Step 5: Verify lint**

Run: `task go:lint`
Expected: exit 0, no findings. `earthRadiusKM`, `haversineKM` and `NormalizeSite` arrived in this task together with their first callers, so `unused` has nothing to report at any commit.

- [ ] **Step 6: Commit**

```bash
git add sites.go sites_test.go
git commit -m "feat(client): NearestSite and IsValidSite over the embedded table"
```

---

### Task 3: The error model

**Kind:** additive

**Files:**
- Create: `radarclient/errors.go`
- Test: `radarclient/errors_test.go`

**Interfaces:**
- Consumes: `package radarclient`, created by Task 1's `radarclient/doc.go`, which carries the package comment. Do not add a second package comment here.
- Produces: the six sentinels `ErrUnknownSite`, `ErrNoRecentScan`, `ErrDecodeFailed`, `ErrUnsupported`, `ErrQueueFull`, `ErrInternal`; `type APIError struct{ Code string; Detail string; Status int }` with `Error() string` and `Unwrap() error` on the pointer receiver; and the unexported `sentinelFor(code string) error`, a `switch` whose default is `ErrInternal`. Task 7 constructs `*APIError` on every non-2xx and on the local unknown-site guard.

- [ ] **Step 1: Write the failing tests**

Create `radarclient/errors_test.go`:

```go
package radarclient

import (
	"errors"
	"testing"
)

func TestAPIError_ErrorString(t *testing.T) {
	err := &APIError{Code: "queue_full", Detail: "render queue is full", Status: 503}
	want := "radar: queue_full (HTTP 503): render queue is full"
	if got := err.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestAPIError_UnwrapsToTheMatchingSentinel(t *testing.T) {
	// The closed set from errors.py:22-31. Six codes, five distinct
	// statuses — unknown_site and unsupported share 400.
	cases := []struct {
		code     string
		status   int
		sentinel error
	}{
		{"unknown_site", 400, ErrUnknownSite},
		{"unsupported", 400, ErrUnsupported},
		{"no_recent_scan", 404, ErrNoRecentScan},
		{"decode_failed", 502, ErrDecodeFailed},
		{"queue_full", 503, ErrQueueFull},
		{"internal", 500, ErrInternal},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			var err error = &APIError{Code: tc.code, Detail: "d", Status: tc.status}
			if !errors.Is(err, tc.sentinel) {
				t.Errorf("errors.Is(%q, %v) = false, want true", tc.code, tc.sentinel)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("errors.As did not yield *APIError")
			}
			if apiErr.Code != tc.code || apiErr.Status != tc.status || apiErr.Detail != "d" {
				t.Errorf("fields = %+v, want code=%q status=%d detail=%q",
					apiErr, tc.code, tc.status, "d")
			}
		})
	}
}

func TestAPIError_UnrecognizedCodeUnwrapsToInternal(t *testing.T) {
	// A seventh code must never become a seventh sentinel invented at
	// runtime, and must never yield a nil error. The received Code is
	// preserved so a caller can log it.
	var err error = &APIError{Code: "teapot", Detail: "short and stout", Status: 418}
	if !errors.Is(err, ErrInternal) {
		t.Errorf("errors.Is(unrecognized, ErrInternal) = false, want true")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("errors.As did not yield *APIError")
	}
	if apiErr.Code != "teapot" {
		t.Errorf("Code = %q, want %q preserved", apiErr.Code, "teapot")
	}
}

func TestSentinels_AreMutuallyDistinct(t *testing.T) {
	all := []error{ErrUnknownSite, ErrNoRecentScan, ErrDecodeFailed, ErrUnsupported, ErrQueueFull, ErrInternal}
	for i := range all {
		for j := i + 1; j < len(all); j++ {
			if errors.Is(all[i], all[j]) {
				t.Errorf("sentinel %d and %d are the same error: %v", i, j, all[i])
			}
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./radarclient/...`
Expected: FAIL — `undefined: APIError`, `undefined: ErrQueueFull`, and the rest.

- [ ] **Step 3: Write the implementation**

Create `radarclient/errors.go`:

```go
package radarclient

import (
	"errors"
	"fmt"
)

// The closed set. Every failure the service reports is one of these six
// (errors.py:22-31). Branch on them with errors.Is; read the detail with
// errors.As against *APIError.
var (
	ErrUnknownSite  = errors.New("unknown site")
	ErrNoRecentScan = errors.New("no recent scan")
	ErrDecodeFailed = errors.New("decode failed")
	ErrUnsupported  = errors.New("unsupported")
	ErrQueueFull    = errors.New("queue full")
	ErrInternal     = errors.New("internal error")
)

// sentinelFor maps the wire error code onto its sentinel. It mirrors
// errors.py:22-31 and is closed: a code outside the set maps to ErrInternal
// rather than becoming a seventh sentinel invented at runtime.
func sentinelFor(code string) error {
	switch code {
	case "unknown_site":
		return ErrUnknownSite
	case "unsupported":
		return ErrUnsupported
	case "no_recent_scan":
		return ErrNoRecentScan
	case "decode_failed":
		return ErrDecodeFailed
	case "queue_full":
		return ErrQueueFull
	default:
		return ErrInternal
	}
}

// APIError is a structured error the service reported: the {"error", "detail"}
// envelope plus the status it arrived with.
//
// Status is NOT redundant with Code. For every error the service layer
// raises it is STATUS_FOR_CODE[Code], but the router is the exception:
// app.py:86-103 passes the transport status through verbatim while labelling
// the body "unsupported", so a POST to a valid path arrives as 405 with
// error "unsupported", where STATUS_FOR_CODE["unsupported"] is 400.
type APIError struct {
	Code   string // one of errors.py:22-31's six, or whatever the wire sent
	Detail string // the service's short human string
	Status int    // the HTTP status it arrived with
}

// Error renders the code, the status and the detail on one line.
func (e *APIError) Error() string {
	return fmt.Sprintf("radar: %s (HTTP %d): %s", e.Code, e.Status, e.Detail)
}

// Unwrap returns the sentinel matching Code, or ErrInternal for a code
// outside the closed set. It never returns nil: a caller's errors.Is against
// any sentinel must give a defined answer.
func (e *APIError) Unwrap() error { return sentinelFor(e.Code) }
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -v ./radarclient/...`
Expected: PASS, 4 top-level tests (`TestAPIError_UnwrapsToTheMatchingSentinel` runs 6 subtests).

- [ ] **Step 5: Verify lint**

Run: `task go:lint`
Expected: exit 0, no findings.

- [ ] **Step 6: Commit**

```bash
git add radarclient/errors.go radarclient/errors_test.go
git commit -m "feat(client): the six sentinels and the structured APIError"
```

---

### Task 4: The metadata decoder

**Kind:** additive

**Files:**
- Create: `radarclient/metadata.go`
- Test: `radarclient/metadata_test.go`
- Test: `radarclient/fuzz_test.go`

**Interfaces:**
- Consumes: `package radarclient` (declared by Task 1's `radarclient/doc.go`).
- Produces: `type Metadata` with the thirteen exported fields listed below, and `func decodeMetadata(raw []byte) (Metadata, error)`. Task 7 calls `decodeMetadata` twice — once on the `X-Radar-Metadata` header's bytes, once on the base64 envelope's `metadata` member. Task 10's contract test calls it on the committed fixture.

- [ ] **Step 1: Write the failing tests**

Create `radarclient/metadata_test.go`:

```go
package radarclient

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

const fullEnvelope = `{
  "site": "TLX",
  "icao": "KTLX",
  "source": "l3",
  "product": "N0Q",
  "requested_product": "N0B",
  "format": "geojson",
  "scan_time": "2026-09-22T17:04:31Z",
  "elevation_deg": 0.5,
  "vcp": 212,
  "bbox": [-99.1, 34.0, -95.4, 36.6],
  "data_age_seconds": 143.25,
  "complete": true,
  "service_version": "1.4.0"
}`

func TestDecodeMetadata_EveryField(t *testing.T) {
	md, err := decodeMetadata([]byte(fullEnvelope))
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
	}
	want := Metadata{
		Site:             "TLX",
		ICAO:             "KTLX",
		Source:           "l3",
		Product:          "N0Q",
		RequestedProduct: "N0B",
		Format:           "geojson",
		ScanTime:         time.Date(2026, 9, 22, 17, 4, 31, 0, time.UTC),
		ElevationDeg:     0.5,
		VCP:              212,
		BBox:             []float64{-99.1, 34.0, -95.4, 36.6},
		DataAgeSeconds:   143.25,
		Complete:         true,
		ServiceVersion:   "1.4.0",
	}
	if !md.ScanTime.Equal(want.ScanTime) {
		t.Errorf("ScanTime = %v, want %v", md.ScanTime, want.ScanTime)
	}
	if md.ScanTime.Location() != time.UTC {
		t.Errorf("ScanTime location = %v, want UTC (iso_z always emits Z)", md.ScanTime.Location())
	}
	if len(md.BBox) != 4 {
		t.Fatalf("BBox = %v, want 4 elements", md.BBox)
	}
	for i := range want.BBox {
		if md.BBox[i] != want.BBox[i] {
			t.Errorf("BBox[%d] = %v, want %v", i, md.BBox[i], want.BBox[i])
		}
	}
	// Metadata carries a []float64, so the struct is NOT comparable with
	// != — that is a property of the type, not of the runtime values, and
	// nilling the slice does not change it. reflect.DeepEqual, with the two
	// non-comparable fields already asserted above and zeroed here.
	md.ScanTime, want.ScanTime = time.Time{}, time.Time{}
	md.BBox, want.BBox = nil, nil
	if !reflect.DeepEqual(md, want) {
		t.Errorf("Metadata = %+v, want %+v", md, want)
	}
}

func TestDecodeMetadata_ProductDiffersFromRequested(t *testing.T) {
	// Level III serves N0Q when N0B is absent (level3.py:74-76). A caller
	// that asked for N0B and tests Product == "N0B" is wrong; the client
	// must carry both values through so it can find that out.
	md, err := decodeMetadata([]byte(fullEnvelope))
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
	}
	if md.Product == md.RequestedProduct {
		t.Fatalf("Product and RequestedProduct collapsed to %q", md.Product)
	}
	if md.Product != "N0Q" || md.RequestedProduct != "N0B" {
		t.Errorf("Product/RequestedProduct = %q/%q, want N0Q/N0B", md.Product, md.RequestedProduct)
	}
}

func TestDecodeMetadata_BBoxNullDecodesToNil(t *testing.T) {
	// bbox is null on BOTH formats whenever no gate is finite and above the
	// floor, so nil is a normal value and not a decode failure.
	raw := `{"site":"TLX","icao":"KTLX","source":"l2","product":"base_reflectivity",
	  "requested_product":"base_reflectivity","format":"png",
	  "scan_time":"2026-09-22T17:04:31Z","elevation_deg":0.5,"vcp":212,"bbox":null,
	  "data_age_seconds":1,"complete":false,"service_version":"dev"}`
	md, err := decodeMetadata([]byte(raw))
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
	}
	if md.BBox != nil {
		t.Errorf("BBox = %v, want nil", md.BBox)
	}
}

func TestDecodeMetadata_NonRFC3339ScanTimeIsAnError(t *testing.T) {
	// DRAS tolerates a bad timestamp by falling back to time.Now()
	// (client.go:113-120) because its renderer's format was not guaranteed.
	// Here it is: iso_z (model.py:90-105) raises on a naive datetime and
	// always emits a Z suffix. A parse failure is a real fault.
	raw := `{"site":"TLX","icao":"KTLX","source":"l2","product":"p","requested_product":"p",
	  "format":"png","scan_time":"22 Sep 2026 17:04","elevation_deg":0,"vcp":0,"bbox":null,
	  "data_age_seconds":0,"complete":false,"service_version":"dev"}`
	_, err := decodeMetadata([]byte(raw))
	if err == nil {
		t.Fatal("decodeMetadata accepted a non-RFC3339 scan_time")
	}
	// It is a client-side fault, not one of the six service codes.
	if errors.Is(err, ErrInternal) {
		t.Error("a metadata parse failure must not be flattened into ErrInternal")
	}
}

func TestDecodeMetadata_UnknownFieldsAreIgnored(t *testing.T) {
	// A fourteenth field added to the envelope must not break every
	// deployed client. Plain encoding/json, no DisallowUnknownFields.
	raw := `{"site":"TLX","icao":"KTLX","source":"l2","product":"p","requested_product":"p",
	  "format":"png","scan_time":"2026-09-22T17:04:31Z","elevation_deg":0,"vcp":0,"bbox":null,
	  "data_age_seconds":0,"complete":false,"service_version":"dev","sweep_count":9}`
	md, err := decodeMetadata([]byte(raw))
	if err != nil {
		t.Fatalf("decodeMetadata rejected an unknown field: %v", err)
	}
	if md.Site != "TLX" {
		t.Errorf("Site = %q, want TLX", md.Site)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./radarclient/...`
Expected: FAIL — `undefined: decodeMetadata`, `undefined: Metadata`.

- [ ] **Step 3: Write the implementation**

Create `radarclient/metadata.go`:

```go
package radarclient

import (
	"encoding/json"
	"fmt"
	"time"
)

// Metadata mirrors model.py:152-170's to_dict() — thirteen fields, the same
// shape on both formats and under both encodings.
//
// Product and RequestedProduct can differ and a caller must not assume
// otherwise: Level III serves N0Q when N0B is absent (level3.py:74-76), and
// the envelope then carries product "N0Q" with requested_product "N0B".
// RequestedProduct echoes what was asked; Product is what was served.
//
// BBox describes the DATA, not the rendered view: WithCenter and WithRangeKM
// change a PNG's framing and do not change BBox. It is null on a PNG when no
// gate is finite (png.py:300-302 applies no dBZ floor), and null on GeoJSON
// when the floor-masked set is empty (geojson.py:59-65) or decimation empties
// it (geojson.py:71-75). Either way nil is a normal value, not a decode
// failure.
type Metadata struct {
	Site             string
	ICAO             string
	Source           string
	Product          string
	RequestedProduct string
	Format           string
	ScanTime         time.Time
	ElevationDeg     float64
	VCP              int
	BBox             []float64
	DataAgeSeconds   float64
	Complete         bool
	ServiceVersion   string
}

// metadataWire is the JSON shape. It exists because scan_time crosses the
// wire as an RFC3339 string and Metadata exposes a time.Time.
//
// No DisallowUnknownFields: a fourteenth field added to the envelope must
// not break every deployed client.
type metadataWire struct {
	Site             string    `json:"site"`
	ICAO             string    `json:"icao"`
	Source           string    `json:"source"`
	Product          string    `json:"product"`
	RequestedProduct string    `json:"requested_product"`
	Format           string    `json:"format"`
	ScanTime         string    `json:"scan_time"`
	ElevationDeg     float64   `json:"elevation_deg"`
	VCP              int       `json:"vcp"`
	BBox             []float64 `json:"bbox"`
	DataAgeSeconds   float64   `json:"data_age_seconds"`
	Complete         bool      `json:"complete"`
	ServiceVersion   string    `json:"service_version"`
}

// decodeMetadata parses one metadata envelope. One decoder, two call sites:
// the X-Radar-Metadata header on the raw path and the "metadata" member on
// the base64 path, because app.py:273 serializes the same to_dict() into
// both.
//
// A failure here is a CLIENT-SIDE fault and is returned as a plain wrapped
// error, never mapped onto one of the six service codes — flattening it into
// ErrInternal would tell a caller the service failed when it did not.
func decodeMetadata(raw []byte) (Metadata, error) {
	var w metadataWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return Metadata{}, fmt.Errorf("decode metadata envelope: %w", err)
	}
	// iso_z (model.py:90-105) refuses a naive datetime and emits
	// astimezone(UTC) with a Z suffix, so time.RFC3339 parses it and the
	// result is already UTC.
	scanTime, err := time.Parse(time.RFC3339, w.ScanTime)
	if err != nil {
		return Metadata{}, fmt.Errorf("parse scan_time %q: %w", w.ScanTime, err)
	}
	return Metadata{
		Site:             w.Site,
		ICAO:             w.ICAO,
		Source:           w.Source,
		Product:          w.Product,
		RequestedProduct: w.RequestedProduct,
		Format:           w.Format,
		ScanTime:         scanTime.UTC(),
		ElevationDeg:     w.ElevationDeg,
		VCP:              w.VCP,
		BBox:             w.BBox,
		DataAgeSeconds:   w.DataAgeSeconds,
		Complete:         w.Complete,
		ServiceVersion:   w.ServiceVersion,
	}, nil
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -v ./radarclient/...`
Expected: PASS, 9 tests total in the package (4 from Task 3, 5 from this one).

- [ ] **Step 4a: Add the fuzz target**

go-standards §8.6: a decoder that reads untrusted bytes gets a `FuzzXxx` seeded from the table-test inputs. `decodeMetadata` reads an envelope straight off the network.

Create `radarclient/fuzz_test.go`:

```go
package radarclient

import (
	"testing"
	"time"
)

// FuzzDecodeMetadata feeds decodeMetadata arbitrary bytes: it reads an
// envelope straight off the network, so it must never panic, and whatever it
// accepts must honour the one invariant callers rely on — ScanTime is UTC.
// go-standards §8.6.
func FuzzDecodeMetadata(f *testing.F) {
	f.Add([]byte(fullEnvelope))
	f.Add([]byte(`{"scan_time":"2026-09-22T17:04:31+02:00","bbox":null}`))
	f.Add([]byte(`{"scan_time":"22 Sep 2026 17:04"}`))
	f.Add([]byte(`{not json`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, raw []byte) {
		md, err := decodeMetadata(raw)
		if err != nil {
			return
		}
		if md.ScanTime.Location() != time.UTC {
			t.Errorf("ScanTime location = %v, want UTC", md.ScanTime.Location())
		}
	})
}
```

`fullEnvelope` is the constant declared in `radarclient/metadata_test.go` in Step 1.

To see it bite before trusting it: temporarily change `ScanTime: scanTime.UTC(),` in `radarclient/metadata.go` to `ScanTime: scanTime,` and run the seed corpus.

Run: `go test ./radarclient/ -run FuzzDecodeMetadata`
Expected: FAIL — seed #1 (the `+02:00` envelope) reports `ScanTime location = ..., want UTC`. Then put `ScanTime: scanTime.UTC(),` back by hand — the file is not committed yet, so `git checkout` cannot restore it.

Run: `go test ./radarclient/ -run FuzzDecodeMetadata`
Expected: `ok`.

Run: `go test ./radarclient/ -run '^$' -fuzz FuzzDecodeMetadata -fuzztime 30s`
Expected: `PASS` after about 30 seconds, no crasher written. If the fuzzer writes a file under `radarclient/testdata/fuzz/`, it found a real failure: report BLOCKED with the file's contents. Do not delete it.

- [ ] **Step 5: Verify lint**

Run: `task go:lint`
Expected: exit 0, no findings.

- [ ] **Step 6: Commit**

```bash
git add radarclient/metadata.go radarclient/metadata_test.go radarclient/fuzz_test.go
git commit -m "feat(client): the X-Radar-Metadata decoder, shared by both encodings"
```

---

### Task 5: The option mechanism

**Kind:** additive

**Files:**
- Create: `radarclient/options.go`
- Test: `radarclient/options_test.go`

**Interfaces:**
- Consumes: `package radarclient` (declared by Task 1's `radarclient/doc.go`).
- Produces: `type Source string` (`SourceL2`, `SourceL3`) and `type Encoding string` (`EncodingRaw`, `EncodingBase64`), both with `String()`; the two sealed interfaces `PNGOption{applyPNG(url.Values)}` and `GeoJSONOption{applyGeoJSON(url.Values)}`; the three exported struct types `SharedOption` (satisfies both), `PNGOnlyOption` and `GeoJSONOnlyOption`, each holding one unexported func and each a no-op at its zero value; and **eight** constructors covering **nine** wire parameters, because `WithCenter` writes two — `WithSource(Source) SharedOption`, `WithProduct(string) SharedOption`, `WithEncoding(Encoding) SharedOption`, `WithWidth(int) PNGOnlyOption`, `WithHeight(int) PNGOnlyOption`, `WithRangeKM(float64) PNGOnlyOption`, `WithCenter(lat, lon float64) PNGOnlyOption`, `WithMinDBZ(float64) GeoJSONOnlyOption`. The constructors return concrete types because go-standards §12 says to (the baseline's `ireturn`); there is no union `Option` interface. Task 7 calls `applyPNG` / `applyGeoJSON` over a fresh `url.Values`. Task 9's `badopts` package relies on `WithRangeKM` NOT satisfying `GeoJSONOption`.

- [ ] **Step 1: Write the failing tests**

Create `radarclient/options_test.go`:

```go
package radarclient

import (
	"net/url"
	"testing"
)

func TestOptions_WritePresenceIntoTheQuery(t *testing.T) {
	// Key presence in url.Values IS the "was it supplied" fact. Each option
	// writes its own key and nothing else.
	pngCases := []struct {
		name  string
		opt   PNGOption
		key   string
		value string
	}{
		{"source", WithSource(SourceL2), "source", "l2"},
		{"source l3", WithSource(SourceL3), "source", "l3"},
		{"product", WithProduct("N0B"), "product", "N0B"},
		{"encoding raw", WithEncoding(EncodingRaw), "encoding", "raw"},
		{"encoding base64", WithEncoding(EncodingBase64), "encoding", "base64"},
		{"width", WithWidth(1200), "width", "1200"},
		{"height", WithHeight(900), "height", "900"},
		{"range_km", WithRangeKM(230), "range_km", "230"},
	}
	for _, tc := range pngCases {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{}
			tc.opt.applyPNG(q)
			if got := q.Get(tc.key); got != tc.value {
				t.Errorf("q[%q] = %q, want %q", tc.key, got, tc.value)
			}
			if len(q) != 1 {
				t.Errorf("query has %d keys, want exactly 1: %v", len(q), q)
			}
		})
	}

	t.Run("center writes both halves", func(t *testing.T) {
		q := url.Values{}
		WithCenter(35.25, -97.5).applyPNG(q)
		if got := q.Get("center_lat"); got != "35.25" {
			t.Errorf("center_lat = %q, want 35.25", got)
		}
		if got := q.Get("center_lon"); got != "-97.5" {
			t.Errorf("center_lon = %q, want -97.5", got)
		}
		if len(q) != 2 {
			t.Errorf("query has %d keys, want 2: %v", len(q), q)
		}
	})

	t.Run("min_dbz on the geojson side", func(t *testing.T) {
		q := url.Values{}
		WithMinDBZ(20).applyGeoJSON(q)
		if got := q.Get("min_dbz"); got != "20" {
			t.Errorf("min_dbz = %q, want 20", got)
		}
	})

	t.Run("a zero-valued option writes nothing", func(t *testing.T) {
		// Each concrete option type documents its zero value as a no-op.
		q := url.Values{}
		for _, opt := range []PNGOption{SharedOption{}, PNGOnlyOption{}} {
			opt.applyPNG(q)
		}
		for _, opt := range []GeoJSONOption{SharedOption{}, GeoJSONOnlyOption{}} {
			opt.applyGeoJSON(q)
		}
		if len(q) != 0 {
			t.Errorf("query = %v, want empty", q)
		}
	})
}

func TestOptions_AbsentKeyWhenTheOptionIsNotCalled(t *testing.T) {
	// The tri-state, directly: absence of a WithX call is absence of the
	// key, and the service then supplies its own default
	// (app.py:195-200, service.py:44-47).
	q := url.Values{}
	WithSource(SourceL3).applyGeoJSON(q)
	for _, key := range []string{"min_dbz", "width", "height", "range_km", "center_lat", "center_lon", "product", "encoding", "view"} {
		if _, ok := q[key]; ok {
			t.Errorf("q has key %q with no option called", key)
		}
	}
}

func TestWithMinDBZ_ExplicitZeroIsSent(t *testing.T) {
	// The whole point of the mechanism: min_dbz=0 is distinguishable from
	// "not supplied". A float64 struct field could not express this.
	q := url.Values{}
	WithMinDBZ(0).applyGeoJSON(q)
	if got, ok := q["min_dbz"]; !ok || len(got) != 1 || got[0] != "0" {
		t.Errorf("q[\"min_dbz\"] = %v (present=%v), want [\"0\"]", got, ok)
	}
}

func TestWithProduct_EmptyStringIsANoOp(t *testing.T) {
	// The service treats an empty product as unset (service.py:119), so
	// sending product= to mean "default" would be a second way to say the
	// same thing.
	q := url.Values{}
	WithProduct("").applyPNG(q)
	if len(q) != 0 {
		t.Errorf("query = %v, want empty", q)
	}
}

func TestOptions_FloatsFormatWithoutTrailingZeros(t *testing.T) {
	// 230, not 230.000000: strconv.FormatFloat(v, 'f', -1, 64).
	cases := []struct {
		in   float64
		want string
	}{
		{230, "230"},
		{150.5, "150.5"},
		{-97.27779, "-97.27779"},
		{0, "0"},
		{-32, "-32"},
	}
	for _, tc := range cases {
		if got := formatFloat(tc.in); got != tc.want {
			t.Errorf("formatFloat(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got, want := SourceL2.String(), "l2"; got != want {
		t.Errorf("SourceL2.String() = %q, want %q", got, want)
	}
	if got, want := EncodingBase64.String(), "base64"; got != want {
		t.Errorf("EncodingBase64.String() = %q, want %q", got, want)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./radarclient/...`
Expected: FAIL — `undefined: WithSource`, `undefined: PNGOption`, `undefined: formatFloat`, and the rest.

- [ ] **Step 3: Write the implementation**

Create `radarclient/options.go`:

```go
package radarclient

import (
	"net/url"
	"strconv"
)

// Source selects Level II volume chunks or Level III NIDS products. The wire
// is case-sensitive (?source=L2 returns 400), which the typed constants
// close.
type Source string

const (
	// SourceL2 selects Level II volume chunks.
	SourceL2 Source = "l2"
	// SourceL3 selects Level III NIDS products.
	SourceL3 Source = "l3"
)

// String returns the wire value.
func (s Source) String() string { return string(s) }

// Encoding is a transport detail: raw returns the payload under its own
// media type with metadata in a header; base64 wraps both in one JSON body.
// Scan.Data is byte-identical either way.
type Encoding string

const (
	// EncodingRaw returns the payload under its own media type, with the
	// metadata envelope in the X-Radar-Metadata header.
	EncodingRaw Encoding = "raw"
	// EncodingBase64 wraps the payload and the metadata in one JSON body.
	EncodingBase64 Encoding = "base64"
)

// String returns the wire value.
func (e Encoding) String() string { return string(e) }

// PNGOption is an option Client.PNG accepts.
//
// Its method is unexported, so the interface is sealed: a consumer cannot
// implement it in its own package.
//
// There are two option interfaces rather than one because the service rejects
// a PNG-only parameter on a GeoJSON request AND min_dbz on a PNG request,
// both with 400 unsupported (service.py:200-218). Two interfaces make that a
// compile error instead of a network round trip:
//
//	cannot use radarclient.WithRangeKM(230) (value of struct type
//	radarclient.PNGOnlyOption) as radarclient.GeoJSONOption value ...
//	(missing method applyGeoJSON)
type PNGOption interface{ applyPNG(q url.Values) }

// GeoJSONOption is an option Client.GeoJSON accepts. It is sealed the same
// way PNGOption is.
type GeoJSONOption interface{ applyGeoJSON(q url.Values) }

// Each option writes straight into the request's url.Values. A parameter is
// in the query string exactly when its option was called, because key
// presence IS the "was it supplied" fact — there is no parallel struct of
// fields plus set-flags to keep in step. A tenth parameter is therefore one
// new constructor and nothing else.
//
// The constructors return the three concrete types below rather than the
// interfaces (go-standards §12: accept interfaces, return structs). Their one
// field is unexported, so a consumer still cannot build an option of its own.

// SharedOption is an option valid for both formats: it satisfies PNGOption
// and GeoJSONOption. WithSource, WithProduct and WithEncoding return it. The
// zero value is a no-op.
type SharedOption struct{ set func(url.Values) }

func (o SharedOption) applyPNG(q url.Values)     { applyOption(o.set, q) }
func (o SharedOption) applyGeoJSON(q url.Values) { applyOption(o.set, q) }

// PNGOnlyOption is an option valid only for Client.PNG. WithWidth,
// WithHeight, WithRangeKM and WithCenter return it. The zero value is a
// no-op.
type PNGOnlyOption struct{ set func(url.Values) }

func (o PNGOnlyOption) applyPNG(q url.Values) { applyOption(o.set, q) }

// GeoJSONOnlyOption is an option valid only for Client.GeoJSON. WithMinDBZ
// returns it. The zero value is a no-op.
type GeoJSONOnlyOption struct{ set func(url.Values) }

func (o GeoJSONOnlyOption) applyGeoJSON(q url.Values) { applyOption(o.set, q) }

// applyOption runs set against q. A nil set is a zero-valued option, which
// writes nothing.
func applyOption(set func(url.Values), q url.Values) {
	if set != nil {
		set(q)
	}
}

// formatFloat renders a float the way the wire wants it: 230, not
// 230.000000.
func formatFloat(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// WithSource selects the data source. Unset means the service's default.
func WithSource(s Source) SharedOption {
	return SharedOption{set: func(q url.Values) { q.Set("source", string(s)) }}
}

// WithProduct names the product to serve. The vocabulary is source-specific
// and matched case-sensitively: {"base_reflectivity"} for Level II
// (level2.py:36), {"N0B","N0Q"} for Level III (level3.py:33) — which is why
// this is an untyped string and not an enum.
//
// The empty string is a no-op: the service already treats an empty product
// as unset (service.py:119).
func WithProduct(p string) SharedOption {
	return SharedOption{set: func(q url.Values) {
		if p == "" {
			return
		}
		q.Set("product", p)
	}}
}

// WithEncoding selects the response encoding. Unset means the service's
// default of raw (app.py:188).
func WithEncoding(e Encoding) SharedOption {
	return SharedOption{set: func(q url.Values) { q.Set("encoding", string(e)) }}
}

// WithWidth sets the PNG width in pixels. The service enforces 200-4000
// (app.py:189) and answers 400 unsupported outside it; this client does not
// duplicate the bound.
func WithWidth(w int) PNGOnlyOption {
	return PNGOnlyOption{set: func(q url.Values) { q.Set("width", strconv.Itoa(w)) }}
}

// WithHeight sets the PNG height in pixels. Separate from WithWidth because
// the wire defaults the two independently (app.py:189-190): bundling them
// would force a caller wanting only width to reproduce DEFAULT_HEIGHT.
func WithHeight(h int) PNGOnlyOption {
	return PNGOnlyOption{set: func(q url.Values) { q.Set("height", strconv.Itoa(h)) }}
}

// WithRangeKM sets the PNG's plotted range. The service enforces 10-460.
func WithRangeKM(km float64) PNGOnlyOption {
	return PNGOnlyOption{set: func(q url.Values) { q.Set("range_km", formatFloat(km)) }}
}

// WithCenter re-centres the PNG. Both halves are written together: the wire
// accepts either alone and substitutes the radar's own coordinate for the
// missing one (png.py:73-74), and a half-set centre is meaningless — so this
// makes it unrepresentable rather than merely discouraged.
func WithCenter(lat, lon float64) PNGOnlyOption {
	return PNGOnlyOption{set: func(q url.Values) {
		q.Set("center_lat", formatFloat(lat))
		q.Set("center_lon", formatFloat(lon))
	}}
}

// WithMinDBZ sets the GeoJSON isoband floor. Omitting this call omits the
// parameter, and the service then folds ITS OWN configured default into the
// cache key — that is the tri-state this mechanism preserves. An explicit
// WithMinDBZ(0) is sent as min_dbz=0 and is distinguishable from omission.
func WithMinDBZ(dbz float64) GeoJSONOnlyOption {
	return GeoJSONOnlyOption{set: func(q url.Values) { q.Set("min_dbz", formatFloat(dbz)) }}
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -v ./radarclient/...`
Expected: PASS, 14 tests in the package (4 + 5 + 5).

- [ ] **Step 5: Verify lint**

Run: `task go:lint`
Expected: exit 0, no findings.

- [ ] **Step 6: Commit**

```bash
git add radarclient/options.go radarclient/options_test.go
git commit -m "feat(client): functional options that write straight into url.Values"
```

---

### Task 6: Port `httpretry`, replacing `MaxAttempts` with a per-status table

**Kind:** rewrite — `internal/httpretry/transport.go` and `transport_test.go` are copied from `/Users/acaudill/Projects/github/dras/dras/internal/httpretry/` and then restructured. Both files are listed under `Files: Modify:` for the A/B comparison, with the DRAS originals as the comparator.

**Files: Modify:** `internal/httpretry/transport.go` (copied from `dras/dras/internal/httpretry/transport.go`, 271 lines, then restructured) and `internal/httpretry/transport_test.go` (copied from the DRAS 380-line test file, then rewritten). Both are listed here rather than under Create because the A/B comparison treats the DRAS originals as the comparator.
- Create: `internal/httpretry/doc.go` (Step 7a)
- Modify: `.taskfiles/go.yml` (widen `GO_PKGS` and `GO_FMT_PATHS` — Step 2 below, after the directory exists)

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces: `package httpretry` at `github.com/jacaudi/radar/internal/httpretry`, exposing `type Transport struct { Base http.RoundTripper; InitialBackoff, MaxBackoff, PerAttemptTimeout time.Duration }` with `RoundTrip(*http.Request) (*http.Response, error)`, and the unexported `attemptsFor(*http.Response, error) int`. **There is no `MaxAttempts` field and no `DefaultTransport()` function.** Task 7 constructs the struct literal directly.

**Step 5's edits are labelled (a)-(h) and are referred to by those letters below.**

**Why this is a restructure and not a `shouldRetry` swap:** the DRAS transport supports one global `MaxAttempts` — the field at `transport.go:32-34`, defaulted at `81-84`, the loop bound at `110`, `isLast` at `144`. A per-status budget cannot be expressed by swapping a boolean predicate, because the loop bound *and* the terminal condition must both read the table's number.

- [ ] **Step 1: Copy the two files verbatim**

First confirm the source is present and is the revision this task was written against:

Run: `wc -l /Users/acaudill/Projects/github/dras/dras/internal/httpretry/*.go`
Expected: `271` for `transport.go` and `380` for `transport_test.go`.

**If that path does not exist, or is unreadable, or the line counts differ:** do NOT improvise a substitute and do NOT write the transport from scratch. Report `BLOCKED — the DRAS httpretry source is not at the expected path or has changed`, quoting what you found. Nothing has been edited at this point, so there is nothing to undo — which is why this step comes before the taskfile widening. The port's value is that its behaviour and its tests come from code already running in DRAS.

Then:

```bash
mkdir -p internal/httpretry
cp /Users/acaudill/Projects/github/dras/dras/internal/httpretry/transport.go internal/httpretry/transport.go
cp /Users/acaudill/Projects/github/dras/dras/internal/httpretry/transport_test.go internal/httpretry/transport_test.go
```

Run: `wc -l internal/httpretry/*.go`
Expected: `271 internal/httpretry/transport.go` and `380 internal/httpretry/transport_test.go`.

- [ ] **Step 2: Widen the Go package list, now that the directory exists**

The directory must exist first: `go vet` and `go test` hard-fail on a pattern
whose directory is absent, so widening before Step 1 would break every Go
command in the window between them.

Edit `.taskfiles/go.yml`. In its `vars:` block, change:

```yaml
  GO_PKGS: ". ./radarclient/..."
```

to:

```yaml
  GO_PKGS: ". ./radarclient/... ./internal/..."
```

and change:

```yaml
  GO_FMT_PATHS: "*.go radarclient"
```

to:

```yaml
  GO_FMT_PATHS: "*.go radarclient internal"
```

The formatter fails on a path that does not exist (`lstat internal: no such file or directory`), for the same reason `go test` does — which is why both lists are widened here and not in Task 1.

Run: `task go:test`
Expected: exit 0 — `ok` for the root package and `ok` for `radarclient`, plus `internal/httpretry` reporting the DRAS tests. Some of those will fail at Step 4; right now the copied file and the copied tests still agree with each other.

Do **not** run `task go:lint` yet: the files copied from DRAS have never been linted under this config and report about 30 findings. Step 7a deals with them.

- [ ] **Step 3: Write the failing test for the table**

Replace the whole of `internal/httpretry/transport_test.go` with the content below. This is the copied file with every `MaxAttempts:` line deleted, two tests rewritten, one renamed, two new tests added, and the gate's findings on the DRAS original (parameter order, `http.NoBody`, unclosed responses) already resolved. Write it out in full rather than editing hunk by hunk.

This file passes the lint gate as written: the helper takes `ctx` first, every
request carries `http.NoBody`, and a test that only inspects the error still
closes a response if one came back.

```go
package httpretry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTransport is a stub RoundTripper that returns a scripted sequence of
// (resp, err) pairs.
type fakeTransport struct {
	calls    atomic.Int32
	scripted []roundTripResult
}

type roundTripResult struct {
	statusCode int
	body       string
	err        error
}

func (f *fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	idx := int(f.calls.Add(1)) - 1
	if idx >= len(f.scripted) {
		// Out of script: fail loudly so the test sees the unexpected call.
		return nil, errors.New("fakeTransport: more calls than scripted")
	}
	r := f.scripted[idx]
	if r.err != nil {
		return nil, r.err
	}
	return &http.Response{
		StatusCode: r.statusCode,
		Body:       io.NopCloser(strings.NewReader(r.body)),
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

func newRequest(ctx context.Context, t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.test/x", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	return req
}

// fast returns a Transport with test-speed backoff and no per-attempt
// deadline. There is no MaxAttempts: the table is the only source of the
// count.
func fast(base http.RoundTripper) *Transport {
	return &Transport{
		Base:           base,
		InitialBackoff: 1 * time.Millisecond,
		MaxBackoff:     1 * time.Millisecond,
	}
}

// Design §6.2's table, row by row, including the default row and 504.
func TestAttemptsFor_EveryRowOfTheTable(t *testing.T) {
	cases := []struct {
		name   string
		status int
		err    error
		want   int
	}{
		{"400 unknown_site/unsupported is deterministic", 400, nil, 1},
		{"404 no_recent_scan is deterministic", 404, nil, 1},
		{"502 decode_failed replays the same bytes within the discovery TTL", 502, nil, 1},
		{"503 queue_full gets 2, not 4 — 4 defeats fail-fast", 503, nil, 2},
		{"500 internal gets 4", 500, nil, 4},
		{"408 is transient", 408, nil, 4},
		{"429 is transient", 429, nil, 4},
		{"504 is DROPPED from the stock retryable set", 504, nil, 1},
		{"200 terminates", 200, nil, 1},
		{"default row: 301", 301, nil, 1},
		{"default row: 401", 401, nil, 1},
		{"default row: 403", 403, nil, 1},
		{"default row: 501", 501, nil, 1},
		{"default row: 505", 505, nil, 1},
		{"network error is transient", 0, errors.New("connection refused"), 4},
		{"scheme mismatch is deterministic", 0, http.ErrSchemeMismatch, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var resp *http.Response
			if tc.err == nil {
				resp = &http.Response{StatusCode: tc.status}
			}
			if got := attemptsFor(resp, tc.err); got != tc.want {
				t.Errorf("attemptsFor(status=%d, err=%v) = %d, want %d", tc.status, tc.err, got, tc.want)
			}
		})
	}
	if got := attemptsFor(nil, nil); got != 1 {
		t.Errorf("attemptsFor(nil, nil) = %d, want 1", got)
	}
}

// Mixed sequences use the budget of the response that just arrived: after
// attempt n with response r, retry iff n < attemptsFor(r). Design §6.2 rule 3.
func TestRoundTrip_MixedSequencesUseTheBudgetOfTheLastResponse(t *testing.T) {
	cases := []struct {
		name     string
		script   []int
		wantCall int
	}{
		{"503 then 500s runs to four", []int{503, 500, 500, 500}, 4},
		{"500 then 503 stops at two", []int{500, 503}, 2},
		{"500,500,503 stops at three", []int{500, 500, 503}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scripted := make([]roundTripResult, len(tc.script))
			for i, s := range tc.script {
				scripted[i] = roundTripResult{statusCode: s}
			}
			stub := &fakeTransport{scripted: scripted}
			resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if got := stub.calls.Load(); int(got) != tc.wantCall {
				t.Errorf("got %d calls, want %d", got, tc.wantCall)
			}
			if resp.StatusCode != tc.script[tc.wantCall-1] {
				t.Errorf("surfaced status %d, want the last response %d", resp.StatusCode, tc.script[tc.wantCall-1])
			}
		})
	}
}

func TestRoundTrip_SuccessOnFirstAttempt(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 200, body: "ok"},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Errorf("got status %d, want 200", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 1 {
		t.Errorf("got %d calls, want 1", got)
	}
}

// A 500 is retried within the table's budget. The script is all-500 on
// purpose: [503, 502, 200] would stop at the 502, because a 502 is terminal
// and a 503 allows only one retry.
func TestRoundTrip_RetriesOn500ThenSucceeds(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 500, body: "internal"},
		{statusCode: 500, body: "internal"},
		{statusCode: 200, body: "ok"},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Errorf("got status %d, want 200", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 3 {
		t.Errorf("got %d calls, want 3", got)
	}
}

// The budget comes from the table, not from a field: 500 allows 4 attempts,
// and the last response is what the caller sees.
func TestRoundTrip_GivesUpAfterTheTableBudget(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 500}, {statusCode: 500}, {statusCode: 500}, {statusCode: 500},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 500 {
		t.Errorf("got status %d, want 500 (last response surfaced)", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 4 {
		t.Errorf("got %d calls, want exactly 4 (capped by the table)", got)
	}
}

func TestRoundTrip_RetriesOnNetworkErrorThenSucceeds(t *testing.T) {
	netErr := errors.New("connection refused")
	stub := &fakeTransport{scripted: []roundTripResult{
		{err: netErr},
		{err: netErr},
		{statusCode: 200, body: "ok"},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Errorf("got status %d, want 200", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 3 {
		t.Errorf("got %d calls, want 3", got)
	}
}

func TestRoundTrip_DoesNotRetryOn4xx(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 404, body: "not found"},
	}}
	resp, err := fast(stub).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 404 {
		t.Errorf("got status %d, want 404", resp.StatusCode)
	}
	if got := stub.calls.Load(); got != 1 {
		t.Errorf("got %d calls, want 1 (4xx must not retry)", got)
	}
}

func TestRoundTrip_HonorsContextCancellation(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 500}, {statusCode: 500}, {statusCode: 500}, {statusCode: 500},
	}}
	tr := &Transport{
		Base:           stub,
		InitialBackoff: 200 * time.Millisecond, // long enough to observe cancel
		MaxBackoff:     200 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	resp, err := tr.RoundTrip(newRequest(ctx, t))
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
	// Fewer than 4 calls, because ctx was canceled mid-backoff.
	if got := stub.calls.Load(); got >= 4 {
		t.Errorf("got %d calls, expected fewer (context cancellation should short-circuit)", got)
	}
}

func TestRoundTrip_PerAttemptTimeoutRetriesAfterSlowAttempt(t *testing.T) {
	// First attempt sleeps past the per-attempt timeout; second attempt
	// returns immediately. The retry loop should give the second attempt
	// its own clock and succeed.
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
				return
			}
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	client := &http.Client{Transport: &Transport{
		Base:              http.DefaultTransport,
		InitialBackoff:    1 * time.Millisecond,
		MaxBackoff:        5 * time.Millisecond,
		PerAttemptTimeout: 50 * time.Millisecond,
	}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Errorf("body = %q, want ok", body)
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Errorf("elapsed = %v, expected <300ms (per-attempt timeout failed to scope)", elapsed)
	}
	if got := n.Load(); got != 2 {
		t.Errorf("server saw %d calls, want 2 (1 slow + 1 fast)", got)
	}
}

// A per-attempt deadline surfaces as a network error, which the table gives
// 4 attempts.
func TestRoundTrip_PerAttemptTimeoutGivesUpAfterTheBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := &http.Client{Transport: &Transport{
		Base:              http.DefaultTransport,
		InitialBackoff:    1 * time.Millisecond,
		MaxBackoff:        5 * time.Millisecond,
		PerAttemptTimeout: 30 * time.Millisecond,
	}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err == nil {
		t.Fatal("expected error after all attempts time out")
	}
	if !strings.Contains(err.Error(), "context deadline exceeded") &&
		!errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestRoundTrip_PerAttemptTimeoutBodyReadableAfterReturn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()

	tr := &Transport{
		Base:              http.DefaultTransport,
		InitialBackoff:    1 * time.Millisecond,
		MaxBackoff:        5 * time.Millisecond,
		PerAttemptTimeout: 1 * time.Second,
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(body) != "hello" {
		t.Errorf("body = %q, want hello", body)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestRoundTrip_ParentCancelStopsRetriesNotPerAttempt(t *testing.T) {
	stub := &fakeTransport{scripted: []roundTripResult{
		{statusCode: 500}, {statusCode: 500}, {statusCode: 500}, {statusCode: 500},
	}}
	tr := &Transport{
		Base:              stub,
		InitialBackoff:    200 * time.Millisecond,
		MaxBackoff:        200 * time.Millisecond,
		PerAttemptTimeout: 1 * time.Second,
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	resp, err := tr.RoundTrip(newRequest(ctx, t))
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

// End-to-end against a real httptest server: EOF, then 500, then success.
func TestRoundTrip_EndToEndRecoversAlternatingFailures(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch n.Add(1) {
		case 1:
			// Simulate EOF mid-response: hijack the conn and close it.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("server: hijacker not available")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
		case 2:
			http.Error(w, "internal", http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	client := &http.Client{
		Transport: &Transport{
			Base:           http.DefaultTransport,
			InitialBackoff: 1 * time.Millisecond,
			MaxBackoff:     5 * time.Millisecond,
		},
		Timeout: 2 * time.Second,
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Errorf("got body %q, want %q", body, "ok")
	}
	if got := n.Load(); got != 3 {
		t.Errorf("got %d server calls, want 3 (1 EOF + 1 500 + 1 success)", got)
	}
}
```

- [ ] **Step 4: Run the tests to verify they fail**

Run: `go test ./internal/...`
Expected: FAIL to compile with exactly `undefined: attemptsFor` (two occurrences — `TestAttemptsFor_EveryRowOfTheTable` references it twice). The copied `transport.go` still declares `MaxAttempts` and `shouldRetry`, and the new test file references neither, so that is the only undefined symbol. Any other failure means the test file was not written out in full.

- [ ] **Step 5: Restructure `transport.go`**

Apply these eight edits, (a) through (h), to the copied `internal/httpretry/transport.go`. (The design estimates "roughly five hunks"; that is the diff-hunk count, not the number of edits.)

**(a) Replace the package doc** — everything from the first line down to and including the `package httpretry` clause — with:

```go
// Package httpretry provides an http.RoundTripper that retries transient
// failures with exponential backoff and jitter, on a PER-STATUS attempt
// budget.
//
// It is a port of dras/internal/httpretry, restructured: DRAS carried a
// single global attempt cap, which cannot express "503 queue_full gets 2
// attempts and 500 internal gets 4". attemptsFor is the table; the loop
// bound and the terminal condition both read it. See the design's §6.1 and
// §6.2.
//
// All requests this module makes are GETs; retrying GETs is always safe.
package httpretry
```

**(b) Delete the `MaxAttempts` field** from the `Transport` struct — its comment block and the field, DRAS `transport.go:32-34` — and **delete the whole `DefaultTransport()` function**, which is DRAS `transport.go:58-66`: line 58 is its doc comment `// DefaultTransport returns a Transport with the documented defaults.`, 59 is `func DefaultTransport() *Transport {`, and 66 is its closing brace. Delete by name, not by line number; deleting 57-65 leaves an orphan `}` and the file will not parse. There is one policy and one caller, which constructs the struct literal directly.

Update the `PerAttemptTimeout` doc comment's one stale sentence: replace

```
	// budget is therefore PerAttemptTimeout * MaxAttempts + total backoff,
```

with

```
	// budget is therefore PerAttemptTimeout * attemptsFor(...) + total backoff,
```

**(c) In `RoundTrip`, delete the `maxAttempts` defaulting block:**

```go
	maxAttempts := t.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
```

**(d) Change the loop header and the terminal condition.** The loop becomes unbounded in its header and terminates on the table:

```go
	for attempt := 1; ; attempt++ {
```

Also retarget the comment four lines above it, DRAS `transport.go:131-134`,
which still names the removed predicate:

```go
		// Parent-context cancellation must not be retried — the caller
		// gave up. Per-attempt deadlines are retryable (treated as a
		// transient slow attempt) and fall through to the attempt table.
```

and the `retry`/`isLast` block becomes:

```go
		// The budget is read from the response that JUST arrived: after
		// attempt n with response r, retry iff n < attemptsFor(r). A 503 at
		// attempt >= 2 therefore always terminates.
		isLast := attempt >= attemptsFor(resp, lastErr)
		if isLast {
```

(delete the `retry := shouldRetry(resp, lastErr)` line and the `!retry ||` from the condition; the body of the block is unchanged).

**(e) Delete the `slog.Debug` block** — DRAS `transport.go:160-173`: its comment `// Log the upcoming retry. Best-effort — never block on logger.` on line 160, the `attrs := []any{...}` construction, the two `if` appends, and the `slog.Debug(...)` call — together with the `"log/slog"` import. Delete the comment too; leaving it orphaned above `drainAndClose(resp)` is a stale comment no linter catches. Library code does not log (go-standards §7), and that line also embedded the request URL.

**(f) Delete the now-unreachable trailing `return resp, lastErr`** after the loop; the loop has no exit other than its own returns. If `go vet` says the function is missing a return, the loop header was not changed correctly in (d).

**(g) Replace `shouldRetry`** (DRAS `transport.go:221-244`) with:

```go
// attemptsFor returns the TOTAL number of attempts permitted for the
// (resp, err) pair just received, INCLUDING the attempt that produced it.
// 1 means "do not retry". This is the design's §6.2 table, keyed on status
// alone so the transport never parses a body.
func attemptsFor(resp *http.Response, err error) int {
	if err != nil {
		// Network errors (connection refused, EOF, DNS failure, a
		// per-attempt deadline) all surface as non-nil err and are
		// transient. ErrSchemeMismatch is deterministic.
		if errors.Is(err, http.ErrSchemeMismatch) {
			return 1
		}
		return 4
	}
	if resp == nil {
		return 1
	}
	switch resp.StatusCode {
	case http.StatusRequestTimeout, // 408 — transient
		http.StatusTooManyRequests,     // 429 — transient
		http.StatusInternalServerError: // 500 internal
		// 500 is NOT uniformly transient: "internal" also covers an
		// oversized payload (service.py:161-163) and an unparseable
		// volume stamp. 4 attempts is the parent design's settled number,
		// kept because genuinely transient S3 and render-resource
		// failures share the code and a status-only transport cannot
		// separate them without body sniffing. A cost accepted with open
		// eyes.
		return 4
	case http.StatusServiceUnavailable: // 503 queue_full
		// 2, not 4. Four attempts against RENDER_QUEUE_TIMEOUT=10 is
		// 4x10 + 3x2 ~= 46s, which defeats the service's fail-fast
		// contract. A 503 from an ingress is not queue_full and also gets
		// 2 — the conservative direction.
		return 2
	}
	// The default row. Everything not named above is deterministic from
	// this client's point of view: 400 (unknown_site, unsupported), 404
	// (no_recent_scan), 502 (decode_failed — DISCOVERY_TTL_SECONDS=30 pins
	// the same ScanRef, so an immediate retry replays the same failing
	// bytes), 504 (an ingress emits it when its upstream timeout is
	// shorter than a 10-16s render; retrying re-renders a scan that is
	// very likely still rendering), every 3xx, 401, 403, 501, 505, and
	// every 2xx.
	return 1
}
```

**(h) Add the gosec suppression** on the jitter line at the end of `backoffFor`:

```go
	// Full-jitter (AWS-style): pick uniform in [0, d). This avoids the
	// thundering-herd pattern where every client retries at exactly the
	// same multiple of the backoff base.
	jitterNs := rand.Int64N(int64(d)) //nolint:gosec // G404: backoff jitter, not crypto
	return time.Duration(jitterNs)
```

- [ ] **Step 6: Run the tests to verify they pass**

Run: `go test -v ./internal/...`
Expected: PASS. 13 top-level tests: `TestAttemptsFor_EveryRowOfTheTable` (16 subtests), `TestRoundTrip_MixedSequencesUseTheBudgetOfTheLastResponse` (3 subtests), `TestRoundTrip_SuccessOnFirstAttempt`, `TestRoundTrip_RetriesOn500ThenSucceeds`, `TestRoundTrip_GivesUpAfterTheTableBudget`, `TestRoundTrip_RetriesOnNetworkErrorThenSucceeds`, `TestRoundTrip_DoesNotRetryOn4xx`, `TestRoundTrip_HonorsContextCancellation`, `TestRoundTrip_PerAttemptTimeoutRetriesAfterSlowAttempt`, `TestRoundTrip_PerAttemptTimeoutGivesUpAfterTheBudget`, `TestRoundTrip_PerAttemptTimeoutBodyReadableAfterReturn`, `TestRoundTrip_ParentCancelStopsRetriesNotPerAttempt`, `TestRoundTrip_EndToEndRecoversAlternatingFailures`.

- [ ] **Step 7: Confirm the removed surface is really gone**

Run: `grep -n 'MaxAttempts\|maxAttempts\|shouldRetry\|slog\|DefaultTransport()' internal/httpretry/transport.go`
Expected: **no matches at all**, including inside comments — step 5(a)'s replacement package doc deliberately says "a single global attempt cap" rather than naming the removed field, so this grep stays a clean signal. (`http.DefaultTransport` inside `RoundTrip`'s base defaulting has no parentheses and does not match `DefaultTransport()`.)

- [ ] **Step 7a: Bring the port up to the lint gate**

Steps 3–7 produce a transport that is correct and tested, but not lint-clean: DRAS ships no linter config. Step 3's test file already passes the gate; `transport.go` does not.

Run: `task go:lint`
Expected: findings, all in `internal/httpretry/transport.go` — `gocyclo` on `RoundTrip` (19; the limit is 15), `errcheck` on the discarded `Close` and `io.Copy` results, `modernize` (`min`), `embeddedstructfieldcheck`. Do not fix them one by one: this step replaces the file with the form below, which was linted and run under `-race` on 2026-09-30.

The replacement also changes one behaviour, so that comes test-first. Every request this module makes now carries `http.NoBody` rather than a nil body (the gate's `httpNoBody` rule), and the DRAS code buffers any non-nil body — which would replace `http.NoBody` with a reader and hide from `net/http` that the request is replayable.

Append to `internal/httpretry/transport_test.go`:

```go
// roundTripFunc adapts a function to http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// http.NoBody must reach the base transport as http.NoBody. Buffering it
// would hand net/http a non-nil body with no GetBody, which switches off the
// standard library's transparent retry on a stale keep-alive connection and
// spends one of this transport's attempts instead.
func TestRoundTrip_NoBodyIsNotBuffered(t *testing.T) {
	var seen io.ReadCloser
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Body
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("ok")),
			Header:     make(http.Header),
			Request:    req,
		}, nil
	})
	resp, err := fast(base).RoundTrip(newRequest(t.Context(), t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if seen != http.NoBody {
		t.Errorf("base transport saw body %T, want http.NoBody untouched", seen)
	}
}
```

Run: `go test ./internal/... -run TestRoundTrip_NoBodyIsNotBuffered`
Expected: FAIL — `base transport saw body io.nopCloserWriterTo, want http.NoBody untouched`.

The package comment moves to its own file (go-standards §11.2). Create `internal/httpretry/doc.go`:

```go
// Package httpretry provides an http.RoundTripper that retries transient
// failures with exponential backoff and jitter, on a per-status attempt
// budget.
//
// It is a port of dras/internal/httpretry, restructured: DRAS carried a
// single global attempt cap, which cannot express "503 queue_full gets 2
// attempts and 500 internal gets 4". attemptsFor is the table; the loop's
// terminal condition reads it. See the design's §6.1 and §6.2.
//
// All requests this module makes are GETs; retrying GETs is always safe.
package httpretry
```

Then replace the whole of `internal/httpretry/transport.go` with:

```go
package httpretry

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// Transport wraps a base http.RoundTripper with bounded retry-with-backoff
// for transient failures. Retries are GET-safe (network error, 5xx, 408,
// 429). Non-transient failures (4xx other than 408/429) and successes are
// returned immediately.
type Transport struct {
	// Base is the underlying transport. Defaults to http.DefaultTransport.
	Base http.RoundTripper

	// InitialBackoff is the wait before the first retry. Subsequent retries
	// double the wait up to MaxBackoff. Defaults to 1s.
	InitialBackoff time.Duration

	// MaxBackoff caps the per-retry wait. Defaults to 30s.
	MaxBackoff time.Duration

	// PerAttemptTimeout, if > 0, bounds each individual request attempt.
	// Each attempt's context is derived from the parent request context
	// with this deadline; on expiry the attempt fails with
	// context.DeadlineExceeded and the retry loop tries again. The overall
	// budget is therefore PerAttemptTimeout * attemptsFor(...) + total backoff,
	// rather than one shared deadline. This is the standard fix for
	// "Client.Timeout exceeded while awaiting headers" — a single slow
	// attempt can no longer starve subsequent attempts of budget.
	//
	// Set this instead of http.Client.Timeout: the latter applies a single
	// deadline to the entire round-trip including all retries, which
	// defeats the retry loop when an individual attempt is slow.
	PerAttemptTimeout time.Duration
}

// RoundTrip executes req with retry-on-transient-failure. The request body
// is buffered up front so it can be replayed on each attempt. Context
// cancellation aborts the retry loop immediately.
//
// When PerAttemptTimeout > 0, each attempt runs under its own derived
// context with that deadline. The returned response's Body wraps the
// per-attempt cancel so closing the body releases the timer; callers must
// close the body as usual.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	initial := t.InitialBackoff
	if initial <= 0 {
		initial = 1 * time.Second
	}
	maxBackoff := t.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = 30 * time.Second
	}

	// Buffer the body so we can reset it on each attempt.
	bodyBytes, err := bufferBody(req)
	if err != nil {
		return nil, err
	}

	for attempt := 1; ; attempt++ {
		// Bail before issuing if the parent context is already done.
		if err := req.Context().Err(); err != nil {
			return nil, err
		}

		resp, cancel, lastErr := t.attempt(base, req, bodyBytes)

		// Parent-context cancellation must not be retried — the caller
		// gave up. Per-attempt deadlines are retryable (treated as a
		// transient slow attempt) and fall through to the attempt table.
		if pErr := req.Context().Err(); pErr != nil {
			drainAndClose(resp)
			if cancel != nil {
				cancel()
			}
			return nil, pErr
		}

		// The budget is read from the response that JUST arrived: after
		// attempt n with response r, retry iff n < attemptsFor(r). A 503 at
		// attempt >= 2 therefore always terminates.
		isLast := attempt >= attemptsFor(resp, lastErr)
		if isLast {
			// Terminal: success, non-transient error, or out of attempts.
			// Wrap the body so closing it releases the per-attempt
			// context timer; callers already close response bodies.
			if resp != nil && cancel != nil {
				resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
			} else if cancel != nil {
				cancel()
			}
			return resp, lastErr
		}

		// Compute wait before next attempt; honor Retry-After if present.
		wait := backoffFor(attempt, initial, maxBackoff, resp)

		// Drain and close any previous response body so the connection
		// can be reused, then release the per-attempt context.
		drainAndClose(resp)
		if cancel != nil {
			cancel()
		}

		if err := sleep(req.Context(), wait); err != nil {
			return nil, err
		}
	}
}

// attempt issues one request. When PerAttemptTimeout is set the attempt gets
// its own deadline, derived from the parent request context; otherwise the
// parent context is reused and the returned cancel func is nil.
func (t *Transport) attempt(base http.RoundTripper, req *http.Request, bodyBytes []byte) (*http.Response, context.CancelFunc, error) {
	attemptReq := req
	var cancel context.CancelFunc
	if t.PerAttemptTimeout > 0 {
		var attemptCtx context.Context
		attemptCtx, cancel = context.WithTimeout(req.Context(), t.PerAttemptTimeout)
		attemptReq = req.WithContext(attemptCtx)
	}
	if bodyBytes != nil {
		attemptReq.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}
	resp, err := base.RoundTrip(attemptReq)
	return resp, cancel, err
}

// sleep waits out the backoff, returning ctx.Err() if the parent context
// ends first.
func sleep(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	}
}

// drainAndClose discards and closes a response body, ignoring errors. The
// drain lets the underlying connection return to the pool for reuse.
func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	io.Copy(io.Discard, resp.Body) //nolint:errcheck // best-effort drain; only connection reuse depends on it
	resp.Body.Close()              //nolint:errcheck // read-only
}

// cancelOnClose wraps a response body so that Close() also cancels the
// per-attempt context. The caller's normal "defer resp.Body.Close()" then
// releases the timer; without this the timer would leak until it fires
// (bounded by PerAttemptTimeout but still ugly).
type cancelOnClose struct {
	io.ReadCloser

	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// attemptsFor returns the TOTAL number of attempts permitted for the
// (resp, err) pair just received, INCLUDING the attempt that produced it.
// 1 means "do not retry". This is the design's §6.2 table, keyed on status
// alone so the transport never parses a body.
func attemptsFor(resp *http.Response, err error) int {
	if err != nil {
		// Network errors (connection refused, EOF, DNS failure, a
		// per-attempt deadline) all surface as non-nil err and are
		// transient. ErrSchemeMismatch is deterministic.
		if errors.Is(err, http.ErrSchemeMismatch) {
			return 1
		}
		return 4
	}
	if resp == nil {
		return 1
	}
	switch resp.StatusCode {
	case http.StatusRequestTimeout, // 408 — transient
		http.StatusTooManyRequests,     // 429 — transient
		http.StatusInternalServerError: // 500 internal
		// 500 is NOT uniformly transient: "internal" also covers an
		// oversized payload (service.py:161-163) and an unparseable
		// volume stamp. 4 attempts is the parent design's settled number,
		// kept because genuinely transient S3 and render-resource
		// failures share the code and a status-only transport cannot
		// separate them without body sniffing. A cost accepted with open
		// eyes.
		return 4
	case http.StatusServiceUnavailable: // 503 queue_full
		// 2, not 4. Four attempts against RENDER_QUEUE_TIMEOUT=10 is
		// 4x10 + 3x2 ~= 46s, which defeats the service's fail-fast
		// contract. A 503 from an ingress is not queue_full and also gets
		// 2 — the conservative direction.
		return 2
	}
	// The default row. Everything not named above is deterministic from
	// this client's point of view: 400 (unknown_site, unsupported), 404
	// (no_recent_scan), 502 (decode_failed — DISCOVERY_TTL_SECONDS=30 pins
	// the same ScanRef, so an immediate retry replays the same failing
	// bytes), 504 (an ingress emits it when its upstream timeout is
	// shorter than a 10-16s render; retrying re-renders a scan that is
	// very likely still rendering), every 3xx, 401, 403, 501, 505, and
	// every 2xx.
	return 1
}

// backoffFor returns the wait duration before retry attempt+1. Honors a
// Retry-After response header (in seconds) when present. Otherwise uses
// exponential backoff with full jitter capped at maxBackoff.
func backoffFor(attempt int, initial, maxBackoff time.Duration, resp *http.Response) time.Duration {
	if resp != nil {
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs >= 0 {
				return min(time.Duration(secs)*time.Second, maxBackoff)
			}
		}
	}
	// Exponential: initial, 2*initial, 4*initial, ... capped at max.
	d := initial << (attempt - 1)
	if d <= 0 || d > maxBackoff {
		d = maxBackoff
	}
	// Full-jitter (AWS-style): pick uniform in [0, d). This avoids the
	// thundering-herd pattern where every client retries at exactly the
	// same multiple of the backoff base.
	jitterNs := rand.Int64N(int64(d)) //nolint:gosec // G404: backoff jitter, not crypto
	return time.Duration(jitterNs)
}

// bufferBody reads and closes the request body so it can be replayed on each
// attempt. A request with no body — nil or http.NoBody — yields nil and is
// left untouched: replacing http.NoBody with a reader would hide from
// net/http that the request is replayable.
func bufferBody(req *http.Request) ([]byte, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	bodyBytes, err := io.ReadAll(req.Body)
	req.Body.Close() //nolint:errcheck // read-only
	if err != nil {
		return nil, err
	}
	return bodyBytes, nil
}
```

What this changes relative to Step 5's result, so the diff against DRAS stays explicable:

- `RoundTrip` keeps the loop, the parent-cancel check and the `attemptsFor` terminal condition. Three blocks move out of it unchanged: `bufferBody` (the up-front body read), `attempt` (one request under its per-attempt deadline) and `sleep` (the backoff wait). That takes its complexity from 19 to 15.
- `bufferBody` leaves `http.NoBody` alone — the one behaviour change, covered by the test above.
- The three discarded results use go-standards §4.4's form, `//nolint:errcheck // <why>`, instead of `_ =`.
- `backoffFor` clamps with the builtin `min`; `cancelOnClose` has an empty line after its embedded field; the package comment is in `doc.go`.

Run: `go test -race -v ./internal/... 2>&1 | grep -c '^--- PASS: Test'`
Expected: `14` — Step 6's thirteen plus `TestRoundTrip_NoBodyIsNotBuffered`.

Run: `task go:lint`
Expected: `0 issues.`

Run Step 7's `grep` again.
Expected: still no matches.

- [ ] **Step 8: Verify lint and the whole suite**

Run: `task go:lint`
Expected: exit 0, no findings.

Run: `task go:test`
Expected: `ok` for all three packages, 35 Go tests total (2 + 5 in `radar`, 14 in `radarclient`, 14 in `httpretry`).

- [ ] **Step 9: Commit**

```bash
git add internal/httpretry .taskfiles/go.yml
git commit -m "feat(client): port DRAS's retry transport onto a per-status attempt table"
```

---

### Task 7: `Config`, `New`, the transport stack, `PNG`, `GeoJSON`, and response decoding

**Kind:** additive

**Files:**
- Create: `radarclient/client.go`
- Create: `radarclient/sites.go`
- Test: `radarclient/client_test.go`
- Test: `radarclient/example_test.go`
- Modify: `go.mod`, `go.sum` (the one direct dependency)

**Interfaces:**
- Consumes: `APIError` and the six sentinels (Task 3); `Metadata`, `decodeMetadata` (Task 4); `PNGOption`, `GeoJSONOption`, `Encoding`, `EncodingBase64` (Task 5); `httpretry.Transport` (Task 6); `radar.NearestSite`, `radar.IsValidSite` (Task 2).
- Produces: `type Config struct{ BaseURL string; Timeout time.Duration; UserAgent string; Transport http.RoundTripper }`, `const DefaultTimeout = 60 * time.Second`, `func New(cfg Config) (*Client, error)`, `type Client`, `type Scan struct{ Data []byte; Metadata Metadata }`, `func (c *Client) PNG(ctx context.Context, site string, opts ...PNGOption) (*Scan, error)`, `func (c *Client) GeoJSON(ctx context.Context, site string, opts ...GeoJSONOption) (*Scan, error)`, and the re-exports `NearestSite`, `IsValidSite` and `NormalizeSite`. The package-level test fixtures `testEnvelope` (a string) and `testPayload` (a `[]byte`) are declared in `radarclient/client_test.go` and are consumed by Task 8. Tasks 8, 9 and 11 all use this surface.

- [ ] **Step 1: Add the one direct dependency**

```bash
go get go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp@v0.71.0
```

Run: `grep -n otelhttp go.mod`
Expected: a line naming `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.71.0`. At this point **nothing imports it yet**, so `go get` records it inside the indirect block, marked `// indirect`. That is correct and expected; Step 6's `go mod tidy`, after `client.go` imports it, promotes it to a direct `require`. If the module proxy is unreachable, report BLOCKED — do not vendor, do not hand-write `go.sum`, and do not ship an un-instrumented transport.

Note also that this command, not Step 6's `go mod tidy`, is what rewrites the `go 1.25` directive to `go 1.25.0`.

- [ ] **Step 2: Write the failing tests**

Create `radarclient/client_test.go`:

```go
package radarclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testEnvelope = `{"site":"TLX","icao":"KTLX","source":"l2","product":"base_reflectivity",` +
	`"requested_product":"base_reflectivity","format":"png","scan_time":"2026-09-22T17:04:31Z",` +
	`"elevation_deg":0.5,"vcp":212,"bbox":null,"data_age_seconds":12.5,"complete":true,` +
	`"service_version":"test"}`

var testPayload = []byte("\x89PNG\r\n\x1a\nnot-really-a-png")

// recorder captures what the handler saw. The handler runs on the server's
// goroutine and the assertions run on the test's, so every field is behind
// the mutex — without it `go test -race` reports a data race the moment
// anyone adds the flag.
type recorder struct {
	mu    sync.Mutex
	calls int
	query string
	ua    string
	path  string
}

func (r *recorder) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.query = req.URL.RawQuery
	r.ua = req.Header.Get("User-Agent")
	r.path = req.URL.Path
}

func (r *recorder) snapshot() (calls int, query, ua, path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, r.query, r.ua, r.path
}

// payloadServer answers /v1/scan/* under whichever encoding was asked for,
// with the same payload bytes either way.
func payloadServer(t *testing.T, rec *recorder) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.Header().Set("X-Radar-Metadata", testEnvelope)
		if r.URL.Query().Get("encoding") == "base64" {
			w.Header().Set("Content-Type", "application/json")
			body := map[string]any{
				"data":     base64.StdEncoding.EncodeToString(testPayload),
				"metadata": json.RawMessage(testEnvelope),
			}
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testPayload)
	}))
}

func newTestClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: baseURL, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestNew_RejectsAnEmptyBaseURL(t *testing.T) {
	_, err := New(Config{})
	if err == nil {
		t.Fatal("New accepted an empty BaseURL")
	}
	if !strings.Contains(err.Error(), "BaseURL is required") {
		t.Errorf("err = %v, want it to say BaseURL is required", err)
	}
}

func TestNew_RejectsAnUnparseableBaseURL(t *testing.T) {
	_, err := New(Config{BaseURL: "http://[::1"})
	if err == nil {
		t.Fatal("New accepted an unparseable BaseURL")
	}
	if !strings.Contains(err.Error(), "parse BaseURL") {
		t.Errorf("err = %v, want it to mention parsing BaseURL", err)
	}
}

func TestNew_RejectsANonHTTPScheme(t *testing.T) {
	_, err := New(Config{BaseURL: "ftp://radar:8080"})
	if err == nil {
		t.Fatal("New accepted a non-http scheme")
	}
	if !strings.Contains(err.Error(), "scheme must be http or https") {
		t.Errorf("err = %v, want it to name the scheme requirement", err)
	}
	// A scheme with no host parses cleanly and would otherwise build
	// requests to nowhere.
	if _, err := New(Config{BaseURL: "http:///"}); err == nil {
		t.Error("New accepted a BaseURL with no host")
	} else if !strings.Contains(err.Error(), "no host") {
		t.Errorf("err = %v, want it to say the BaseURL has no host", err)
	}
}

func TestNew_TrimsATrailingSlashAndLeavesClientTimeoutZero(t *testing.T) {
	c, err := New(Config{BaseURL: "http://radar:8080/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.baseURL != "http://radar:8080" {
		t.Errorf("baseURL = %q, want the trailing slash trimmed", c.baseURL)
	}
	// http.Client.Timeout stays ZERO: one deadline shared across retries
	// would let a single slow attempt starve the whole budget.
	if c.http.Timeout != 0 {
		t.Errorf("http.Client.Timeout = %v, want 0", c.http.Timeout)
	}
	if DefaultTimeout != 60*time.Second {
		t.Errorf("DefaultTimeout = %v, want 60s", DefaultTimeout)
	}
}

func TestTimeout_BoundsEachAttemptRatherThanTheCall(t *testing.T) {
	// Config.Timeout must reach httpretry.Transport.PerAttemptTimeout.
	// Asserting a copy of the value on the Client would only prove the copy,
	// so assert the behaviour: a server that never answers must fail fast at
	// the configured deadline, not hang for DefaultTimeout.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, Timeout: 40 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// The context deadline is load-bearing, not belt-and-braces. If the
	// regression this test targets is "PerAttemptTimeout never gets set",
	// there is NO deadline anywhere — http.Client.Timeout is zero by design
	// — so c.PNG would never return, and the elapsed-time assertion below
	// would never run. Without this, that regression hangs `task go:test`
	// for go test's 10-minute default and then panics, instead of failing
	// here in a few seconds with a message that says what broke.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	start := time.Now()
	if _, err := c.PNG(ctx, "TLX"); err == nil {
		t.Fatal("expected an error once every attempt timed out")
	}
	// 4 attempts at 40ms, plus backoff. Far under DefaultTimeout, and far
	// over a single 40ms attempt — which is what proves it is PER-attempt.
	// At the ceiling this is the context deadline firing, which is the
	// failure, not the pass.
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("elapsed = %v; Timeout did not reach PerAttemptTimeout", elapsed)
	}
}

func TestPNG_RawEncodingReadsTheHeaderAndTheBody(t *testing.T) {
	rec := &recorder{}
	srv := payloadServer(t, rec)
	defer srv.Close()

	scan, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX",
		WithSource(SourceL2), WithRangeKM(230), WithWidth(1200))
	if err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if !bytes.Equal(scan.Data, testPayload) {
		t.Errorf("Data = %q, want the payload bytes", scan.Data)
	}
	if scan.Metadata.Site != "TLX" || scan.Metadata.VCP != 212 {
		t.Errorf("Metadata = %+v, want the decoded envelope", scan.Metadata)
	}
	_, query, _, _ := rec.snapshot()
	if !strings.Contains(query, "format=png") {
		t.Errorf("query = %q, want format=png", query)
	}
	for _, want := range []string{"source=l2", "range_km=230", "width=1200"} {
		if !strings.Contains(query, want) {
			t.Errorf("query = %q, want it to contain %q", query, want)
		}
	}
	if strings.Contains(query, "min_dbz") {
		t.Errorf("query = %q, must not carry min_dbz on a PNG request", query)
	}
}

func TestBothEncodings_YieldByteIdenticalData(t *testing.T) {
	// The assertion that Encoding really is only a transport detail.
	srv := payloadServer(t, &recorder{})
	defer srv.Close()
	c := newTestClient(t, srv.URL)

	raw, err := c.GeoJSON(t.Context(), "TLX")
	if err != nil {
		t.Fatalf("GeoJSON raw: %v", err)
	}
	b64, err := c.GeoJSON(t.Context(), "TLX", WithEncoding(EncodingBase64))
	if err != nil {
		t.Fatalf("GeoJSON base64: %v", err)
	}
	if !bytes.Equal(raw.Data, b64.Data) {
		t.Errorf("raw Data %q != base64 Data %q", raw.Data, b64.Data)
	}
	// reflect.DeepEqual, not !=: Metadata carries a []float64 and is
	// therefore not a comparable type.
	if !reflect.DeepEqual(raw.Metadata, b64.Metadata) {
		t.Errorf("raw Metadata %+v != base64 Metadata %+v", raw.Metadata, b64.Metadata)
	}
}

func TestErrors_EveryShapeOnANon2xx(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		body         string
		wantCode     string
		wantSentinel error
	}{
		{"unknown_site", 400, `{"error":"unknown_site","detail":"unknown radar site"}`, "unknown_site", ErrUnknownSite},
		{"unsupported", 400, `{"error":"unsupported","detail":"invalid width"}`, "unsupported", ErrUnsupported},
		{"no_recent_scan", 404, `{"error":"no_recent_scan","detail":"no scan in 30m"}`, "no_recent_scan", ErrNoRecentScan},
		{"decode_failed", 502, `{"error":"decode_failed","detail":"bad volume"}`, "decode_failed", ErrDecodeFailed},
		{"queue_full", 503, `{"error":"queue_full","detail":"render queue is full"}`, "queue_full", ErrQueueFull},
		{"internal", 500, `{"error":"internal","detail":"internal error"}`, "internal", ErrInternal},
		// An unrecognized code keeps its Code and unwraps to ErrInternal.
		{"seventh code", 400, `{"error":"teapot","detail":"nope"}`, "teapot", ErrInternal},
		// A router 405: the envelope says unsupported at a status that is
		// NOT STATUS_FOR_CODE["unsupported"]. This is what Status is for.
		{"router 405", 405, `{"error":"unsupported","detail":"Method Not Allowed"}`, "unsupported", ErrUnsupported},
		// Not the envelope at all: an ingress's HTML, and an empty body.
		{"ingress html", 502, `<html><body>502 Bad Gateway</body></html>`, "internal", ErrInternal},
		{"empty body", 503, ``, "internal", ErrInternal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// Retry-After: 0 keeps a retried row fast.
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX")
			if err == nil {
				t.Fatal("expected an error")
			}
			if !errors.Is(err, tc.wantSentinel) {
				t.Errorf("errors.Is(err, %v) = false; err = %v", tc.wantSentinel, err)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("errors.As did not yield *APIError; err = %v", err)
			}
			if apiErr.Code != tc.wantCode {
				t.Errorf("Code = %q, want %q", apiErr.Code, tc.wantCode)
			}
			if apiErr.Status != tc.status {
				t.Errorf("Status = %d, want %d", apiErr.Status, tc.status)
			}
			// An ingress error page is not a short human string and must
			// never be echoed into Detail.
			if strings.Contains(apiErr.Detail, "<html>") {
				t.Errorf("Detail echoed the body: %q", apiErr.Detail)
			}
		})
	}
}

func TestTransportFaults_AreNotMappedOntoTheSixCodes(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		opts    []PNGOption
	}{
		{"absent metadata header", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(testPayload)
		}, nil},
		{"malformed metadata header", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Radar-Metadata", "{not json")
			_, _ = w.Write(testPayload)
		}, nil},
		{"non-RFC3339 scan_time", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Radar-Metadata", strings.Replace(testEnvelope,
				`"scan_time":"2026-09-22T17:04:31Z"`, `"scan_time":"22 Sep 2026"`, 1))
			_, _ = w.Write(testPayload)
		}, nil},
		{"base64 body that is not base64", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Radar-Metadata", testEnvelope)
			_, _ = w.Write([]byte(`{"data":"!!!not base64!!!","metadata":` + testEnvelope + `}`))
		}, []PNGOption{WithEncoding(EncodingBase64)}},
		{"base64 envelope with no metadata member", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Radar-Metadata", testEnvelope)
			_, _ = w.Write([]byte(`{"data":""}`))
		}, []PNGOption{WithEncoding(EncodingBase64)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX", tc.opts...)
			if err == nil {
				t.Fatal("expected an error")
			}
			// A client-side or transport fault must not tell the caller the
			// SERVICE failed.
			if errors.Is(err, ErrInternal) {
				t.Errorf("err was flattened into ErrInternal: %v", err)
			}
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				t.Errorf("err became an *APIError: %+v", apiErr)
			}
		})
	}
}

func TestUnknownSite_ShortCircuitsWithZeroRequests(t *testing.T) {
	rec := &recorder{}
	srv := payloadServer(t, rec)
	defer srv.Close()

	_, err := newTestClient(t, srv.URL).PNG(t.Context(), "ZZZ")
	if !errors.Is(err, ErrUnknownSite) {
		t.Errorf("err = %v, want ErrUnknownSite", err)
	}
	if calls, _, _, _ := rec.snapshot(); calls != 0 {
		t.Errorf("server saw %d requests, want 0 (the allowlist guard runs first)", calls)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("errors.As did not yield *APIError; err = %v", err)
	}
	if apiErr.Status != 400 {
		t.Errorf("Status = %d, want 400 (STATUS_FOR_CODE[\"unknown_site\"])", apiErr.Status)
	}
}

func TestSiteIsNormalizedIntoThePath(t *testing.T) {
	rec := &recorder{}
	srv := payloadServer(t, rec)
	defer srv.Close()

	if _, err := newTestClient(t, srv.URL).PNG(t.Context(), "  ktlx  "); err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if _, _, _, path := rec.snapshot(); path != "/v1/scan/KTLX" {
		t.Errorf("path = %q, want /v1/scan/KTLX (normalized form)", path)
	}
}

func TestUserAgent_SentOnlyWhenNonEmpty(t *testing.T) {
	rec := &recorder{}
	srv := payloadServer(t, rec)
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, UserAgent: "dras/1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.PNG(t.Context(), "TLX"); err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if _, _, ua, _ := rec.snapshot(); ua != "dras/1.2.3" {
		t.Errorf("User-Agent = %q, want dras/1.2.3", ua)
	}

	if _, err := newTestClient(t, srv.URL).PNG(t.Context(), "TLX"); err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if _, _, ua, _ := rec.snapshot(); ua == "dras/1.2.3" {
		t.Error("User-Agent was still ours after a Config with no UserAgent")
	}
}

func TestTransportError_DoesNotLeakTheRequestURL(t *testing.T) {
	// *url.Error embeds the full scheme://host/path?query. This must go, per
	// design §5.3 and Global Constraint 10.
	//
	// A stub transport is not enough to prove that — a bare sentinel carries
	// no address, so the assertion would hold even if wrapTransport did
	// nothing. So: dial a port with nothing listening, through the real
	// stack, and read the error that actually comes back.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	addr := listener.Addr().String()
	_ = listener.Close() // now nothing is listening on addr

	c, err := New(Config{BaseURL: "http://" + addr, Timeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.PNG(t.Context(), "TLX", WithSource(SourceL2), WithRangeKM(230))
	if err == nil {
		t.Fatal("expected a dial failure")
	}
	text := err.Error()
	for _, leak := range []string{"http://", "?", "format=png", "source=l2", "range_km"} {
		if strings.Contains(text, leak) {
			t.Errorf("error text leaks %q: %s", leak, text)
		}
	}
	if !strings.Contains(text, "radar GET /v1/scan/TLX") {
		t.Errorf("error text = %q, want it to name the method and path", text)
	}
	// The inner error is kept on purpose — see the ruling in the plan
	// header. Callers must still be able to branch on it.
	if errors.Is(err, ErrInternal) {
		t.Errorf("a transport error was flattened into ErrInternal: %v", err)
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		t.Errorf("a transport error became an *APIError: %+v", apiErr)
	}
}

func TestTransportError_UnwrapsToTheStdlibError(t *testing.T) {
	// The other half of the same ruling: scrubbing must not destroy the
	// chain. A per-attempt deadline has to stay visible as
	// context.DeadlineExceeded.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, Timeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// The handler blocks until the request context is done, so the ONLY
	// thing that can end this call is the per-attempt deadline. If that
	// deadline is ever dropped, PNG never returns — http.Client.Timeout is
	// zero by design — and `task go:test` hangs for go test's 10-minute
	// default and then panics.
	//
	// The backstop is WithCancel plus AfterFunc, NOT WithTimeout: a
	// deadline here would surface as context.DeadlineExceeded and satisfy
	// the assertion below, turning the regression into a false pass.
	// Cancellation surfaces as context.Canceled, which fails it.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer time.AfterFunc(20*time.Second, cancel).Stop()

	if _, err := c.PNG(ctx, "TLX"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want it to unwrap to context.DeadlineExceeded", err)
	}
}

// countingTransport records attempts and serves a scripted status sequence.
type countingTransport struct {
	calls    atomic.Int32
	statuses []int
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	i := int(c.calls.Add(1)) - 1
	status := c.statuses[len(c.statuses)-1]
	if i < len(c.statuses) {
		status = c.statuses[i]
	}
	h := http.Header{}
	h.Set("Retry-After", "0") // keep the backoff at zero
	body := `{"error":"internal","detail":"internal error"}`
	if status == 200 {
		h.Set("X-Radar-Metadata", testEnvelope)
		body = string(testPayload)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}

func TestConfigTransport_IsWrappedByRetryNotBypassedByIt(t *testing.T) {
	// The seam is the BASE transport, so retry and otel always wrap it.
	// An HTTPClient seam would have discarded both silently.
	base := &countingTransport{statuses: []int{500, 500, 200}}
	c, err := New(Config{BaseURL: "http://radar.internal:8080", Transport: base})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	scan, err := c.PNG(t.Context(), "TLX")
	if err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if got := base.calls.Load(); got != 3 {
		t.Errorf("base transport saw %d calls, want 3 (retry must wrap it)", got)
	}
	if !bytes.Equal(scan.Data, testPayload) {
		t.Errorf("Data = %q, want the payload", scan.Data)
	}
}

func TestReExports_MatchTheRootPackage(t *testing.T) {
	if !IsValidSite("KTLX") {
		t.Error("IsValidSite(\"KTLX\") = false")
	}
	if got := NormalizeSite("  ktlx  "); got != "KTLX" {
		t.Errorf("NormalizeSite = %q, want KTLX", got)
	}
	code, distance := NearestSite(35.34, -97.28)
	if code != "TLX" || distance <= 0 {
		t.Errorf("NearestSite = (%q, %v), want (TLX, >0)", code, distance)
	}
}
```

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test ./radarclient/...`
Expected: FAIL to compile — `undefined:` errors naming symbols this task introduces (`New`, `Config`, `Client`, `DefaultTimeout`, `IsValidSite`, `NormalizeSite`, `NearestSite`). The compiler prints the first few and then `too many errors`; which ones it prints varies.

- [ ] **Step 4: Write the site re-exports**

Create `radarclient/sites.go`:

```go
package radarclient

import "github.com/jacaudi/radar"

// NearestSite returns the 3-char code of the site closest to (lat, lon) and
// the great-circle distance in km. Either identifier form is accepted as
// input everywhere, so the result can be fed straight back to PNG or
// GeoJSON.
//
// It is a re-export of radar.NearestSite: the site table lives in the root
// package because //go:embed cannot reach a parent directory, and a consumer
// should still import exactly one package.
func NearestSite(lat, lon float64) (code string, distanceKM float64) {
	return radar.NearestSite(lat, lon)
}

// IsValidSite reports whether code names a known site under either
// identifier form, case-insensitively. It is a re-export of
// radar.IsValidSite.
func IsValidSite(code string) bool { return radar.IsValidSite(code) }

// NormalizeSite returns the canonical form of a site identifier: upper-cased
// and trimmed, in whichever of the two identifier forms was given. It is a
// re-export of radar.NormalizeSite, and it is the single place the
// normalization rule (sites.py:71-79) lives on the Go side.
func NormalizeSite(code string) string { return radar.NormalizeSite(code) }
```

- [ ] **Step 5: Write the client**

Create `radarclient/client.go`:

```go
package radarclient

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/jacaudi/radar/internal/httpretry"
)

// DefaultTimeout is the per-attempt deadline when Config.Timeout is zero.
//
// Not 30s. A PNG render takes 10-16s native and ~40s under Rosetta, on top
// of up to RENDER_QUEUE_TIMEOUT=10s of queue wait and a 10-20 MB Level II
// download; the route handler is synchronous in a threadpool, so a client
// disconnect does not cancel an in-flight render; and there is no render
// coalescing. At 30s one slow-but-healthy render becomes up to four renders
// of the same scan from a single caller, each holding a worker.
const DefaultTimeout = 60 * time.Second

// maxErrorBodyBytes caps how much of a non-2xx body is read before decoding.
// An ingress can answer with an arbitrarily large HTML page.
const maxErrorBodyBytes = 64 << 10

// Config configures a Client. The zero value is not usable: BaseURL is
// required.
type Config struct {
	// BaseURL is the service root, e.g. "http://radar:8080". Required.
	// A trailing "/" is trimmed.
	BaseURL string

	// Timeout is the PER-ATTEMPT deadline, not a deadline for the whole
	// call. Zero means DefaultTimeout. A caller who genuinely wants no
	// per-attempt deadline sets a very large value.
	Timeout time.Duration

	// UserAgent is sent when non-empty.
	UserAgent string

	// Transport is the BASE round tripper; nil means the package default.
	// Retry and otel ALWAYS wrap it.
	//
	// This is deliberately not an *http.Client seam. Setting an
	// *http.Client would silently discard the retry policy, the otel
	// wrapping and Timeout, so a consumer injecting a client merely to set
	// a proxy would lose retries with no signal.
	Transport http.RoundTripper
}

// Client talks to one radar service. It is safe for concurrent use.
type Client struct {
	baseURL   string
	userAgent string
	http      *http.Client
}

// Scan is one rendered scan: the payload bytes under whatever encoding was
// requested, plus the parsed metadata envelope.
//
// Data is []byte for both formats. json.RawMessage IS []byte, so one field
// serves a PNG and a GeoJSON document alike.
type Scan struct {
	Data     []byte
	Metadata Metadata
}

// New validates cfg and builds a Client.
//
// It returns an error where DRAS's renderer.New panics (client.go:53-55): a
// panic in a library constructor takes the consumer's process down at wiring
// time with a stack trace instead of a message it can log.
func New(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		return nil, errors.New("radarclient.New: BaseURL is required")
	}
	parsed, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("radarclient.New: parse BaseURL %q: %w", cfg.BaseURL, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("radarclient.New: BaseURL scheme must be http or https, got %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("radarclient.New: BaseURL has no host: %q", cfg.BaseURL)
	}

	perAttempt := cfg.Timeout
	if perAttempt <= 0 {
		perAttempt = DefaultTimeout
	}
	base := cfg.Transport
	if base == nil {
		base = defaultBaseTransport()
	}

	// otelhttp on the OUTSIDE: every attempt then carries the same
	// traceparent and exactly one client span is produced per call.
	stack := otelhttp.NewTransport(&httpretry.Transport{
		Base:              base,
		InitialBackoff:    1 * time.Second,
		MaxBackoff:        30 * time.Second,
		PerAttemptTimeout: perAttempt,
	})

	return &Client{
		baseURL:   strings.TrimSuffix(cfg.BaseURL, "/"),
		userAgent: cfg.UserAgent,
		// http.Client.Timeout is deliberately ZERO. A single deadline
		// shared across retries lets one slow attempt starve the whole
		// budget; the per-attempt deadline is the bound.
		http: &http.Client{Transport: stack}, //nolint:tricorder // httptimeout: one deadline shared across retries would let a slow attempt starve the budget; httpretry.PerAttemptTimeout bounds each attempt
	}, nil
}

// defaultBaseTransport clones http.DefaultTransport rather than using it, so
// the connection pool is not shared with every other DefaultClient user in
// the consumer's process, and raises the TLS floor to 1.3.
//
// ResponseHeaderTimeout is deliberately left at ZERO despite go-standards
// §15.1 showing 10s: a PNG render takes 10-16s native and ~40s under Rosetta
// BEFORE the first response byte, so any response-header timeout short
// enough to be useful would abort every render. The per-attempt deadline
// (DefaultTimeout) is the bound §15.1's field exists to provide.
//
// The DIAL and HANDSHAKE timeouts are a different matter and DO take §15.1's
// values. A clone of http.DefaultTransport inherits a 30s dial and a 10s
// handshake, so a black-holed SYN would burn two thirds of a 60s attempt
// before the first retry — and unlike a slow render, nothing legitimate
// takes 30s to connect.
func defaultBaseTransport() http.RoundTripper {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	c := t.Clone()
	c.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	c.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	c.TLSHandshakeTimeout = 5 * time.Second
	c.MaxIdleConnsPerHost = 10
	c.MaxConnsPerHost = 25
	return c
}

// PNG renders the site's most recent scan as a Cartopy PPI image.
func (c *Client) PNG(ctx context.Context, site string, opts ...PNGOption) (*Scan, error) {
	q := url.Values{"format": []string{"png"}}
	for _, o := range opts {
		o.applyPNG(q)
	}
	return c.do(ctx, site, q)
}

// GeoJSON renders the site's most recent scan as reflectivity isobands.
func (c *Client) GeoJSON(ctx context.Context, site string, opts ...GeoJSONOption) (*Scan, error) {
	q := url.Values{"format": []string{"geojson"}}
	for _, o := range opts {
		o.applyGeoJSON(q)
	}
	return c.do(ctx, site, q)
}

func (c *Client) do(ctx context.Context, site string, q url.Values) (*Scan, error) {
	// The allowlist guard runs BEFORE any request is built: an unknown site
	// costs zero round trips, mirroring the service's own ordering
	// (service.py:116 resolves the site before any S3 call). The NORMALIZED
	// form is what goes into the path, and NormalizeSite is the one place
	// that rule lives — never a second inline ToUpper/TrimSpace here.
	normalized := NormalizeSite(site)
	if !IsValidSite(normalized) {
		return nil, &APIError{
			Code:   "unknown_site",
			Detail: fmt.Sprintf("unknown site: %q", site),
			Status: 400,
		}
	}

	path := "/v1/scan/" + url.PathEscape(normalized)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path+"?"+q.Encode(), http.NoBody)
	if err != nil {
		return nil, c.wrapTransport(path, err)
	}
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.wrapTransport(path, err)
	}
	defer func() {
		// Bounded: the drain exists only to let the connection return to
		// the pool, so there is no reason to read an unbounded body the
		// decoders below already consumed. The PAYLOAD read is deliberately
		// unbounded — its size is the service's own MAX_PAYLOAD_BYTES
		// contract, and a second limit here would be that constant copied
		// across a network boundary (Global Constraint 11).
		io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes)) //nolint:errcheck // best-effort drain; only connection reuse depends on it
		resp.Body.Close()                                                 //nolint:errcheck // read-only
	}()

	// Status FIRST. Error responses carry no X-Radar-Metadata — _error()
	// sets only Retry-After (app.py:286-294) and the router handler sets no
	// headers at all — so parsing the header before branching on status
	// would turn every 400 into a malformed-header transport error.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, decodeAPIError(resp)
	}

	if q.Get("encoding") == string(EncodingBase64) {
		return decodeBase64Scan(path, resp)
	}
	return decodeRawScan(path, resp)
}

// wrapTransport wraps a transport-layer failure, stripping the *url.Error
// shell so the request URL — scheme, host, path and query — never reaches
// the error text.
//
// The inner error is KEPT, with %w. A *net.OpError underneath may still name
// host:port, which is deliberate: this is a library, and discarding the
// chain the way Stormglass's app-level scrubber does would take
// errors.Is(err, context.DeadlineExceeded) and every other transport
// predicate away from both consumers.
func (c *Client) wrapTransport(path string, err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	return fmt.Errorf("radar %s %s: %w", http.MethodGet, path, err)
}

// decodeAPIError turns a non-2xx response into an *APIError, in the order
// design §5.2 states.
func decodeAPIError(resp *http.Response) error {
	var envelope struct {
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	// A body that cannot be read is handled exactly like one that is not the
	// envelope: both leave envelope.Error empty.
	if body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes)); err == nil {
		err = json.Unmarshal(body, &envelope)
		if err != nil {
			envelope.Error = ""
		}
	}
	if envelope.Error == "" {
		// Not the envelope at all: an ingress's HTML on a 502/503/504, or
		// an empty body. The body is NOT echoed into Detail — an ingress
		// error page is not a short human string. This matches what
		// Stormglass already does (proxy.go:206-210).
		return &APIError{
			Code:   "internal",
			Detail: statusText(resp.StatusCode),
			Status: resp.StatusCode,
		}
	}
	// A code outside the closed set keeps its Code and unwraps to
	// ErrInternal (APIError.Unwrap). Never a nil error, never a seventh
	// sentinel invented at runtime.
	return &APIError{Code: envelope.Error, Detail: envelope.Detail, Status: resp.StatusCode}
}

func statusText(status int) string {
	return cmp.Or(http.StatusText(status), "HTTP "+strconv.Itoa(status))
}

func decodeRawScan(path string, resp *http.Response) (*Scan, error) {
	raw := resp.Header.Get("X-Radar-Metadata")
	if raw == "" {
		return nil, fmt.Errorf("radar %s %s: response carries no X-Radar-Metadata header", http.MethodGet, path)
	}
	md, err := decodeMetadata([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("radar %s %s: %w", http.MethodGet, path, err)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("radar %s %s: read body: %w", http.MethodGet, path, err)
	}
	return &Scan{Data: data, Metadata: md}, nil
}

func decodeBase64Scan(path string, resp *http.Response) (*Scan, error) {
	var envelope struct {
		Data     string          `json:"data"`
		Metadata json.RawMessage `json:"metadata"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return nil, fmt.Errorf("radar %s %s: decode base64 envelope: %w", http.MethodGet, path, err)
	}
	if len(envelope.Metadata) == 0 {
		return nil, fmt.Errorf("radar %s %s: base64 envelope carries no metadata member", http.MethodGet, path)
	}
	md, err := decodeMetadata(envelope.Metadata)
	if err != nil {
		return nil, fmt.Errorf("radar %s %s: %w", http.MethodGet, path, err)
	}
	data, err := base64.StdEncoding.DecodeString(envelope.Data)
	if err != nil {
		return nil, fmt.Errorf("radar %s %s: decode base64 data: %w", http.MethodGet, path, err)
	}
	return &Scan{Data: data, Metadata: md}, nil
}
```

- [ ] **Step 6: Tidy and verify the dependency graph**

Run: `go mod tidy`
Expected: `go.mod` now carries `go 1.25.0`, one direct `require` for `otelhttp v0.71.0`, and an indirect block containing `go.opentelemetry.io/otel v1.46.0`, `go.opentelemetry.io/otel/metric v1.46.0`, `go.opentelemetry.io/otel/trace v1.46.0`, `github.com/felixge/httpsnoop`, `github.com/go-logr/logr`, `github.com/go-logr/stdr`, `github.com/cespare/xxhash/v2` and `go.opentelemetry.io/auto/sdk`.

- [ ] **Step 7: Run the tests to verify they pass**

Run: `go test -v ./radarclient/...`
Expected: PASS. 30 top-level tests in the `radarclient` package (14 from Tasks 3-5, 16 from this one). `TestErrors_EveryShapeOnANon2xx` runs 10 subtests and `TestTransportFaults_AreNotMappedOntoTheSixCodes` runs 5.

**The package now takes about 10 seconds, and that is correct.** Three tests deliberately exhaust the retry budget against `New`'s hardcoded 1s/2s/4s jittered backoff, with no `Retry-After` to shorten it: `TestTransportError_UnwrapsToTheStdlibError` (~5s), `TestTimeout_BoundsEachAttemptRatherThanTheCall` (~4.5s) and `TestTransportError_DoesNotLeakTheRequestURL` (~1.5s). The jitter ceiling puts the worst case across the three at about 21s. Every other test in the package is under 10ms.

If `TestConfigTransport_IsWrappedByRetryNotBypassedByIt` takes more than ~1 second, the `Retry-After: 0` header is not reaching `backoffFor` — check that `countingTransport` sets it on every response, not only the failures.

- [ ] **Step 7a: Add the example**

go-standards §2 and §8.1: API usage is shown by a testable `ExampleXxx` function in the external `_test` package, with an `// Output:` comment so `go test` runs it.

Create `radarclient/example_test.go`:

```go
package radarclient_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/jacaudi/radar/radarclient"
)

// A stand-in for the radar service, so the example runs without one.
func exampleService() *httptest.Server {
	const envelope = `{"site":"TLX","icao":"KTLX","source":"l3","product":"N0B",` +
		`"requested_product":"N0B","format":"geojson","scan_time":"2026-09-22T17:04:31Z",` +
		`"elevation_deg":0.5,"vcp":212,"bbox":null,"data_age_seconds":12.5,"complete":true,` +
		`"service_version":"example"}`
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Radar-Metadata", envelope)
		w.Header().Set("Content-Type", "application/geo+json")
		fmt.Fprint(w, `{"type":"FeatureCollection","features":[]}`)
	}))
}

func ExampleClient_GeoJSON() {
	srv := exampleService()
	defer srv.Close()

	c, err := radarclient.New(radarclient.Config{BaseURL: srv.URL})
	if err != nil {
		fmt.Println("new:", err)
		return
	}
	scan, err := c.GeoJSON(context.Background(), "KTLX",
		radarclient.WithSource(radarclient.SourceL3),
		radarclient.WithMinDBZ(20),
	)
	if err != nil {
		fmt.Println("geojson:", err)
		return
	}
	fmt.Println(scan.Metadata.Site, scan.Metadata.Product, len(scan.Data))
	// Output: TLX N0B 42
}
```

Run: `go test -v ./radarclient/ -run ExampleClient_GeoJSON`
Expected: `--- PASS: ExampleClient_GeoJSON`. To see it bite, change the `// Output:` line's `42` to `43`, run it again and confirm it FAILS with `got:` / `want:`, then change it back.

- [ ] **Step 8: Verify the whole gate**

Run: `task go:lint`
Expected: exit 0, no findings.

Run: `task test`
Expected: `370 passed` on the Python leg, `ok` on all three Go packages.

- [ ] **Step 9: Commit**

```bash
git add go.mod go.sum radarclient/client.go radarclient/sites.go radarclient/client_test.go radarclient/example_test.go
git commit -m "feat(client): Config, New, the transport stack, and both encodings"
```

---

### Task 8: The retry table, through the real stack

**Kind:** additive

**Files:**
- Test: `radarclient/retry_test.go`

**Interfaces:**
- Consumes: `New`, `Config`, `Client.PNG`, and the package-level test fixtures `testEnvelope string` / `testPayload []byte` — all declared in Task 7's `radarclient/client_test.go`, in this same package; and the table in `internal/httpretry` (Task 6).
- Produces: nothing exported. This is the regression test against inheriting DRAS's stock `shouldRetry`.

**Why it is its own task:** Task 6 proves `attemptsFor` in isolation. This proves `New` actually *wires* it — `cfg.Transport` is left **nil**, so the request travels the real `otelhttp → httpretry → cloned DefaultTransport` stack to a real `httptest` server. A client that built the stack wrongly passes every Task 6 test and fails here.

- [ ] **Step 1: Write the failing test**

Create `radarclient/retry_test.go`:

```go
package radarclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// attemptCountingServer answers with a scripted status sequence, repeating
// the last entry once the script runs out, and counts requests.
//
// Retry-After: 0 on every response keeps the test fast: the ported
// backoffFor honours an integer Retry-After for ANY status, so a 4-attempt
// row costs no wall-clock instead of ~3s at the 1s default backoff.
func attemptCountingServer(t *testing.T, seen *atomic.Int32, statuses ...int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i := int(seen.Add(1)) - 1
		status := statuses[len(statuses)-1]
		if i < len(statuses) {
			status = statuses[i]
		}
		w.Header().Set("Retry-After", "0")
		if status == 200 {
			w.Header().Set("X-Radar-Metadata", testEnvelope)
			_, _ = w.Write(testPayload)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"internal","detail":"internal error"}`))
	}))
}

func TestRetryTable_ThroughTheRealStack(t *testing.T) {
	cases := []struct {
		name     string
		statuses []int
		want     int32
	}{
		// Every row of design §6.2, homogeneous.
		{"400 is deterministic", []int{400}, 1},
		{"404 is deterministic", []int{404}, 1},
		{"502 replays the same bytes", []int{502}, 1},
		{"503 queue_full gets 2", []int{503}, 2},
		{"500 internal gets 4", []int{500}, 4},
		{"408 is transient", []int{408}, 4},
		{"429 is transient", []int{429}, 4},
		{"504 is dropped from the stock set", []int{504}, 1},
		// The default row.
		{"401 default row", []int{401}, 1},
		{"403 default row", []int{403}, 1},
		{"501 default row", []int{501}, 1},
		{"505 default row", []int{505}, 1},
		{"200 terminates immediately", []int{200}, 1},
		// The three mixed sequences named in §6.2 rule 3: the budget is
		// the one belonging to the response that just arrived.
		{"503 then 500s runs to four", []int{503, 500, 500, 500}, 4},
		{"500 then 503 stops at two", []int{500, 503}, 2},
		{"500,500,503 stops at three", []int{500, 500, 503}, 3},
		// And a recovery.
		{"500,500,200 succeeds on the third", []int{500, 500, 200}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seen atomic.Int32
			srv := attemptCountingServer(t, &seen, tc.statuses...)
			defer srv.Close()

			// cfg.Transport is deliberately NIL: this must exercise the
			// stack New builds, not internal/httpretry in isolation.
			c, err := New(Config{BaseURL: srv.URL, Timeout: 5 * time.Second})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			scan, err := c.PNG(t.Context(), "TLX")

			last := tc.statuses[min(int(tc.want), len(tc.statuses))-1]
			if last == 200 {
				if err != nil {
					t.Fatalf("PNG: %v", err)
				}
				if scan == nil {
					t.Fatal("scan is nil on a 200")
				}
			} else {
				if err == nil {
					t.Fatalf("expected an error for status %d", last)
				}
				var apiErr *APIError
				if !errors.As(err, &apiErr) {
					t.Fatalf("errors.As did not yield *APIError; err = %v", err)
				}
				if apiErr.Status != last {
					t.Errorf("Status = %d, want the last response %d", apiErr.Status, last)
				}
			}
			if got := seen.Load(); got != tc.want {
				t.Errorf("server saw %d attempts, want %d", got, tc.want)
			}
		})
	}
}
```

- [ ] **Step 2: Run the test to verify it bites**

This is a regression test over code that already works, so its red state has
to be produced deliberately. Replace the **entire** transport-stack statement
in `New` — all six lines, from `stack :=` down to and including the `})` —
with the two lines below. Replacing only the first line leaves a dangling
composite literal (`syntax error: unexpected :`), and deleting the literal
without the `_ =` line leaves the `internal/httpretry` import unused; either
way you get a build failure rather than the finding this step is looking for.

Replace:

```go
	stack := otelhttp.NewTransport(&httpretry.Transport{
		Base:              base,
		InitialBackoff:    1 * time.Second,
		MaxBackoff:        30 * time.Second,
		PerAttemptTimeout: perAttempt,
	})
```

with:

```go
	_ = httpretry.Transport{} // TEMPORARY — keeps the import used
	stack := otelhttp.NewTransport(base)
```

Run: `go test ./radarclient/ -run TestRetryTable`
Expected: FAIL — the `503`, `500`, `408`, `429` and mixed-sequence rows report `server saw 1 attempts, want 2` (or `want 4`, or `want 3`). It must be a test failure, not a build failure; a build failure means the replacement was partial.

Then restore the file from the last commit:

Run: `git checkout -- radarclient/client.go && git diff --stat radarclient/client.go`
Expected: no output from `git diff --stat` — the file is back to its committed state.

- [ ] **Step 3: Run the test to verify it passes**

Run: `go test -v ./radarclient/ -run TestRetryTable`
Expected: PASS, 17 subtests. Wall time for **this test** under 2 seconds; if a row takes seconds, `Retry-After: 0` is not reaching `backoffFor`. That bound is specific to `-run TestRetryTable` — the `radarclient` package as a whole takes ~10s because of the three backoff-exhausting tests named in Task 7 Step 7, which is expected and not a failure of this check.

- [ ] **Step 4: Verify the gate**

Run: `task go:lint && task go:test`
Expected: both exit 0.

- [ ] **Step 5: Commit**

```bash
git add radarclient/retry_test.go
git commit -m "test(client): assert every retry-table row through the stack New builds"
```

---

### Task 9: The compile-error guarantee

**Kind:** additive

**Files:**
- Create: `radarclient/testdata/badopts/badopts.go`
- Test: `radarclient/vet_test.go`

**Interfaces:**
- Consumes: `Client.GeoJSON`, `WithRangeKM` (Tasks 5 and 7).
- Produces: nothing exported.

**Why `go vet` and not a build tag:** three obvious approaches were measured and none works. `go vet ./...` skips `testdata` entirely; a build-tagged file inside the client package makes `go test -tags` report `[build failed]` for the whole package; an example file that fails to compile breaks every command. Driving `go vet` at an explicit `./testdata/badopts` path does work — `testdata` is only skipped for wildcard patterns.

- [ ] **Step 1: Write the failing test**

Create `radarclient/vet_test.go`:

```go
package radarclient_test

import (
	"bytes"
	"os/exec"
	"testing"
)

// The two option interfaces exist so that passing a PNG-only option to
// GeoJSON is a COMPILE error rather than a 400 from the service
// (service.py:200-218). Nothing else in the suite can assert that, because a
// test that asserts a compile failure cannot itself compile.
//
// So: radarclient/testdata/badopts is a package that must NOT build, and this
// test drives go vet at it and reads the message.
func TestPNGOptionOnGeoJSONIsACompileError(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "vet", "./testdata/badopts").CombinedOutput()
	if err == nil {
		t.Fatalf("go vet ./testdata/badopts succeeded; the option interfaces are not sealed.\n%s", out)
	}
	if !bytes.Contains(out, []byte("missing method applyGeoJSON")) {
		t.Errorf("go vet failed for the wrong reason.\ngot:\n%s\nwant a message containing %q",
			out, "missing method applyGeoJSON")
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./radarclient/ -run TestPNGOptionOnGeoJSON`
Expected: FAIL — `go vet` cannot find the package `./testdata/badopts`, so `err != nil` but the output does not contain `missing method applyGeoJSON`; the assertion on the message fails. (If it reports `err == nil`, something else is wrong — report BLOCKED.)

- [ ] **Step 3: Write the package that must not compile**

Create `radarclient/testdata/badopts/badopts.go`:

```go
// Package badopts must NOT compile. It is the subject of
// radarclient/vet_test.go's TestPNGOptionOnGeoJSONIsACompileError, which drives
// go vet at this directory and asserts the failure message.
//
// It lives under testdata/ so that no wildcard build, test, vet or lint
// pattern picks it up. Do not "fix" it.
package badopts

import (
	"context"

	"github.com/jacaudi/radar/radarclient"
)

func mustNotCompile(c *radarclient.Client) {
	// WithRangeKM returns a PNGOnlyOption. GeoJSON takes GeoJSONOption. The compiler
	// must reject this:
	//   cannot use radarclient.WithRangeKM(230) (value of struct type
	//   radarclient.PNGOnlyOption) as radarclient.GeoJSONOption value in
	//   argument to c.GeoJSON: radarclient.PNGOnlyOption does not implement
	//   radarclient.GeoJSONOption (missing method applyGeoJSON)
	_, _ = c.GeoJSON(context.Background(), "TLX", radarclient.WithRangeKM(230))
}
```

- [ ] **Step 4: Run the test to verify it passes**

Run: `go test -v ./radarclient/ -run TestPNGOptionOnGeoJSON`
Expected: PASS.

- [ ] **Step 5: Confirm no wildcard pattern picks the package up**

Run: `go build . ./radarclient/... ./internal/... && go vet . ./radarclient/... ./internal/...`
Expected: both exit 0. If `badopts` is reached by these patterns, the file is in the wrong directory.

Run: `task go:lint`
Expected: exit 0. `golangci-lint` must not report `mustNotCompile` as unused, because it never walks `testdata`.

- [ ] **Step 6: Commit**

```bash
git add radarclient/testdata/badopts/badopts.go radarclient/vet_test.go
git commit -m "test(client): assert the option interfaces make a format mismatch a compile error"
```

---

### Task 10: The contract fixture, both halves

**Kind:** additive

**Files:**
- Create: `service/tests/fixtures/metadata_envelope.json`
- Create: `service/tests/test_metadata_contract.py`
- Test: `radarclient/contract_test.go`

**Interfaces:**
- Consumes: `decodeMetadata`, `Metadata` (Task 4); `radar_service.model.Metadata`, `DecodedScan`, `radar_service.sites.Site` on the Python side.
- Produces: the committed fixture, read by both suites.

**Why committed rather than generated:** `go:test` must not depend on `py:test` having run; the taskfile's aggregate does not order them for that purpose. A field added, removed or renamed in `model.py` fails the **Python** half, which is the gate.

- [ ] **Step 1: Write the failing Python half**

Create `service/tests/test_metadata_contract.py`:

```python
"""The Go client's metadata contract, with Python as the source of truth.

service/tests/fixtures/metadata_envelope.json is committed and read by BOTH
suites: this test asserts Metadata.to_dict() still produces it, and
radarclient/contract_test.go asserts the Go decoder still reads it. A field added,
removed or renamed in model.py fails here first.
"""

from __future__ import annotations

import json
from datetime import UTC, datetime
from pathlib import Path

from radar_service.model import DecodedScan, Metadata
from radar_service.sites import Site

FIXTURE = Path(__file__).parent / "fixtures" / "metadata_envelope.json"


def _known_scan() -> DecodedScan:
    """A DecodedScan with every field pinned, so to_dict() is deterministic."""
    return DecodedScan(
        radar=None,
        site=Site(code="TLX", icao="KTLX", lat=35.333333, lon=-97.277778),
        source="l3",
        product="N0Q",
        requested_product="N0B",
        scan_time=datetime(2026, 9, 22, 17, 4, 31, tzinfo=UTC),
        elevation_deg=0.5,
        vcp=212,
        field_name="reflectivity",
        complete=True,
        uploaded_at=datetime(2026, 9, 22, 17, 6, 54, tzinfo=UTC),
    )


def test_to_dict_matches_the_committed_fixture() -> None:
    metadata = Metadata.from_scan(
        _known_scan(),
        fmt="geojson",
        bbox=[-99.1, 34.0, -95.4, 36.6],
        data_age_seconds=143.25,
        service_version="1.4.0",
    )
    expected = json.loads(FIXTURE.read_text(encoding="utf-8"))
    assert metadata.to_dict() == expected
```

- [ ] **Step 2: Run the Python test to verify it fails**

Run: `cd service && uv run pytest tests/test_metadata_contract.py -v`
Expected: FAIL — `FileNotFoundError` for `fixtures/metadata_envelope.json`.

- [ ] **Step 3: Write the failing Go half**

Create `radarclient/contract_test.go`:

```go
package radarclient

import (
	"os"
	"reflect"
	"testing"
	"time"
)

// The other half of the contract test. The fixture is Python's output
// (service/tests/test_metadata_contract.py asserts to_dict() still produces
// it); this asserts the Go decoder still reads every field of it.
func TestMetadataDecoder_MatchesTheCommittedFixture(t *testing.T) {
	raw, err := os.ReadFile("../service/tests/fixtures/metadata_envelope.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	md, err := decodeMetadata(raw)
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
	}
	want := Metadata{
		Site:             "TLX",
		ICAO:             "KTLX",
		Source:           "l3",
		Product:          "N0Q",
		RequestedProduct: "N0B",
		Format:           "geojson",
		ScanTime:         time.Date(2026, 9, 22, 17, 4, 31, 0, time.UTC),
		ElevationDeg:     0.5,
		VCP:              212,
		DataAgeSeconds:   143.25,
		Complete:         true,
		ServiceVersion:   "1.4.0",
	}
	wantBBox := []float64{-99.1, 34.0, -95.4, 36.6}
	if len(md.BBox) != len(wantBBox) {
		t.Fatalf("BBox = %v, want %v", md.BBox, wantBBox)
	}
	for i := range wantBBox {
		if md.BBox[i] != wantBBox[i] {
			t.Errorf("BBox[%d] = %v, want %v", i, md.BBox[i], wantBBox[i])
		}
	}
	if !md.ScanTime.Equal(want.ScanTime) {
		t.Errorf("ScanTime = %v, want %v", md.ScanTime, want.ScanTime)
	}
	// reflect.DeepEqual, not !=: Metadata carries a []float64.
	md.BBox, md.ScanTime = nil, time.Time{}
	want.ScanTime = time.Time{}
	if !reflect.DeepEqual(md, want) {
		t.Errorf("Metadata = %+v, want %+v", md, want)
	}
}
```

Note the relative path: Go tests run with the working directory set to the package directory, so `radarclient/` reaches the fixture as `../service/tests/fixtures/metadata_envelope.json`. This is a read of a committed file, not a write, so go-standards §8.1's "never write to the repo working directory from tests" is not in play.

- [ ] **Step 4: Run the Go test to verify it fails**

Run: `go test ./radarclient/ -run TestMetadataDecoder_MatchesTheCommittedFixture`
Expected: FAIL — `read fixture: open ../service/tests/fixtures/metadata_envelope.json: no such file or directory`. Both halves are now red for the same reason, which is the point: the fixture is the contract.

- [ ] **Step 5: Write the fixture**

Create `service/tests/fixtures/metadata_envelope.json`. It must be exactly what `to_dict()` produces for the scan above — the key order below is `to_dict()`'s insertion order (`model.py:152-170`), which JSON does not require but which makes the file diff-readable:

```json
{
  "site": "TLX",
  "icao": "KTLX",
  "source": "l3",
  "product": "N0Q",
  "requested_product": "N0B",
  "format": "geojson",
  "scan_time": "2026-09-22T17:04:31Z",
  "elevation_deg": 0.5,
  "vcp": 212,
  "bbox": [-99.1, 34.0, -95.4, 36.6],
  "data_age_seconds": 143.25,
  "complete": true,
  "service_version": "1.4.0"
}
```

- [ ] **Step 6: Run both halves to verify they pass**

Run: `cd service && uv run pytest tests/test_metadata_contract.py -v`
Expected: PASS, 1 test, 0 warnings.

Run: `go test -v ./radarclient/ -run TestMetadataDecoder_MatchesTheCommittedFixture`
Expected: PASS.

Run: `task py:test`
Expected: `371 passed` (370 baseline + 1), 0 warnings.

Run: `task py:lint`
Expected: exit 0 — `ruff check`, `ruff format --check` and `mypy src` all clean. If `ruff format --check` complains about the new file, run `task py:fmt` and re-check.

- [ ] **Step 7: Verify the whole gate**

Run: `task test`
Expected: `371 passed` on the Python leg; `ok` on all three Go packages.

Run: `task lint`
Expected: exit 0 on both legs.

- [ ] **Step 8: Commit**

```bash
git add service/tests/fixtures/metadata_envelope.json service/tests/test_metadata_contract.py radarclient/contract_test.go
git commit -m "test: pin the metadata envelope contract with a fixture both suites read"
```

---

### Task 11: The integration leg, against the running container

**Kind:** additive

**Files:**
- Create: `radarclient/client_integration_test.go`
- Modify: `taskfile.yml` (add `smoke:client`, wire it into `smoke`)
- Modify: `.taskfiles/go.yml` (add `test-integration`)
- Modify: `.claude/CLAUDE.md` (Step 7a)

**Interfaces:**
- Consumes: the whole public surface (Task 7).
- Produces: `task smoke:client`, and an eleventh check in `task smoke`.

**Why:** the project's standing rule is that a green unit suite has never proven a render works, and every rendering defect this service has had shipped with the whole suite green. The client's equivalent failure modes are exactly the ones a fixture cannot show: real header-name casing through a real ASGI stack, the real `Content-Type` on each encoding, the real base64 envelope, a real `Retry-After`.

- [ ] **Step 1: Write the integration test**

Create `radarclient/client_integration_test.go`:

```go
//go:build integration

package radarclient_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jacaudi/radar/radarclient"
)

// baseURL is where task smoke:client points this test. A fixture cannot
// prove real header casing through a real ASGI stack, the real Content-Type
// per encoding, the real base64 envelope, or a real Retry-After.
func baseURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("RADAR_BASE_URL")
	if url == "" {
		t.Skip("RADAR_BASE_URL is unset; run via `task smoke:client`")
	}
	return url
}

// siteFor reads the site from the environment rather than hardcoding it:
// taskfile.yml's SITE var owns that value, and a const here would silently
// diverge from it — rendering a different, unwarmed site while smoke:wire
// still passed.
func siteFor(t *testing.T) string {
	t.Helper()
	if s := os.Getenv("RADAR_SITE"); s != "" {
		return s
	}
	t.Skip("RADAR_SITE is unset; run via `task smoke:client`")
	return ""
}

func newClient(t *testing.T) *radarclient.Client {
	t.Helper()
	// 180s per attempt: a cold PNG render is 10-16s native and ~40s under
	// Rosetta, and the container in `task smoke` runs linux/amd64. Only the
	// PNG subtest is likely to be a cache hit — smoke:wire warms
	// ?source=l2&format=png (taskfile.yml) and nothing else — so the
	// GeoJSON subtest pays for a cold render, and even the PNG misses if a
	// new Level II chunk lands first (service.py folds the chunk count into
	// the cache key, and discovery TTL is 30s).
	c, err := radarclient.New(radarclient.Config{
		BaseURL:   baseURL(t),
		Timeout:   180 * time.Second,
		UserAgent: "radar-smoke-client/1",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestIntegration_PNGGeoJSONEncodingsAndAnErrorPath(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	site := siteFor(t)

	t.Run("png returns bytes and a decodable envelope", func(t *testing.T) {
		scan, err := c.PNG(ctx, site, radarclient.WithSource(radarclient.SourceL2))
		if err != nil {
			t.Fatalf("PNG: %v", err)
		}
		if len(scan.Data) == 0 {
			t.Fatal("PNG returned zero bytes")
		}
		if len(scan.Data) < 8 || string(scan.Data[1:4]) != "PNG" {
			t.Errorf("Data does not start with a PNG signature: % x", scan.Data[:min(8, len(scan.Data))])
		}
		if scan.Metadata.Site == "" || scan.Metadata.Format != "png" {
			t.Errorf("Metadata = %+v, want a populated envelope with format=png", scan.Metadata)
		}
		if scan.Metadata.ScanTime.IsZero() {
			t.Error("ScanTime is zero; the RFC3339 parse did not run")
		}
	})

	t.Run("geojson parses as a FeatureCollection", func(t *testing.T) {
		scan, err := c.GeoJSON(ctx, site, radarclient.WithSource(radarclient.SourceL2))
		if err != nil {
			t.Fatalf("GeoJSON: %v", err)
		}
		var doc struct {
			Type     string            `json:"type"`
			Features []json.RawMessage `json:"features"`
		}
		if err := json.Unmarshal(scan.Data, &doc); err != nil {
			t.Fatalf("GeoJSON body is not JSON: %v", err)
		}
		if doc.Type != "FeatureCollection" {
			t.Errorf("type = %q, want FeatureCollection", doc.Type)
		}
		if scan.Metadata.Format != "geojson" {
			t.Errorf("Metadata.Format = %q, want geojson", scan.Metadata.Format)
		}
	})

	t.Run("base64 yields byte-identical data", func(t *testing.T) {
		raw, err := c.GeoJSON(ctx, site, radarclient.WithSource(radarclient.SourceL2))
		if err != nil {
			t.Fatalf("GeoJSON raw: %v", err)
		}
		b64, err := c.GeoJSON(ctx, site,
			radarclient.WithSource(radarclient.SourceL2),
			radarclient.WithEncoding(radarclient.EncodingBase64))
		if err != nil {
			t.Fatalf("GeoJSON base64: %v", err)
		}
		if !bytes.Equal(raw.Data, b64.Data) {
			t.Errorf("encoding changed the payload: %d raw bytes vs %d base64 bytes",
				len(raw.Data), len(b64.Data))
		}
	})

	t.Run("a real server-side error returns a code from the closed set", func(t *testing.T) {
		// This must make a ROUND TRIP. GeoJSON(ctx, "ZZZ") would not: the
		// local allowlist guard short-circuits it with zero requests, and
		// Task 7 already covers that path against httptest. What is
		// untested without a container is decodeAPIError against a REAL
		// envelope, at real header casing, through a real ASGI stack.
		//
		// width=10 violates app.py:189's ge=200, so FastAPI's
		// RequestValidationError reaches _validation_handler (app.py:72-84)
		// and comes back as 400 {"error":"unsupported","detail":"invalid
		// width: ..."} — for zero render cost, and one attempt under the
		// retry table's 400 row.
		_, err := c.PNG(ctx, site, radarclient.WithWidth(10))
		if err == nil {
			t.Fatal("PNG with width=10 succeeded; the service did not reject it")
		}
		if !errors.Is(err, radarclient.ErrUnsupported) {
			t.Fatalf("err = %v, want ErrUnsupported", err)
		}
		var apiErr *radarclient.APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("errors.As did not yield *APIError; err = %v", err)
		}
		if apiErr.Status != 400 {
			t.Errorf("Status = %d, want 400", apiErr.Status)
		}
		if apiErr.Detail == "" {
			t.Error("Detail is empty; the envelope's detail did not survive decoding")
		}
		closed := map[string]bool{
			"unknown_site": true, "unsupported": true, "no_recent_scan": true,
			"decode_failed": true, "queue_full": true, "internal": true,
		}
		if !closed[apiErr.Code] {
			t.Errorf("Code = %q, which is outside the closed set", apiErr.Code)
		}
	})

	t.Run("the local allowlist guard still fires", func(t *testing.T) {
		_, err := c.GeoJSON(ctx, "ZZZ")
		if !errors.Is(err, radarclient.ErrUnknownSite) {
			t.Fatalf("GeoJSON(ZZZ) err = %v, want ErrUnknownSite", err)
		}
	})
}
```

- [ ] **Step 2: Verify the tag keeps it out of the normal suite**

Run: `go test ./radarclient/...`
Expected: `ok  	github.com/jacaudi/radar/radarclient` — the Go test count is unchanged from Task 10.

Run: `go test -v ./radarclient/ | grep -c 'RUN   TestIntegration' || true`
Expected: `0`. (The `|| true` matters: `grep -c` exits 1 when it counts zero, which a `set -e` shell would treat as a failure.)

- [ ] **Step 3: Verify it compiles under the tag**

Run: `go vet -tags integration ./radarclient/...`
Expected: exit 0.

- [ ] **Step 4: Verify the test actually exercises the network, rather than silently passing**

A test that skips is not a test. Point it at a port with nothing listening and confirm it FAILS rather than skipping or passing:

Run: `RADAR_BASE_URL=http://127.0.0.1:9 RADAR_SITE=KSGF go test -tags integration -count=1 -v -timeout 2m -run TestIntegration ./radarclient/...`
Expected: FAIL in roughly 15 seconds. **Four of the five subtests fail**, each reporting a dial failure such as `PNG: radar GET /v1/scan/KSGF: dial tcp 127.0.0.1:9: connect: connection refused` (a network error gets 4 attempts, hence the ~15s). The fifth, `the local allowlist guard still fires`, **passes** — correctly, because it never leaves the process. A mixed result is the right red state here, not a wrong one. Port 9 is `discard`: reserved, and never listening.

Run: `go test -tags integration -count=1 -v -run TestIntegration ./radarclient/...`
Expected: `ok`, with `--- SKIP` and `RADAR_BASE_URL is unset; run via task smoke:client`. The `-v` is required — without it the skip is invisible and the bare `ok` is indistinguishable from a pass. This confirms the guard works, and is why the negative case above had to run first.

- [ ] **Step 5: Add the taskfile leg**

go-standards §8.1: a repository with integration tests has a `test-integration` task in `.taskfiles/go.yml`. Edit `.taskfiles/go.yml`, adding this task directly after `test:`:

```yaml
  test-integration:
    desc: Run the integration tests against the service at RADAR_BASE_URL
    cmds:
      # Reads RADAR_BASE_URL and RADAR_SITE from the environment; the test
      # skips without them. -timeout bounds the whole LEG, and go test's 10m
      # default is not enough: five subtests make six network calls between
      # them, and a single pathological call is 4 attempts at the 180s
      # per-attempt deadline plus backoff (~12 minutes). 15m is a backstop
      # against a hung container, not a budget anyone should reach.
      - go test -tags integration -count=1 -v -timeout 15m -run TestIntegration ./radarclient/...
```

It is deliberately not part of `go:ci`: it needs a running service.

Then edit `taskfile.yml`. Add this task after `smoke:wire`:

```yaml
  smoke:client:
    # NOT internal: the skip message in client_integration_test.go tells the reader
    # to run `task smoke:client`, and an internal task refuses to run by
    # name (exit 202). It still needs a container — start one with
    # `task smoke:up` first, or just run `task smoke`.
    desc: Drive the Go client against a container already running on PORT
    env:
      RADAR_BASE_URL: http://localhost:{{.PORT}}
      # SITE is owned by the vars block; never hardcode it in the Go test.
      RADAR_SITE: "{{.SITE}}"
    cmds:
      - |
        set -e
        echo "== client =="
        # A shell call, not `- task: go:test-integration`: a task invoked that
        # way does not inherit this task's env (measured), and the test would
        # skip.
        task go:test-integration
```

Then add the leg to the `smoke` task's command list, between `smoke:wire` and `smoke:viewer`:

```yaml
  smoke:
    desc: Application smoke test — real data through the container, onto a map
    deps: [build]
    cmds:
      - defer: { task: smoke:down }
      - task: smoke:up
      # Eight wire-level checks, then the Go client against the same
      # container, then the viewer — the only one that can catch a response
      # that is valid and still renders to a blank map.
      - task: smoke:wire
      - task: smoke:client
      - task: smoke:viewer
```

- [ ] **Step 6: Run the full smoke test**

First confirm Docker is reachable. `task smoke` has `deps: [build]`, which runs `docker build --platform linux/amd64`, and a missing or stopped daemon is neither an `Expected:` mismatch nor one of the branches below.

Run: `docker info >/dev/null 2>&1 && echo DOCKER_OK || echo DOCKER_UNAVAILABLE`
Expected: `DOCKER_OK`. **If it prints `DOCKER_UNAVAILABLE`:** commit Steps 1-5's work with the message below, then report `PAUSED — Docker unavailable, task smoke not run`, naming this step. Do not install Docker, do not start it, and do not mark the task complete — Step 6 is the only thing that proves the client works against real data.

Then run the smoke test **detached**, because it takes 15-25 minutes on this machine (amd64 under Rosetta) and a foreground command is capped at 10 minutes. The exit status must travel **in the log**, not through `wait`: Global Constraint 14 says the shell does not persist between commands, so the background job is not a child of any later shell and `wait` would return immediately having waited for nothing.

Run: `( task smoke; echo "SMOKE_EXIT=$?" ) > /tmp/radar-smoke.log 2>&1 &`
Expected: returns immediately.

Then poll until the sentinel appears. Do **not** start a second `task smoke` — that pays the 15-25 minutes twice:

Run: `tail -3 /tmp/radar-smoke.log`
Expected: repeat every couple of minutes. While it runs, the tail shows build or check progress; when it finishes, the last line is `SMOKE_EXIT=<n>`.

Run: `grep SMOKE_EXIT /tmp/radar-smoke.log`
Expected: `SMOKE_EXIT=0`. Any other value is a smoke-test failure — read the log for which check failed. The `== client ==` section must show `TestIntegration_PNGGeoJSONEncodingsAndAnErrorPath` passing with all **five** subtests: `png returns bytes and a decodable envelope`, `geojson parses as a FeatureCollection`, `base64 yields byte-identical data`, `a real server-side error returns a code from the closed set`, `the local allowlist guard still fires`.

If `smoke:client` fails while `smoke:wire` passed, the defect is in the client, not the service — read the failure message and fix forward. If `smoke:wire` itself fails, the taskfile edit broke the existing legs: `git diff taskfile.yml` and restore.

- [ ] **Step 7: Look at the picture**

Run: `open tools/viewer/viewer-smoke.png` (or `gram tools/viewer/viewer-smoke.png`)
Expected: a map with reflectivity painted on it. This plan adds no renderer change, so the image must look exactly as it did before the branch; a blank or changed map means `smoke:client` perturbed the container's cache or queue state and is a finding to report, not to ignore.

- [ ] **Step 7a: Bring `.claude/CLAUDE.md` up to date**

The project instructions still describe a Python-only repository and list the Go client as not built. Edit `.claude/CLAUDE.md`:

1. **Layout** — in the fenced layout block, add these lines directly under the `sites.json` entry, keeping the block's column alignment:

```
go.mod, sites.go        package radar: the //go:embed of sites.json, NearestSite,
                        IsValidSite. At the root because go:embed cannot reach ../.
radarclient/            package radarclient: the Go client both parents import.
internal/httpretry/     the retry transport, ported from dras; per-status attempts.
.taskfiles/go.yml       the Go leg of the taskfile, included as `go:`.
```

2. **Commands** — replace the fenced command block with:

```bash
task ci       # everything: py:lint, py:test, then go:ci — run before merging
task test     # py:test (uv run pytest -v) then go:test (go test -race)
task lint     # py:lint (ruff, mypy) then go:lint (bin/custom-gcl run)
task fmt      # py:fmt then go:fmt
task sync     # uv sync, then go mod download
task build    # docker build --platform linux/amd64 -t radar:dev .
task smoke    # the application smoke test — see Testing below
task viewer   # animated map of N consecutive scans, served locally
```

and add this paragraph directly under the existing "Python is pinned …" paragraph:

```
Go targets `go 1.25`. The Go package list is explicit — `GO_PKGS` in
`.taskfiles/go.yml`, never `./...`, because `task smoke` puts `node_modules/`
under the repo root. Lint runs through `bin/custom-gcl`: golangci-lint built
with the go-tricorder plugin by `task go:gcl:build`, from `.custom-gcl.yml`.
The stock `golangci-lint` cannot load `.golangci.yml`. Never edit either file
to quiet a finding; fix the code.
```

3. **Testing** — in the "Merge gate" sentence, replace `` `task test` and `task lint` both clean, `mypy --strict` included. `` with `` `task ci` clean: both languages' lint and tests, `mypy --strict` and `0 issues.` from `bin/custom-gcl` included. ``

4. **Smoke test** — in the sentence beginning "It builds the image", replace "runs eight wire-level checks
and then renders real output onto a map" with "runs eight wire-level checks,
drives the Go client against the same container, and then renders real output
onto a map" (re-wrap the paragraph at the file's existing width). Then change "Ten checks" to "Eleven checks", insert a new item 9 and renumber the two after it:

```
9. **The Go client reads the same container**: a PNG, a GeoJSON
   FeatureCollection, byte-identical data under base64, a real `400
   unsupported` decoded into `ErrUnsupported`, and the local site guard
```

so the viewer check becomes 10 and the 500-pixel check becomes 11. In the paragraph that follows, "Check 10 is the one that matters" becomes "Check 11 is the one that matters", and "1–9 all pass" becomes "1–10 all pass" (in the file that phrase is split across a line break: `1–9` ends one line and `all pass` begins the next).

5. **Unit tests** — in the sentence that begins `` `service/tests/`, 28 modules. ``, change `28 modules` to `29 modules`: Task 10 added `test_metadata_contract.py`.

6. **Not yet built** — delete the clause `The Go client module (`github.com/jacaudi/radar/client`) that both parents import, ` so the sentence begins `OTLP metric push and traces …`.

Run: `grep -nE "radar/client[^a-z]|Ten checks|Check 10 is|28 modules" .claude/CLAUDE.md`
Expected: no matches.

- [ ] **Step 8: Final gate**

Run: `task ci`
Expected: exit 0 — `py:lint` clean, `371 passed`, then `go:ci`'s five checks, with `0 issues.` from the linter and `No vulnerabilities found.`

Run: `task test`
Expected: `371 passed` on the Python leg, `ok` on all three Go packages.

Run: `task lint`
Expected: exit 0 on both legs.

Run: `task fmt && git diff --stat -- '*.go'`
Expected: no output — every Go file is already formatted. The scope matters: `taskfile.yml` is tracked and **is** modified at this point (Step 5), so an unscoped `git diff --stat` correctly prints it and would not mean anything is wrong.

- [ ] **Step 9: Commit**

```bash
git add radarclient/client_integration_test.go taskfile.yml .taskfiles/go.yml .claude/CLAUDE.md
git commit -m "test(client): an integration leg on task smoke, against the real container"
```

---

## Self-review notes

**Amended 2026-09-30.** See "Amendment 2026-09-30" at the top: the lint gate is go-tricorder's baseline, the client directory is `radarclient/`, option constructors return concrete types, and every task's code was re-verified at `0 issues.` in a scratch module and then executed task by task by an independent reviewer.

**Spec coverage.** §2 layout → Tasks 1, 3-7; §2.1 embed → Task 1; §2.2's `.dockerignore` → Task 1 Step 13 (the module-zip size and the shared-tag policy stay follow-ups, as §11 says); §3 surface → Task 7; §3.1 validation → Task 7; §3.2 the 60s default → Task 7; §3.3 the three departures → Task 7 (`Scan.Data` as `[]byte`, `Transport` not `HTTPClient`, no `MediaType` field); §4 options → Task 5; §4.1 mechanism → Task 5; §4.2 no client-side ranges → Global Constraint 11; §4.3 `center` in / `view` out → Task 5 and Global Constraint 12; §5 errors → Tasks 3 and 7; §5.2 decode order → Task 7; §5.3 transport faults → Task 7; §5.4 the local guard → Task 7; §6.1 the port → Task 6; §6.2 the table → Tasks 6 and 8; §6.3 the stack → Task 7; §7 metadata → Task 4; §8 sites → Tasks 1 and 2; §9.1-§9.8 → Tasks 4-11 in order; §10 repository integration → Tasks 1 and 11.

**Not built here, and why.** The Go client's *consumers* — the DRAS and Stormglass adapters, and the `replace` / `go.work` wiring that lets them compile against this module — are §10 migration work in two other repositories, outside this branch. §11's follow-ups (module-zip size, the shared `vX.Y.Z` tag policy, Stormglass's `package radar` import-alias collision) are recorded there and unchanged by this plan.
