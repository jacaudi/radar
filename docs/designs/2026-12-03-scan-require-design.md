# Full-image scans on request (`require=`)

**Date:** 2026-12-03 · **Status:** approved by the owner 2026-12-03 (revision 3, after design gate pass 2) · **Release:** `feat` (minor)

## 1. Intent

A Level II scan is served while the radar is still recording it. Whenever the
selected sweep (the last surveillance cut at the lowest elevation,
`internal/nexrad/archive2/select.go:125-143`) has only begun, `/v1/scan`
returns a pie slice. That happens at the start of every volume, and again
mid-volume on VCPs that repeat the lowest cut (SAILS/MRLE): on the KATX VCP 35
fixture the selected sweep is partial for records 2–6 (sweep 0) and again for
records 38–42 (sweep 6, which starts 4 min 48 s into the volume), roughly 28% of the volume
(design gate pass 1, measured by decoding every record prefix). Stepping
back a whole volume during the second window would show data about 3.7
minutes older than the full sweep the display just showed. The owner can
read a pie slice; people who see the image on a shared display or through the
iPhone Shortcut read it as broken. The owner wants full images there, chosen
per request.

## 2. Goals, non-goals, anti-goals

**Goals**

- G1. A caller can ask `/v1/scan` for a full image under exactly one of two
  rules:
  - `require=sweep`: the newest image whose selected sweep spans 360°;
  - `require=volume`: the newest scan whose volume is complete.
- G2. Without `require`, the service behaves exactly as today: same scan, same
  bytes, same cache keys, no extra discovery or listing, same metrics.
- G3. `radarclient` exposes the option.
- G4. The viewer (`radar frames` in process, `task viewer`) and the iPhone
  Shortcut ask for `sweep`.

**Non-goals**

- A server-wide default (`SCAN_REQUIRE`). Additive later if wanted (§5, C).
- Changing the prewarm poller: it keeps rendering the newest snapshot.
- New metadata fields. `complete` and `scan_time` already describe the served
  scan.
- `require` on `radar frames --from`: that path requests `source=l3`
  (`cmd/radar/frames.go:178`), where `require` does nothing.

**Anti-goals**

- A `require` request is never served an image that fails its rule. An error
  is better than a silent partial.
