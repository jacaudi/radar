# Full-image scans on request (`require=`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add `require=sweep|volume` to `GET /v1/scan/{site}` so a caller is never served a partial Level II image, plus the `radarclient`, `radar frames`, `task viewer` and iPhone Shortcut changes that use it.

**Architecture:** A `scan.Require` type and predicate shared by the service and the CLI. `pipeline.Serve` keeps today's path for requests without `require`; with it, a three-rung ladder (newest → last full snapshot of the same volume → newest complete of the two newest listed volumes) serves the first entry whose `Spans360`/`Complete` meets the rule. Rung 3 is a History listing run like a discovery under its own single-flight key and memoised per site.

**Tech Stack:** Go (module `github.com/jacaudi/radar`), Huma v2, OpenTelemetry metrics with the Prometheus exporter, `golang.org/x/sync/singleflight`, Cobra, Cherri (Shortcut), go-task.

**Spec:** docs/designs/2026-12-03-scan-require-design.md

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

**Run contract:**
- Integration when done: (b) push the branch and open a PR on GitHub.
- PR: draft, no auto-merge; title `feat(scan): full-image scans on request (require=)`; body from the design's intent plus the handoff summary, keeping only the `security:` counts; no labels, no reviewers.
- Base branch: `main`.
- Remote and forge: `git@github.com:jacaudi/radar.git`, `gh`.
- Repository owned by the user: yes (`jacaudi/` on github.com).
- Direct push to the base branch: never.
- Branch: `feat/scan-require`; worktree `/home/agent/projects/github/radar/.worktrees/feat/scan-require`.
- Sanctioned test command: `task test` (go test with the race detector), plus `task lint` before each task's commit.
- Sanctioned environment: host toolchain (no `.devcontainer/`).
- New dependencies: allowed only with a present requirement, pinned, named in the report.
- Boundaries: 8 hours wall clock; dispatch cap `6 × tasks + 12`; 2 hours without a task completing.
- Worktree after (a) merge: remove it (default; not applicable under (b)).
- Watchdog: OpenChamber's 30-minute timer wait stands in for Claude Code's `loop` skill (owner's choice, 2026-12-03).
- Models: builders `claude-agent/sonnet`, task critics and re-reviews `claude-agent/opus`, final integration critic `claude-agent/fable`.

## Global Constraints

- Wire names, verbatim: query parameter `require`; values `sweep`, `volume`; 400 code `unsupported` with detail `require must be sweep or volume`; 404 code `no_recent_scan` with detail `no <source> scan for <site code> meets require=<value>` (e.g. `no l2 scan for ATX meets require=sweep`).
- Metric: instrument `radar_require_served` (exposed as `radar_require_served_total`), attributes `source`, `require`, `rung`; `rung` ∈ `newest`, `earlier_snapshot`, `history`.
- The History single-flight key is `"history|" + discKey.String()`, never the bare `discKey.String()`.
- Without `require`, behaviour is unchanged: same ref, same cache key, same payload, no `History` call (design G2).
- The two new pipeline maps (`fullSnap`, `steps`) are guarded by `p.mu` and hold one entry per `discKey`, overwritten, never one per snapshot.
- Rung keys use `discKey{source: ref.Source, site: ref.Site.Code, product: ref.RequestedProduct}`; `Serve` builds the same key from `srcName`, `site.Code` and the validated `product`.
- No new module dependencies.
- Every commit is signed (never `--no-gpg-sign`) and carries `Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>` (builders) or the dispatching model's name; Conventional Commits subject with a scope.
- Comments follow the repo's style: say why, cite the design section (`design §4.3` of the new design is `docs/designs/2026-12-03-scan-require-design.md`).
- Docs listed in design §8 are written by the Phase 4 documentation step, not by these tasks; only code comments and the OpenAPI `doc:` tag are in scope here.
- `task test` and `task lint` pass after every task.

## Review Focus

1. A rung-2 memory write racing a newer write (the poller renders a newer snapshot while an on-demand render of an older one finishes): the memory must hold the newer snapshot. Pinned in Task 3 (`TestFullSnapshotNeverMovesBackwards`, concurrent variant).
2. A discovery and a History listing in flight for the same site at once: each caller gets its own kind of result. Pinned in Task 4 (`TestHistoryFlightDoesNotShareDiscoveryKey`).
3. A Level III request with `require`: served at rung 1, zero `History` calls. Pinned in Task 5 (`TestRequireLevel3ServesNewest`).
4. `require` together with non-default PNG options or `min_dbz`: every rung renders under the request's own options and cache key, never the poller's defaults. Pinned in Task 5 (`TestRequireRungsUseRequestOptions`).
5. A History error (including its deadline) is returned as an error and not memoised, so the next request lists again. Pinned in Task 4 (`TestHistoryErrorIsNotMemoised`).

---

### Task 1: `scan.Require` and its predicate

**Files:**
- Create: `internal/scan/require.go`
- Test: `internal/scan/require_test.go`

**Interfaces:**
- Produces: `type Require string`; `const RequireSweep Require = "sweep"`, `RequireVolume Require = "volume"`; `func ParseRequire(s string) (Require, bool)`; `func (r Require) Passes(complete, spans360 bool) bool`.

- [ ] **Step 1: Write the failing tests**

```go
func TestParseRequire(t *testing.T) {
	for in, want := range map[string]struct {
		r  Require
		ok bool
	}{
		"sweep": {RequireSweep, true}, "volume": {RequireVolume, true},
		"": {"", false}, "Sweep": {"", false}, " sweep": {"", false}, "both": {"", false},
	} {
		if r, ok := ParseRequire(in); r != want.r || ok != want.ok {
			t.Errorf("ParseRequire(%q) = %q, %v; want %q, %v", in, r, ok, want.r, want.ok)
		}
	}
}

func TestRequirePasses(t *testing.T) {
	cases := []struct {
		r                  Require
		complete, spans360 bool
		want               bool
	}{
		{"", false, false, true}, {"", true, true, true},
		{RequireVolume, true, false, true}, {RequireVolume, false, true, false},
		{RequireSweep, false, true, true}, {RequireSweep, true, false, false},
		{Require("bogus"), true, true, false}, // fail closed
	}
	for _, c := range cases {
		if got := c.r.Passes(c.complete, c.spans360); got != c.want {
			t.Errorf("%q.Passes(%v, %v) = %v, want %v", c.r, c.complete, c.spans360, got, c.want)
		}
	}
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/scan/ -run 'TestParseRequire|TestRequirePasses'`
Expected: FAIL to compile, `undefined: Require` / `undefined: ParseRequire` (this compile failure is the RED state; add no stub).

- [ ] **Step 3: Implement in `internal/scan/require.go`**

The type, the two constants, `ParseRequire` (exact, case-sensitive match on `sweep` and `volume` only) and `Passes` (`""` → true; `volume` → `complete`; `sweep` → `spans360`; anything else → false). Doc comment: the wire contract of the `require` query parameter (design §4.1), shared by the pipeline and `radar frames`.

- [ ] **Step 4: Run to verify they pass**

Run: `go test ./internal/scan/ && task lint`
Expected: `ok  github.com/jacaudi/radar/internal/scan`; lint reports no issues.

- [ ] **Step 5: Commit**

```bash
git add internal/scan/require.go internal/scan/require_test.go
git commit -m "feat(scan): add the Require rule for full-image requests" -m "Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>"
```

---

### Task 2: `radar_require_served` counter

Kind: rewrite

**Files:**
- Modify: `internal/metrics/metrics.go`
- Modify: `internal/metrics/metrics_test.go`

**Interfaces:**
- Produces: `func (i *Instruments) RequireServed(source, require, rung string)`.

- [ ] **Step 1: Write the failing test changes**

In `metrics_test.go`: append `"radar_require_served_total"` to `designAdditions`; in `TestNewMetricsPresent`, add `inst.RequireServed("l2", "sweep", "newest")` beside the other recordings, and add the line `radar_require_served_total{require="sweep",rung="newest",source="l2"` to its expected-lines list (the exporter sorts labels alphabetically; if the existing list asserts prefixes, assert this prefix the same way).

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/metrics/ -run TestNewMetricsPresent`
Expected: FAIL to compile, `inst.RequireServed undefined`.

- [ ] **Step 3: Implement**

`Instruments` gains `requireServed metric.Int64Counter`, built in `New` with `b.counter("radar_require_served", "Scan requests with require served, by source, require and the rung that served them")`. `RequireServed` adds 1 with attributes `source`, `require`, `rung`, in that order, like `Request`.

- [ ] **Step 4: Run to verify it passes**

Run: `go test ./internal/metrics/ && task lint`
Expected: `ok  github.com/jacaudi/radar/internal/metrics` (includes `TestExpositionNamesMatchPython`, which must still pass because the name is in `designAdditions`).

- [ ] **Step 5: Commit**

```bash
git add internal/metrics/metrics.go internal/metrics/metrics_test.go
git commit -m "feat(metrics): count require requests by the rung that served them" -m "Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>"
```

---

### Task 3: `Fetcher.History`, `Response.Spans360`, and the rung-2 memory

Kind: rewrite

**Files:**
- Modify: `internal/pipeline/interfaces.go`
- Modify: `internal/pipeline/pipeline.go`
- Modify: `internal/pipeline/pipeline_test.go` (the fake)
- Modify: `internal/server/helpers_test.go` (the fake)
- Create: `internal/pipeline/require.go`
- Test: `internal/pipeline/require_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces:
  - `Fetcher` gains `History(ctx context.Context, site sites.Site, product string, n int) ([]scan.Ref, error)` (both real sources already satisfy it).
  - `Response` gains `Spans360 bool`, set from the entry on both the hit path (`hitResponse`) and the render path (`flightWork`'s returned `Response`).
  - `Pipeline` gains `fullSnap map[discKey]scan.Ref` (guarded by `p.mu`, made in `New`); `func refKey(ref scan.Ref) discKey`; `func (p *Pipeline) recordFull(ref scan.Ref)`; `func (p *Pipeline) lastFull(k discKey) (scan.Ref, bool)` in `require.go`.
  - Test fakes (pipeline package): `fakeFetcher` gains `history []scan.Ref`, `historyErr error`, `historyCalls atomic.Int32`, `onHistory func()`, and `raysFor func(scan.Ref) int`; `parts` gains `l3 *fakeFetcher`; helper `func fullRays() int { return 360 }`.

- [ ] **Step 1: Extend the fakes (test code, no behaviour change yet)**

Pipeline fake:
- `History(ctx, site, product, n)` increments `historyCalls`, runs `onHistory` if set (outside the lock), returns `historyErr` if set, else the last `n` of `history` cloned (oldest first), with `Site` set to `site`.
- `Decode` takes `Complete` and `ScanTime` from the ref (`ref.Complete`, `ref.ScanTime`) instead of the constants, and the ray count from `raysFor(ref)` when `raysFor` is set, else `rays`. Refs from `Latest` already carry `ScanTime: when`, so only `Complete` can differ for existing tests; `TestGrowingLevel2VolumeIsNotServedFromCache` serves an incomplete ref and asserts only cache behaviour, so it is unaffected.
- `newPartsQ` stores the l3 fake in `parts.l3`.

Server fake (`internal/server/helpers_test.go`): `History` returns `nil, nil` when `none`, else a one-element slice holding the same ref `Latest` returns.

- [ ] **Step 2: Write the failing tests in `internal/pipeline/require_test.go`**

```go
func TestResponseCarriesSpans360(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.rays = fullRays() })
	miss := mustServe(t, pt.p, req())
	hit := mustServe(t, pt.p, req())
	if !miss.Spans360 || !hit.Spans360 || !hit.CacheHit {
		t.Fatalf("miss.Spans360=%v hit.Spans360=%v hit.CacheHit=%v", miss.Spans360, hit.Spans360, hit.CacheHit)
	}
	pt2 := newParts(t) // default rays: 1, not a full sweep
	if r := mustServe(t, pt2.p, req()); r.Spans360 {
		t.Fatal("a one-ray sweep reported Spans360")
	}
}

func TestRenderRecordsFullSnapshotOnly(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req()) // one ray: partial
	if _, ok := pt.p.lastFull(discKey{"l2", "ATX", testProduct}); ok {
		t.Fatal("a partial render was recorded")
	}
	pt.l2.set(func(f *fakeFetcher) { f.rays, f.locator = fullRays(), []string{"k", "k2"} })
	mustServe(t, pt.p, req())
	got, ok := pt.p.lastFull(discKey{"l2", "ATX", testProduct})
	if !ok || got.Identity != "vol-1" || len(got.Locator) != 2 {
		t.Fatalf("lastFull = %+v, %v", got, ok)
	}
}

func TestFullSnapshotNeverMovesBackwards(t *testing.T) {
	pt := newParts(t)
	site := sites.MustLookup("ATX") // or the repo's existing test helper for a site
	k := discKey{"l2", site.Code, testProduct}
	newer := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v2", ScanTime: when.Add(5 * time.Minute), Locator: []string{"a", "b"}}
	older := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v1", ScanTime: when, Locator: []string{"a", "b", "c"}}
	shorter := newer
	shorter.Locator = []string{"a"}
	longer := newer
	longer.Locator = []string{"a", "b", "c"}
	pt.p.recordFull(newer)
	pt.p.recordFull(older)   // older volume: ignored
	pt.p.recordFull(shorter) // same volume, shorter locator: ignored
	if got, _ := pt.p.lastFull(k); got.Identity != "v2" || len(got.Locator) != 2 {
		t.Fatalf("moved backwards: %+v", got)
	}
	pt.p.recordFull(longer)
	if got, _ := pt.p.lastFull(k); len(got.Locator) != 3 {
		t.Fatalf("did not advance: %+v", got)
	}
	// Concurrent variant: 50 goroutines record older and newer refs in random
	// order; the survivor is always `longer`.
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			if i%2 == 0 {
				pt.p.recordFull(older)
			} else {
				pt.p.recordFull(longer)
			}
		})
	}
	wg.Wait()
	if got, _ := pt.p.lastFull(k); got.Identity != "v2" || len(got.Locator) != 3 {
		t.Fatalf("after concurrent writes: %+v", got)
	}
}
```

If `sites.MustLookup` does not exist, build the site the way existing pipeline tests do (search `sites.Site{` and `sites.Lookup(` in `internal/pipeline/*_test.go`) and use the code `ATX`, which `req()` serves.

- [ ] **Step 3: Run to verify they fail**

Run: `go test ./internal/pipeline/ -run 'TestResponseCarriesSpans360|TestRenderRecordsFullSnapshotOnly|TestFullSnapshotNeverMovesBackwards'`
Expected: FAIL to compile (`Spans360` not a field of `Response`, `undefined: recordFull`, `lastFull`).

- [ ] **Step 4: Implement**

- `interfaces.go`: add `History` to `Fetcher` with a doc line ("the n newest scans of site, oldest first; the require ladder's rung 3, design §4.4").
- `pipeline.go`: `Response.Spans360`; set it in `hitResponse` (from `e.Spans360`) and in `flightWork`'s render return (from `e.Spans360`); `fullSnap` field under the `mu` comment ("guards disc, pollMemo, pub, fullSnap and steps"), made in `New`; in `renderWork`, after `p.cache.Set(key, e)`, call `p.recordFull(ref)` when `e.Spans360`.
- `require.go`: `refKey(ref)` returns `discKey{source: ref.Source, site: ref.Site.Code, product: ref.RequestedProduct}`. `recordFull` overwrites under `p.mu` only when there is no entry, or `ref.ScanTime.After(cur.ScanTime)`, or `ref.Identity == cur.Identity && len(ref.Locator) > len(cur.Locator)`. `lastFull` reads under `p.mu`.

- [ ] **Step 5: Run to verify they pass**

Run: `task test && task lint`
Expected: every package `ok`, including the existing `internal/pipeline` and `internal/server` suites; lint clean.

- [ ] **Step 6: Commit**

```bash
git add internal/pipeline internal/server/helpers_test.go
git commit -m "feat(pipeline): remember each site's last full snapshot and expose Spans360" -m "Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>"
```

---

### Task 4: Rung 3 — the History step-back, its flight and its memo

Kind: rewrite

**Files:**
- Modify: `internal/pipeline/pipeline.go` (one field and its `make` in `New`)
- Modify: `internal/pipeline/require.go`
- Test: `internal/pipeline/require_test.go`

**Interfaces:**
- Consumes: Task 3's `Fetcher.History`, `refKey`, the fake's `history`/`historyErr`/`historyCalls`/`onHistory`.
- Produces:
  - `const historyFlightPrefix = "history|"`.
  - `type stepBack struct { rejected string; ref *scan.Ref; at time.Time; ttl time.Duration }` and `Pipeline.steps map[discKey]stepBack` (guarded by `p.mu`).
  - `func (p *Pipeline) stepBackRef(ctx context.Context, source string, src Source, site sites.Site, product string, rejected scan.Ref) (*scan.Ref, error)`: the newest `Complete` ref of the two newest listed volumes that is not `rejected`'s snapshot, or `nil, nil` when there is none.
  - `func sameSnapshot(a, b scan.Ref) bool` (`Identity` equal and `len(Locator)` equal).

- [ ] **Step 1: Write the failing tests**

All use `newParts(t)` (so `DISCOVERY_TTL` is 0 unless a test sets it with a config mod), the site and `discKey` of `req()`, and a helper `vol(id string, n int, complete bool, at time.Time) scan.Ref` that builds an l2 ref with `n` locator entries.

- `TestStepBackPicksNewestComplete`: history `[vol("v1",3,true,t0), vol("v2",1,false,t1)]`, rejected `vol("v2",1,false,t1)` → returns `v1`; one `History` call with `n == 2`.
- `TestStepBackServesRejectedVolumeOnceComplete`: history `[vol("v1",3,true,t0), vol("v2",4,true,t1)]`, rejected `vol("v2",2,false,t1)` → returns `v2` with 4 locator entries (design §4.4, builder check Q1).
- `TestStepBackExcludesRejectedSnapshot`: history `[vol("v1",3,true,t0), vol("v2",4,true,t1)]`, rejected `vol("v2",4,true,t1)` → returns `v1`. With history `[vol("v2",4,true,t1)]` only → `nil, nil`.
- `TestStepBackNone`: history `[vol("v1",3,false,t0), vol("v2",1,false,t1)]` → `nil, nil`.
- `TestStepBackMemoReusedForSameVolume` (design test 14): with `DISCOVERY_TTL=0`, rejected `vol("v2",1,false,t1)` then `vol("v2",2,false,t1)` → both return `v1`; `historyCalls == 1`.
- `TestStepBackMemoNotReusedForOtherVolume` (design test 8): after a chosen `v1` for rejected `v2`, a call with rejected `vol("v3",1,false,t2)` lists again (`historyCalls == 2`) and never returns `v1` when history is `[vol("v2",5,true,t1), vol("v3",1,false,t2)]` (returns `v2`).
- `TestStepBackNoneExpires` (design test 15): config mod `DiscoveryTTL = 30*time.Second`; history all incomplete → `nil`; a second call with the same rejected identity within 30 s makes no new `History` call; after `pt.clock` advances 31 s it lists again; a call with a different rejected identity lists again immediately. With `DISCOVERY_TTL=0` a "none" is never reused.
- `TestStepBackStaleUsesStaleTTL`: config mod `DiscoveryTTL = 30*time.Second`; history all incomplete with the newest ref's `Fallback = scan.FallbackStale`; "none" is reused at +5 min and not at +11 min.
- `TestHistoryErrorIsNotMemoised` (Review Focus 5): `historyErr` set → error returned (a `*scan.Error` after `envelope`); clear `historyErr`, set history → the next call lists again and returns the ref.
- `TestStepBackSingleFlight` (design test 11): `onHistory` blocks on a channel; 10 goroutines call `stepBackRef` with the same rejected ref; release; all get `v1`; `historyCalls == 1`.
- `TestHistoryFlightDoesNotShareDiscoveryKey` (design test 13, Review Focus 2): `onHistory` blocks; start `stepBackRef` in a goroutine; while it is blocked, call `pt.p.discover(...)` for the same site and product; it returns the `Latest` ref (identity `vol-1`, `latest` counter incremented), not the history result; release; `stepBackRef` returns its own history ref.
- `TestStepBackCountsDiscoveryMetrics`: after one step-back, scraping `pt.metrics` shows `radar_discovery_duration_seconds_count{source="l2"}` incremented by one; with the newest listed ref's `Fallback = scan.FallbackRotation`, the fallback hook (`pt.hooked.all()`) records `{"l2", "ATX", "rotation"}`.
- `TestStepBackMapsStayBounded` (design test 9): 100 calls with rejected snapshots `vol("v2", i, false, t1)` for i in 1..100 and 100 renders of growing full snapshots leave `len(p.steps) == 1` and `len(p.fullSnap) == 1` (read under `p.mu`).

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/pipeline/ -run 'TestStepBack|TestHistory'`
Expected: FAIL to compile (`undefined: stepBackRef`, `steps`).

- [ ] **Step 3: Implement `stepBackRef` in `require.go`**

Order of operations, all decided here:
1. `k := discKey{source, site.Code, product}`. Under `p.mu`, read `p.steps[k]`; if `e.rejected == rejected.Identity` and (`e.ref != nil`, or `p.now().Sub(e.at) < e.ttl`), use `e.ref`.
2. Otherwise `p.group.DoChan(historyFlightPrefix+k.String(), …)` with the same shape as `discover` (`discovery.go:44-81`): inside, re-check the memo; `guard`; a context from `p.root` with `discoveryTimeout`; take a `p.discSlots` token or fail with the same deadline error; call `src.Fetcher.History(fctx, site, product, 2)`; record `p.m.DiscoveryDuration(source, elapsed)`; if the newest listed ref has a non-empty `Fallback`, call `p.m.DiscoveryFallback` and `p.hook` exactly as `latest` does (`discovery.go:86-99`). On error, return it (not memoised). Pick the newest ref (iterate from the end) that is `Complete` and not `sameSnapshot` with the flight's `rejected`. Store `stepBack{rejected: rejected.Identity, ref: picked (copy) or nil, at: p.now(), ttl: p.cfg.DiscoveryTTL}`, with `ttl = staleTTL` when the newest listed ref's `Fallback == scan.FallbackStale`.
3. The caller waits on the channel or its own `ctx` exactly as `discover` does, returning `envelope`-wrapped errors.
4. After the flight returns, the caller re-applies its own exclusion: if the result is `sameSnapshot` with its own `rejected`, it returns `nil, nil` (a joiner may have rejected a different snapshot of the same volume).

`Pipeline.steps` is declared in `pipeline.go` beside `fullSnap` and made in `New`.

- [ ] **Step 4: Run to verify they pass**

Run: `task test && task lint`
Expected: every package `ok`; lint clean.

- [ ] **Step 5: Commit**

```bash
git add internal/pipeline
git commit -m "feat(pipeline): step back to the previous complete volume under its own flight" -m "Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>"
```

---

### Task 5: The ladder in `Serve`

Kind: rewrite

**Files:**
- Modify: `internal/pipeline/pipeline.go`
- Modify: `internal/pipeline/require.go`
- Test: `internal/pipeline/require_test.go`

**Interfaces:**
- Consumes: Task 1 `scan.Require`/`Passes`; Task 2 `RequireServed`; Task 3 `Response.Spans360`, `lastFull`, `refKey`; Task 4 `stepBackRef`, `sameSnapshot`.
- Produces:
  - `Request` gains `Require scan.Require` (zero value: unset).
  - `func (p *Pipeline) serveRef(ctx context.Context, src Source, rend Renderer, ref scan.Ref, opts scan.RenderOptions, floor float64, format string) (Response, error)`: today's cache lookup + `renderMiss`, extracted from `Serve` unchanged, used by the no-require path and every rung.
  - `func (p *Pipeline) serveRequire(ctx context.Context, r Request, srcName string, src Source, rend Renderer, site sites.Site, product string, ref scan.Ref, opts scan.RenderOptions, floor float64, format string) (Response, error)`.
  - `func isDecodeFailed(err error) bool`.

- [ ] **Step 1: Write the failing tests**

Helpers: `reqWith(rq scan.Require, mods ...func(*Request)) Request` built on `req()`; `servedRung(t, pt, rung string) float64` scraping `radar_require_served_total{require=…,rung=…,source="l2"}` from `pt.metrics`.

- `TestNoRequireIsUnchanged` (design test 1, G2): with `rays: 1` (partial) and history set, `mustServe(req())` returns the `Latest` ref's payload; `historyCalls == 0`; the cache holds an entry at `cacheKey(<Latest ref>, "png", <resolved default opts>, cfg.GeoJSONMinDBZ)`; no `radar_require_served_total` series exists.
- `TestRequireVolumeSkipsIncompleteNewest` (design test 2): `complete: false` on `Latest`; history `[complete v1, incomplete vol-1]`; `require=volume` → served v1 (`Metadata.Complete` true); `download` was never called for `vol-1` (check `lastDownloaded().Identity == "v1"` and `download == 1`); counter `rung="history"` = 1.
- `TestRequireVolumeServesRejectedOnceComplete` (design test 3): history shows `vol-1` complete with a longer locator → that ref is served.
- `TestRequireSweepNewestFull` (design test 4): `rays: fullRays()` → served at rung 1; `historyCalls == 0`; `rung="newest"` = 1.
- `TestRequireSweepEarlierSnapshot` (design test 5): serve `req()` once with `rays: fullRays()` and locator `["k"]` (records the full snapshot); then set locator `["k","k2"]` and `raysFor` returning 1 for 2-entry locators and 360 otherwise; `require=sweep` → served the 1-entry snapshot (cache hit); `historyCalls == 0`; `rung="earlier_snapshot"` = 1.
- `TestRequireSweepFallsToHistory` (design test 6): newest partial, nothing remembered; history `[complete v1 (full), vol-1 partial]` → served v1; `rung="history"`.
- `TestRequireSweepNeverServesPartial` (design test 7, anti-goal 1): every ref partial (rays 1), history `[complete v1, vol-1]` → error `*scan.Error` with `Code == scan.NoRecentScan` and `Detail == "no l2 scan for ATX meets require=sweep"`; no counter increment.
- `TestRequireDecodeFailure` (design test 10): with a fake hook making `Decode` return `&scan.Error{Code: scan.DecodeFailed}` for the incomplete newest ref only (add `decodeErrFor func(scan.Ref) error` to the fake) → the ladder serves v1 from history; with the newest ref complete and failing decode → the `decode_failed` error is returned; a `queue_full`/`internal` error on rung 1 is returned unchanged.
- `TestRequireLevel3ServesNewest` (Review Focus 3): `Source: "l3"`, `require=sweep` and `require=volume`, l3 fake `rays: fullRays()` → served at rung 1, `pt.l3.historyCalls == 0`.
- `TestRequireRungsUseRequestOptions` (Review Focus 4): `require=sweep`, `Width 1200` and a `MinDBZ` on geojson; the rung-2 and rung-3 renders reach the renderer with the request's width/floor (assert on the fake renderer's recorded options, as existing option tests do), and cache keys include them.
- `TestRequireUsesPublishedRef`: after `pt.p.Record(...)` publishes a full ref, `require=sweep` with default options is served from the published ref (no `Latest` call), at rung 1.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/pipeline/ -run 'TestNoRequire|TestRequire'`
Expected: FAIL to compile (`Request` has no field `Require`).

- [ ] **Step 3: Implement**

- `Serve`: unchanged up to and including the ref resolution and `floor`. Then: if `r.Require == ""`, `return p.serveRef(...)` (identical behaviour to today's last four lines). Else `return p.serveRequire(...)`.
- `serveRequire`, all decided here (design §4.2–4.4):
  1. `k := discKey{srcName, site.Code, product}`.
  2. Rung 1: skipped when `r.Require == scan.RequireVolume && !ref.Complete`. Otherwise `serveRef(ref)`: on error, continue to rung 2 if `isDecodeFailed(err) && !ref.Complete`, else return the error; on success, if `r.Require.Passes(resp.Metadata.Complete, resp.Spans360)` count `newest` and return.
  3. Rung 2 (`sweep` only): `lf, ok := p.lastFull(k)`; applies when `ok && lf.Identity == ref.Identity && !sameSnapshot(lf, ref)`. Same error and pass rules as rung 1, using `lf.Complete`; count `earlier_snapshot`.
  4. Rung 3: `cand, err := p.stepBackRef(ctx, srcName, src, site, product, ref)`; error → return it; `nil` → 404. `serveRef(*cand)`: decode failure on an incomplete `cand` → 404; other error → return; passes → count `history` and return; fails → 404.
  5. The 404 is `&scan.Error{Code: scan.NoRecentScan, Detail: fmt.Sprintf("no %s scan for %s meets require=%s", srcName, site.Code, r.Require)}`.
  6. Counting is `p.m.RequireServed(srcName, string(r.Require), rung)`, once, only on success.
- `isDecodeFailed`: `errors.AsType[*scan.Error](err)` with `Code == scan.DecodeFailed` (the same helper style as `envelope`).

- [ ] **Step 4: Run to verify they pass**

Run: `task test && task lint`
Expected: every package `ok`; lint clean.

- [ ] **Step 5: Commit**

```bash
git add internal/pipeline
git commit -m "feat(pipeline): serve require=sweep|volume through a three-rung ladder" -m "Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>"
```

---

### Task 6: The `require` query parameter

Kind: rewrite

**Files:**
- Modify: `internal/server/scan.go`
- Test: `internal/server/server_test.go` (or the file holding the scan handler's parameter tests; find it with `grep -ln 'min_dbz' internal/server/*_test.go`)

**Interfaces:**
- Consumes: Task 1 `scan.ParseRequire`; Task 5 `pipeline.Request.Require`.
- Produces: `scanInput.Require string` (`query:"require"`); `func (in *scanInput) require() (scan.Require, error)`.

- [ ] **Step 1: Write the failing tests**

Using the package's existing request helper for `GET /v1/scan/{site}`:
- `TestRequireEmptyIs400`: `/v1/scan/ATX?require=` → 400, body `{"error":"unsupported","detail":"require must be sweep or volume"}`.
- `TestRequireUnknownIs400`: `?require=bogus` and `?require=Sweep` → the same 400.
- `TestRequireVolumePassesThrough`: `?require=volume` on l2 → 200 and `X-Radar-Metadata` has `"complete":true` (the server fake's ref is complete; `sweep` would 404 because the fake decodes one ray).
- `TestRequireInOpenAPI`: the generated OpenAPI document (the package already serves or builds it; search `openapi` in the server tests) lists a query parameter named `require` whose description contains `sweep` and `volume`.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/server/ -run TestRequire`
Expected: FAIL: the empty and unknown values return 200 (the parameter is ignored), and the OpenAPI document has no `require`.

- [ ] **Step 3: Implement**

- `scanInput` gains `Require string \`query:"require" maxLength:"16" doc:"Serve only a full image: sweep (the newest image whose sweep spans 360°) or volume (the newest complete volume). Any other value, the empty value included, returns 400."\``. No `enum` and no `default` tag (design §4.1: Huma treats an empty value as unsent).
- `require()`: `!in.present["require"]` → `"", nil`; else `scan.ParseRequire(in.raw["require"])`; not ok → `newAPIError(scan.Unsupported, "require must be sweep or volume")`.
- In `scan`, call it right after the format check and before the timeout context; pass the result as `Require` in `pipeline.Request`.

- [ ] **Step 4: Run to verify they pass**

Run: `task test && task lint`
Expected: every package `ok`; lint clean.

- [ ] **Step 5: Commit**

```bash
git add internal/server
git commit -m "feat(server): accept require=sweep|volume on /v1/scan" -m "Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>"
```

---

### Task 7: `radarclient.WithRequire`

Kind: rewrite

**Files:**
- Modify: `radarclient/options.go`
- Test: the existing options test file (find it with `grep -ln 'WithMinDBZ' radarclient/*_test.go`)

**Interfaces:**
- Produces: `type Require string`; `const RequireSweep Require = "sweep"`, `RequireVolume Require = "volume"` (beside `type Source`, `options.go:11`); `func WithRequire(r Require) SharedOption`.

- [ ] **Step 1: Write the failing tests**

Following the existing option tests' style (they assert the encoded query):
- `WithRequire(RequireSweep)` on `PNG` → query contains `require=sweep`; on `GeoJSON` → `require=sweep`.
- `WithRequire(RequireVolume)` → `require=volume`.
- `WithRequire("")` → the query has no `require` key.
- No `WithRequire` → no `require` key.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./radarclient/ -run Require`
Expected: FAIL to compile, `undefined: WithRequire`.

- [ ] **Step 3: Implement**

`WithRequire` sets `require` unless `r == ""` (the same no-op rule as `WithProduct`). Doc comment: a service older than this release ignores the parameter and may serve a partial sweep (design §4.8); the client does not validate the value, the service answers 400 for anything else, matching `ErrUnsupported`.

- [ ] **Step 4: Run to verify they pass**

Run: `task test && task lint`
Expected: every package `ok`; lint clean.

- [ ] **Step 5: Commit**

```bash
git add radarclient
git commit -m "feat(radarclient): add WithRequire" -m "Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>"
```

---

### Task 8: `radar frames --require`, `task viewer`, and the Shortcut

Kind: rewrite

**Files:**
- Modify: `cmd/radar/frames.go`
- Modify: `cmd/radar/frames_test.go`
- Modify: `taskfile.yml` (the `viewer` task)
- Modify: `tools/shortcut/radar-image-on-demand.cherri`

**Interfaces:**
- Consumes: Task 1 `scan.ParseRequire`, `Require.Passes`.
- Produces: `framesOptions.require string`; `inProcess(ctx context.Context, p localParams, site sites.Site, n int, req scan.Require, out string, w io.Writer) error`; `renderRef(ctx context.Context, ref scan.Ref) (payload []byte, bbox []float64, spans360 bool, err error)`.

- [ ] **Step 1: Write the failing tests**

Extend the frames test fake: `fakeFetcher` becomes a struct with `full map[string]bool` (identities whose decode yields 360 rays, azimuths `0..359`; others keep the one-ray sweep) and `decodeErr map[string]error`. Existing tests construct it as `fakeFetcher{}` and keep their behaviour.

- `TestFramesInProcessRequireSweep`: refs `[A(t0, complete, full), B(t1, complete, full), C(t2, incomplete, partial)]`, `n = 2`, `scan.RequireSweep` → manifest frames `A, B` as `f00, f01`, times `t0, t1`; the fake `History` was asked for `n+1 = 3` (record `n` in `fakeHistory`).
- `TestFramesInProcessRequireKeepsNewestN`: refs `[A, B, C]` all full and complete, `n = 2`, sweep → frames `B, C` (the oldest is trimmed).
- `TestFramesInProcessRequireVolume`: refs `[A(complete, partial), B(incomplete, full)]`, `n = 1`, volume → frame `A`.
- `TestFramesInProcessRequireDropsDecodeFailure`: C incomplete with `decodeErr` `&scan.Error{Code: scan.DecodeFailed}` → dropped, no error; the same error on a complete ref → `inProcess` returns an error.
- `TestFramesInProcessNoRequireUnchanged`: the existing `TestFramesInProcess` passes with `req == ""` and asks `History` for exactly `n`.
- `TestFramesRequireFlagErrors`: `--require bogus` → usage error mentioning `--require must be sweep or volume`; `--require sweep --from http://x` → usage error `--require cannot be used with --from` (use the command-level test style already in `frames_test.go` or `main_test.go`).

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./cmd/radar/ -run 'TestFrames'`
Expected: FAIL to compile (`inProcess` has no `req` parameter).

- [ ] **Step 3: Implement**

- Flag: `f.StringVar(&o.require, "require", "", "keep only frames that meet this rule: sweep or volume (in process only)")`.
- `runFrames`: when `o.require != ""`, return `usageError("--require cannot be used with --from")` if `o.from != ""`, and `usageError(fmt.Sprintf("--require must be sweep or volume, got %q", o.require))` if `ParseRequire` fails; both checks before any work.
- `inProcess`: ask `History` for `n` when `req == ""`, else `n+1`. Render every ref, oldest first, into memory; drop a ref when `!req.Passes(ref.Complete, spans360)`, or when `req != ""` and its render failed with a `decode_failed` `*scan.Error` on an incomplete ref (log `  skip  <HH:MM:SSZ>  <reason>`); any other error aborts with today's `frame %d: %w` wrapping. Keep the newest `n` survivors, then write them as `f00.geojson…` in time order and build the manifest from them. With `req == ""` the output is byte-identical to today's.
- `renderRef` returns `d.Spans360()` (after `ClipToRange`, which leaves azimuths alone).
- `taskfile.yml` `viewer` task: append `--require sweep` to the `go run ./cmd/radar frames` command.
- Shortcut line 34: the URL becomes `https://radar.example.com/v1/scan/{@site}?source={@source}&require=sweep`.

- [ ] **Step 4: Run to verify they pass**

Run: `task test && task lint && task --dry viewer | grep -c -- '--require sweep'`
Expected: every package `ok`; lint clean; `1`.

- [ ] **Step 5: Commit**

```bash
git add cmd/radar taskfile.yml tools/shortcut/radar-image-on-demand.cherri
git commit -m "feat(frames): keep only full frames with --require; viewer and Shortcut ask for sweep" -m "Co-Authored-By: Claude Sonnet 5 <noreply@anthropic.com>"
```