- A `require` request is never served anything older than the previous volume
  as the service sees it. (The service's view of "newest" can itself trail S3
  by `DISCOVERY_TTL`, or 10 minutes in the stale-fallback state; that is
  today's behaviour and unchanged.)
- A request without `require` does no extra work beyond one bounded map
  write per render (rung 2 memory, §4.3). (`require` renders share the render
  queue with everyone; that is accepted.)

## 3. Today (what the change touches)

- `GET /v1/scan/{site}` → `service.scan` (`internal/server/scan.go:210`) →
  `pipeline.Serve` (`internal/pipeline/pipeline.go:122`): the ref comes from
  `publishedRef` (the poller's newest render, default options only) or
  `discover` (`Fetcher.Latest`; single-flight, a concurrency slot, the root
  context and a 30 s deadline; cached per `discKey` for `DISCOVERY_TTL`;
  `internal/pipeline/discovery.go:44-88`).
- The cache key holds the ref identity and its locator length (`cacheKey`,
  `pipeline.go:390`), so each growing snapshot of a volume is its own payload.
- Every `cache.Entry` carries `Spans360` of the sweep it was rendered from
  (`pipeline.go:266`); `scan.DecodedScan.Spans360()` ports Py-ART's
  `_check_for_360`.
- `scan.Ref.Complete` is true when the volume's end object (`-E`) is listed
  (`level2/discover.go:379`). Level III refs are always complete
  (`level3/source.go:109`).
- Both sources implement `History(ctx, site, product, n)`, oldest first; the
  pipeline's `Fetcher` interface (`interfaces.go:23`) does not declare it.
- `discKey` maps are bounded by the sites and products that exist
  (`discovery.go:24-27`); entries are overwritten, never added per scan.

## 4. Behaviour

### 4.1 The option

`require` is an optional query parameter on `GET /v1/scan/{site}`, valid with
both formats and both sources, values `sweep | volume`. It is not a Huma enum
tag (Huma treats an empty value as unsent). The handler checks it the way
`optional` checks its keys (`scan.go:138`): **when `in.present["require"]`
is true, the raw value must be `sweep` or `volume`; anything else, the empty
value included, returns 400 `unsupported`** with the detail `require must be
sweep or volume`, matching the repo's fail-loud rule. Absent means unset. One parameter holding one value makes the two
rules exclusive by construction.

The names live in `internal/scan/require.go`: `type Require string`,
`RequireSweep`, `RequireVolume`, `ParseRequire(s string) (Require, bool)` (a
case-sensitive exact match, used by the handler and by `radar frames`), and one
predicate used by the pipeline and by `radar frames`:

```go
// Passes reports whether a rendered scan meets r. The zero Require passes everything.
func (r Require) Passes(complete, spans360 bool) bool
```

`volume` → `complete`; `sweep` → `spans360`; zero value → true; any other
value → false (fail closed).

### 4.2 Resolution: a ladder of at most three rungs

`Serve` gets its ref (published or discovered) exactly as today, then:

| Rung | Candidate | Used when |
|---|---|---|
| 1 `newest` | the newest ref | always tried first |
| 2 `earlier_snapshot` (`sweep` only) | the last snapshot **of the same volume** whose render spanned 360° (§4.3) | rung 1 fails and such a snapshot is remembered |
| 3 `history` | the newest `Complete` ref among the two newest listed volumes (§4.4) | rungs 1–2 fail or do not apply |

Each candidate goes through the normal cache lookup / render flight with the
request's own options, and is served only if `Require.Passes(entry's
Complete, entry's Spans360)` holds for the entry actually served. Every rung
checks the entry it serves, so a complete volume is never assumed to span
360°. `Response` gains `Spans360` (copied from the entry) so `Serve` can read
it after a flight.

- `volume` checks `Ref.Complete` **before** rendering rung 1, so an incomplete
  newest ref is never rendered for a `volume` request.
- `sweep` must render rung 1 to learn `Spans360`. The render is not wasted:
  it is cached under today's key and serves callers without `require`, and
  the flight is shared with them, so flight and cache keys do not change. With
  the poller warm, rung 1 is a cache hit for default options.
- **Decode failure, per candidate:** if any candidate's render fails with
  `decode_failed` and that candidate is incomplete, the ladder moves to the
  next rung (after rung 3, the 404 below) instead of returning the error. Discovery already skips header-only chunk sets
  (`level2/discover.go:311-321`), so this is rare (a truncated chunk), but a
  display should still get an image. Every other error (`queue_full`,
  `internal`, a deadline) is returned as today, and a decode failure on a
  complete ref is returned as today.
- If no rung yields a passing entry, return `no_recent_scan` (404) with the
  detail `no <source> scan for <site> meets require=<value>`.

### 4.3 Rung 2: the last full snapshot of the same volume

The pipeline remembers, per `discKey` (source, site, product), the last ref
whose render reported `d.Spans360()` true: one map entry per key, overwritten,
so it is bounded like the discovery map. It is written under `p.mu` (the lock that
guards `disc`, `pollMemo` and `pub`, `pipeline.go:92`) in `renderWork` right
after the entry is built (`pipeline.go:266`), by any render: on demand, the
poller's pre-render, and the ladder's own. It never moves backwards: it is
overwritten only by a ref with a later `ScanTime`, or the same identity with a
longer locator.

Rung 2 applies only when the remembered ref has the **same identity** as rung
1's ref and is not the same snapshot (`earlierSnapshot`, `internal/pipeline/require.go`):
a remembered view identical to rung 1's ref, at the same locator length, has
already failed rung 1 and is not tried again. Its payload is usually still cached (the poller rendered it with
default options minutes earlier); otherwise it renders like any candidate.
This rung is what keeps a VCP 35 display from jumping back a volume during
the mid-volume repeat cut. On a fresh process, or right after a new volume
starts, there is no same-volume snapshot and the ladder goes to rung 3.

Rung memory is per process. With two or more replicas, successive polls of
one display can be served rung 2 by one replica and rung 3 by another; each
answer still stays within anti-goal 2. The `earlier_snapshot` label can also
mean a newer full snapshot than a published ref that lags it, because the
memory is written by every render.

### 4.4 Rung 3: the previous volume

`History` is added to the pipeline's `Fetcher` interface; both sources
already implement it with that signature. Rung 3 calls `History(site,
product, 2)`, a live listing, oldest first, and takes the **newest ref that is
`Complete` and is not the snapshot rung 1 just failed** (same identity and
locator length). Without that exclusion a complete ref that failed rung 1
(always the case for Level III) would be picked again for a certain 404. That may be the same volume rung 1 rejected, if it has finished
since it was discovered or published; serving it is correct, because it is the
newest full image. Volumes older than the two newest listed are never
considered.

The History call runs like a discovery (`discovery.go:44-88`): under a single
flight in `p.group` keyed by **`"history|" + discKey.String()`**, never the bare
`discKey`, because discovery's `Latest` flight uses that key
(`discovery.go:49`) and a caller joining a running flight receives that
flight's result, so a shared key would hand one caller the other's ref (design
gate pass 2, demonstrated); a discovery concurrency slot, the
service root context and the discovery deadline, recorded in
`radar_discovery_duration` and the discovery fallback counter and hook. So a
burst of requests lists S3 once. In the stale-fallback state History lists
the whole ring twice (`level2/discover.go:117-121`, `history.go:29-30`), still
under the discovery deadline; a History error (including that deadline) is
returned as discovery errors are today and is not memoised.

The ladder lives in `internal/pipeline/require.go`. The flight returns the
**listing** (`[]scan.Ref`), not a pick, and every caller (the flight's leader,
a joiner, a memo hit) runs `pickStepBack` on it for its **own** rejected
snapshot, so a caller is never handed a pick computed for another caller's
snapshot. The listing is memoised per `discKey` (the choice does not depend on
the rule) in one overwritten map entry under `p.mu`, holding `{refs, at,
ttl}`. A memoised listing is reused by a caller when:

- the caller's rejected identity appears in the listing (so the listing is at
  least as new as that caller's view), **and**
- either `pickStepBack` on it yields a ref for that caller, regardless of
  `DISCOVERY_TTL` (the volume before a given volume never changes, so a longer
  locator of the same volume makes no second `History` call), or the entry is
  younger than its `ttl` with `ttl > 0`: `DISCOVERY_TTL`, or `staleTTL` in the
  stale-fallback state as discovery does, so a volume that completes is picked
  up. With `DISCOVERY_TTL=0` a "none" is never reused.

Callers alternating between two volumes that one listing contains therefore
cost one `History` call. A listing is never reused for a caller whose rejected
volume it does not contain, and a History error is never memoised.

Bounded by sites × products.

### 4.5 Level III

A Level III ref is always complete and a NIDS product is a full sweep (true on
both L3 fixtures; no code guarantees it, so the ladder still checks the
entry). Both rules pass at rung 1.

### 4.6 Cost

- `sweep`: with the poller warm, rung 1 is a cache hit for default options;
  during a partial window rung 2 is usually a cache hit too. Rung 3 runs at
  the start of a volume, when no same-volume full snapshot exists yet: the
  first `sweep` request in each volume's start window pays one listing and,
  usually, one cold render of the previous volume's final snapshot.
- `volume`: almost always rung 3. In the recorded listing
  (`testdata/discovery/listing-20261129.json.gz`) the newest volume was
  complete at 8 of 157 fresh sites and the previous one at 157 of 157. The
  first `volume` request per volume per option set pays one History listing
  and, usually, one on-demand render of the previous volume's final snapshot;
  later ones hit the memo and the cache. The parent design's "<50 ms for a
  watched target" does not hold for that first request.

### 4.7 Metrics

`radar_requests` and `radar_render_duration` are unchanged; neither carries a
`require` label. One new counter, registered in `internal/metrics` beside
`radar_requests`: `radar_require_served{source, require, rung}`, `rung` =
`newest | earlier_snapshot | history`, incremented once per `require` request
that `Serve` returns successfully. Requests that end in an error are counted
as that error in `radar_requests` only. (`radar_requests` counts after the
header is encoded, `scan.go:244-262`; a header encoding failure after a
successful `Serve` would appear in both. That failure means a NaN in metadata
and is not expected.)

### 4.8 Rollout

A service older than this release ignores unknown query parameters (Huma's
`RejectUnknownQueryParameters` defaults to false and the repo does not set
it), so an old service serves partials to a `require` caller silently. Deploy
the service before relying on the Shortcut or the display; both ship in the
same release.

## 5. Approaches considered

- **A. One enum option, `require=sweep|volume` (chosen by the owner).**
  Exclusive by construction; one name to document.
- **B. Two booleans, `full_sweep=true` / `complete=true`, 400 when both.**
  Same behaviour, exclusivity by a check, two names. Rejected.
- **C. A + server-wide `SCAN_REQUIRE` default.** Changes behaviour for every
  caller; the owner asked for per-request control. Deferred; additive on A.

## 6. Clients

- **`radarclient`**: `type Require string` with `RequireSweep` and
  `RequireVolume`; `Require.String()` (as `Source.String()`) and `WithRequire(Require) SharedOption` (valid for PNG and
  GeoJSON); omitted from the query when the option is not given, and also
  when given the empty value (`WithRequire("")` means unset).
  `docs/radarclient.md` gains the row.
- **`radar frames`** (in process only): new `--require sweep|volume` flag,
  default unset. With it set, fetch `History(n+1)`, decode each ref, drop refs
  for which `scan.Require.Passes(ref.Complete, d.Spans360())` is false, and
  keep the newest `n`. Under `volume` an incomplete ref is dropped before it
  is downloaded. A decode failure on an incomplete ref drops that frame
  instead of aborting; any other error aborts as today. Without the flag,
  the manifest and the frame set are unchanged, but `radar frames` now renders
  every volume first and writes the frame files afterwards, so a failed run
  leaves no partial frame set (an old `frames.json` may remain, as before) and
  holds all rendered payloads in memory. `radar frames` renders one snapshot per volume, so
  it has no rung 2: an in-progress newest volume whose current snapshot is
  partial is simply dropped. `--require` with `--from` is a usage error, and so is a value other than
  `sweep` or `volume` (`--require must be sweep or volume, got "<v>"`). When
  no volume passes, the run fails with `no volumes of <site> meet
  --require=<value>`. Each dropped volume is logged as `skip <hh:mm:ssZ>
  partial sweep|incomplete volume|decode failed`; the per-frame line is printed
  only for frames that are written, numbered as their files.
- **`task viewer`**: passes `--require sweep`.
- **iPhone Shortcut** (`tools/shortcut/radar-image-on-demand.cherri:34`): the
  URL gains `&require=sweep`.

## 7. Acceptance tests (named; the plan pins their assertions)

Pipeline (`internal/pipeline`, using `fakeFetcher` extended with `History`,
a call counter, and sweep coverage control; the default `rays: 1` is not a
full sweep):

1. Without `require`: no `History` call, the same cache key and payload as
   today (G2).
2. `volume`, newest incomplete: rung 1 is not rendered; rung 3 serves the
   newest complete ref; counter `rung=history`.
3. `volume`, History shows the rejected volume now complete: that ref is
   served.
4. `sweep`, newest spans 360: served at rung 1.
5. `sweep`, newest partial, same-volume full snapshot remembered: served at
   rung 2; no `History` call.
6. `sweep`, newest partial, nothing remembered for this volume: rung 3.
7. `sweep`, rung 3 candidate renders partial: 404 `no_recent_scan`, never the
   partial (anti-goal 1).
8. Never older than the previous volume: a memoised rung 3 result for
   rejected volume X is not reused when rung 1's ref is volume Y (anti-goal 2).
9. Memo and rung 2 maps stay at one entry per key across many snapshots
   (bound).
10. `sweep`, rung 1 render fails `decode_failed` on an incomplete ref: the
    ladder continues; on a complete ref the error is returned.
11. Concurrent rung 3 requests make one `History` call (single flight).
12. Rung 2 memory never moves backwards (an older ref's render does not
    overwrite it).
13. Flight separation: a discovery and a rung 3 History listing in flight at
    the same time for the same `discKey` each get their own result.
14. Memo reuse: a second `require` request whose rung 1 ref has the same
    identity and a longer locator makes no second `History` call, also with
    `DISCOVERY_TTL=0`.
15. "None" expiry: a "none" memo is not reused after `DISCOVERY_TTL`, nor
    for a rejected volume the listing does not contain.
16. Rung 3 exclusion: a complete ref that failed rung 1 is not picked again.
17. Per-caller pick: a joiner (or a later request) whose rejected snapshot
    differs from the one the listing was first taken for is served the ref
    picked for its own snapshot, not a 404.
18. Callers alternating between two volumes of one listing make one `History`
    call.
19. Rung 3 asks `History` for exactly two volumes.

Fake changes the tests need: the pipeline fake's `Decode` hard-codes
`Complete: true` and one `ScanTime` for every ref (`pipeline_test.go:91,121`);
both must follow the ref, and sweep coverage must be controllable (full = a
360° azimuth set).

Server (`internal/server`; its fake at `helpers_test.go:37` gains `History`):
`require=` empty → 400; `require=bogus` → 400; `require=volume` with the
fake's complete ref → 200 (the fake decodes one ray, so `sweep` through it
would 404; use `volume` for the pass-through check).

`internal/scan`: a table test for `Require.Passes`.
`radarclient`: `WithRequire` sets the query; omitted when not given.
`cmd/radar`: `frames --require sweep` drops a partial newest ref and keeps
`n`; `--require` with `--from` is a usage error.
`internal/metrics`: the new instrument appears in `designAdditions`
(`metrics_test.go:149-153`).

## 8. Docs

- `docs/running-the-container.md` §4: a curl example with `require=sweep`;
  §5 metrics table (`:263-276`): the new counter.
- `docs/radarclient.md`: the `WithRequire` row.
- `tools/viewer/README.md`: the `--require` flag.
- The OpenAPI document is generated from the `scanInput` tags; the field's
  `doc:` tag states the values and the 400 on anything else.

## 9. Open questions

- Q1. *Could not verify:* the partial-window share beyond the two fixtures
  (KATX VCP 35: two windows, ~28% of the volume; KIND `l2_storm.bin`: one
  ~31 s window). `radar_require_served` will show how often each rung serves.
- Q2. *Could not verify:* whether an aborted volume ever gets `-E`, or a
  listing can show `-E` with a middle chunk missing. `Spans360` is an edge
  check and would pass a middle gap. Unchanged from today's behaviour.
- Q3. After an aborted volume (no `-E`), `require=volume` returns 404 until
  the next volume completes, and `require=sweep` returns 404 during the next
  volume's start window (no same-volume full snapshot, and neither listed
  volume is complete). Accepted: the rule is the rule.

## 10. Left to the builder

- Helper names inside `pipeline.Serve` for the ladder, the rung 2 map and the
  rung 3 memo.
- Fixture construction for partial and full sweeps in the fakes.
