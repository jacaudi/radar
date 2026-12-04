# A scan at a given time (`at=`)

**Date:** 2026-12-03 · **Status:** approved by the owner 2026-12-04 (revision 3, after design gate pass 2), decisions D1–D2 taken by the owner 2026-12-03; as built 2026-12-04 (drift D1–D8 folded in) · **Release:** `feat` (minor) · **Issue:** #4, section "`at=` time parameter"

## 1. Intent

`GET /v1/scan/{site}` can only return the newest scan (`internal/server/scan.go`,
`pipeline.Serve` at `internal/pipeline/pipeline.go:125`). The owner wants to see
what the radar showed at a moment that has passed, such as "KATX at 8:20 AM PST
this morning" (asked 2026-12-01 and not answerable then). The owner also wants to
fetch a handful of past times for a short loop. The scan is rendered exactly as
the newest one is.

```
GET /v1/scan/KATX?at=2026-11-30T16:20:00Z
→ the KATX volume that started 16:17:08 UTC. Its image is that volume's last
  low sweep, so X-Radar-Metadata says scan_time 16:20:46 (F8).
```

## 2. Goals, non-goals, anti-goals

**Goals**

- G1. `at=<RFC 3339 time>` on `/v1/scan/{site}`, valid with both sources, both
  formats, every render option, and `require`.
- G2. It serves the newest scan whose **volume started at or before `at`**,
  within 20 minutes (D2). Level II reaches back to 2016-06-02 (F5), Level III as
  far as its bucket goes (≥ 2 years, F6).
- G3. Without `at`, the service behaves exactly as today: same scan, same bytes,
  same cache keys, same calls to S3, same metrics.
- G4. A request whose `at` resolves to the scan a request without `at` would
  serve shares that request's cache entry. A cache key never contains `at`.
- G5. `radarclient` exposes it as `WithAt(time.Time)`.

**Non-goals**

- `at` on `radar frames`, the viewer or the iPhone Shortcut. Additive later.
- A listing endpoint ("which scans exist between A and B"). Additive later.
- Decoding archive keys that only exist as `.gz` (before 2016-06-02). That is a
  separate issue.
- A memo of archive listings (§4.7). Additive if loops over history become
  common.
- A readiness check for the archive bucket (§4.8).

**Anti-goals**

- Never serve a scan whose **volume started** after `at`. A Level II image's
  `scan_time` is its sweep, which can be minutes after the volume start (F8), so
  `scan_time` may exceed `at`. A Level III product's header time equals its key
  time, which is what `at` is matched against, so it never does (some Level III
  products are mid-volume SAILS cuts, such as `ATX_N0B_2026_11_30_16_20_47`). This is the D2 rule as the owner chose it; the docs state it.
- Never serve a volume that started more than 20 minutes before `at`.
- Never silently serve something other than what was asked. A future `at`, a
  malformed `at`, or no scan near `at` is an error, never the newest scan.
- A `require` request under `at` is never served an image that fails its rule
  **as the leg that serves it judges it**. Archive scans (step 3) are judged
  from the file (§4.4). Scans served inside `liveWindow` (steps 2.2–2.3) are
  judged as `require` judges them today: complete means the chunks bucket listed
  `-E`, and `-E` can mark an aborted volume complete (gate pass 2: KMOB
  20261202-132434, -141635, -165917; Q5). So the same `at` +
  `require=volume` request can return 200 inside the window and 404 once the
  volume ages into the archive. Fixing `-E` changes requests without `at`, so it
  belongs to the require follow-up (Q5).
- A request without `at` does no extra work, and its path is unchanged.
  (`at` requests share the render queue, the cache, and the 8 discovery slots
  with everyone, holding at most 4 of those slots, so requests without `at`
  always reach at least 4. That is accepted, as for `require`; §4.7 bounds it.)

## 3. Facts this design rests on

All measured 2026-12-03 against the live public buckets, from the ODE pod;
"gate" means design gate pass 1 re-checked or extended it.

| # | Fact | How it was checked |
|---|---|---|
| F1 | The real-time chunks bucket (`unidata-nexrad-level2-chunks`) keeps about 24–48 h. At 20:01 UTC the oldest volume at KATX, KTLX, KIND and PAIH started between 2026-12-02 00:41 and 01:39 UTC. | Sampled slot listings; gate: full listings at KATX, KMOB, PGUA |
| F2 | The Level II archive bucket `unidata-nexrad-level2` keys volumes `YYYY/MM/DD/ICAO/ICAOYYYYMMDD_HHMMSS<suffix>`. The suffix is `_V06` in 2026, plus `_V06_MDM` metadata keys sharing a volume's stamp, which this design skips. A full KATX day holds 194–223 volume keys. Older days carry `.gz`, `_V03.gz`, `_V06.gz` and `_V06.001`, and one stamp can have two keys (S1, §4.4). `noaa-nexrad-level2` answers 403. | LISTs; gate: 42 day listings at 13 sites |
| F3 | A volume with `-E` reaches the archive 0–2 s after its `-E` chunk (1,196 of 1,199). A volume without `-E` arrives about 6 min after its last chunk. | Gate, against chunk listings |
| F4 | For a whole chunk set, the archive object is byte-identical to the chunks joined in key order: sha256 `26e88fb4829cc799…` (KATX 20261203-192157) and KMOB 20261202-164229. Decoding both gives the same sweep, with 0 of 1,319,040 gates differing. Two of 1,199 volumes differ by 24 bytes where the chunk set lacked `-S`. | Throwaway tests, deleted; gate |
| F5 | `level2.Source.Decode` reads plain `_V06` archive files: KATX `20160601_034825` (gate), 2016-12-01, 2017-06-01 KTLX, 2018 and 2020. It fails with `decode_failed` ("could not read Level II volume") on `.gz` keys (KATX 2005, 2010–2016). At KATX on 2016-06-01 plain `_V06` keys exist from 03:09:38 UTC (190 plain, 115 `.gz` that day); every stamp has a plain key from 2016-06-02. | Throwaway tests; gate passes 1–2 |
| F6 | The Level III bucket holds `SSS_PPP_YYYY_MM_DD_HH_MM_SS` keys for ATX N0B on 2024-12-01 and 2025-12-01. | LIST per day; gate |
| F7 | A day-prefix LIST takes 0.25–0.48 s. One archive GET (~10 MB) takes 1.0–1.65 s with curl, and 2.8–3.0 s through a transport configured like `internal/s3`. | `curl -w`; gate |
| F8 | A Level II `scan_time` is its sweep's start, the volume's last low cut. That can be minutes after the volume start: 19:21:57 → 19:26:47 (VCP 35), and 16:17:08 → 16:20:46 (VCP 215). | Throwaway decode; gate |
| F9 | The cache key already names the resolved scan (source, site, products, identity, locator length, options, floor). It holds no request time (`cacheKey`, `pipeline.go:405`). | Code |
| F10 | The archive holds **aborted** volumes. KTLX `20261201_144212_V06` is 305 rays that do not span 360°. PGUA `20261202_090449` stops after 4 cuts and has no `-E` chunk. | Gate: 7 such objects in 42 day listings, decoded |

## 4. Behaviour

### 4.1 The parameter

`at` is an optional query parameter on `GET /v1/scan/{site}`. It is a plain
`string` field on `scanInput` with a `doc:` tag, checked by the handler the way
`require` is (`scanInput.require`, `internal/server/scan.go:116`):

- absent → unset;
- present → `time.Parse(time.RFC3339, raw)` must succeed. Otherwise, the empty
  value included, it returns **400 `unsupported`** with the detail
  `at must be an RFC 3339 time such as 2026-11-30T16:20:00Z (encode + as %2B)`.
  A `+` offset sent unencoded arrives as a space, which is the usual way a client
  gets this wrong.
- The parsed time is **truncated to whole seconds** and converted to UTC
  (volume stamps are whole seconds), then carried in `pipeline.Request` as
  `At *time.Time` (nil = unset).

### 4.2 Constants

- **`scan.StaleAfter = 20 * time.Minute`**, exported from `internal/scan`. It
  means "a radar that has started nothing for 20 minutes is not producing data".
  Level II discovery's freshness guard uses it today as the unexported
  `staleAfter` (`level2/discover.go:20`). That constant moves to `scan`, and
  discovery and `at` both read it. As built, `level2/discover.go`'s
  `staleAfter` is removed; discovery reads `scan.StaleAfter`. Changing it moves both, which is intended (D2).
- **`liveWindow = 30 * time.Minute`**, unexported in `internal/pipeline` beside
  `discoveryTimeout` (`discovery.go:12-23`). It is how recent an `at` must be
  before the live chunks path is consulted (§4.3). A complete volume reaches the
  archive within seconds of its end, and an aborted one about 6 minutes after
  its last chunk (F3). The longest volume seen is about 10.5 minutes. 30 minutes
  covers two volumes plus the lag. This is different knowledge from
  `StaleAfter`, so it stays a separate constant.

### 4.3 Resolution

`Serve` validates source, format, site, product and options exactly as today.
The `at` resolution lives in the new file `internal/pipeline/at.go`. Then, when `r.At` is set (`at` below), with `floor = at - scan.StaleAfter`:

1. **Future.** If `at` is more than 1 minute after `p.now()`, return 400
   `unsupported`, `at is in the future`. The minute absorbs client clock skew.
2. **Live edge** (only when `p.now() - at <= liveWindow`):
   1. `N` = the newest ref, obtained exactly as `Serve` obtains it today
      (`publishedRef`, else `discover`).
   2. If `N != nil` and `N.ScanTime <= at`, nothing newer than `N` is known.
      If `N.ScanTime < floor`, return step 4's 404. Otherwise the request
      continues down today's path from that point (`serveRef`, or `serveRequire`
      when `require` is set), with the same cache key, flights and ladder. This
      is what makes G4 hold for "now".
      `serveRequire` gains a window `[notBefore, notAfter]` (both zero when `at`
      is unset, which means no bound, so requests without `at` are unchanged).
      Under `at` it is `[floor, at]`. A rung whose candidate ref has `ScanTime`
      outside the window is skipped without rendering. Rung 3 passes the window
      into its pick: `pickStepBack` (`require.go:170`) takes the newest
      complete ref **inside the window** (gate pass 2, M8). This bounds both
      sides, since rung 3 can otherwise pick a volume *newer* than `N` when `N`
      is a stale view; the pick has no ordering against the rejected ref. If the ladder ends in 404 under `at`, the detail is
      `no <source> scan for <site> in the 20 minutes up to <at> meets
      require=<value>`.
   3. Otherwise, if `N != nil`: take the require ladder's memoised History(2)
      listing for `N` (the listing `stepBackRef`, `require.go:69`, fetches and
      memoises; a helper returns the listing itself rather than its pick). `P` =
      the newest listed ref that is not `N`'s snapshot and has
      `floor <= ScanTime <= at`, **complete or not** (gate pass 2, SC2). Once
      `N` exists, the previous volume's chunk set is final. If it was aborted, it
      is still the volume under way at `at`, and `require`, when set, judges it in
      step 5. When `P` is complete it is the ref `require=volume`'s rung 3 picks,
      so they share a cache entry. This covers the window between a volume's last
      chunk and its arrival in the archive (F3). An error from the listing is
      returned as discovery errors are and does **not** fall through to step 3.
      The archive may not hold `P` yet, so falling through could silently serve
      the volume before `P`. If no listed ref qualifies, continue to step 3.
3. **Archive / listing.** If there is no candidate yet:
   `C = src.Fetcher.NewestIn(ctx, site, product, floor, at)` (§4.4). It runs the
   way rung 3's History call does: under a single flight in `p.group` keyed
   `"at|" + discKey.String() + "|" + at.Format(time.RFC3339)` (never the bare
   `discKey`; require design §4.4), with one discovery concurrency slot, the
   service root context and `discoveryTimeout`, timed into
   `radar_discovery_duration`. Errors are returned as discovery errors are, and
   nothing is memoised. Because `at` is truncated to whole seconds (§4.1), the
   key is exactly the input.
4. **Window check.** If there is no candidate, or its `ScanTime` is outside
   `[floor, at]` (a source that broke its contract included), return
   **404 `no_recent_scan`** with the detail
   `no <source> scan for <site> in the 20 minutes up to <at>`, `<at>` in RFC 3339
   UTC.
5. **Serve.** The candidate is served by `serveRef` with the request's own
   options and floor. Errors are returned as they are: an undecodable archive
   volume is 502 `decode_failed`, `require` or not. Step 5 does **not** reuse
   `tryRung`, whose skip of decode failures on incomplete refs
   (`require.go:255`) would turn that 502 into a 404 for every archive ref
   (they list as `Complete false`). When `require` is set, the served entry must
   pass `Require.Passes(complete, spans360)` on its metadata and `Spans360`. If
   it fails, return 404 `no_recent_scan`, `no <source> scan for <site> in the 20
   minutes up to <at> meets require=<value>`. There is no ladder below a
   historical candidate: stepping back further moves away from `at`.

**Worked example** (KATX, F2). `at = 16:20:00`. The archive LIST of
`2026/11/30/KATX/` gives volume starts 16:02:51, 16:09:59, 16:17:08, 16:24:17, …
The newest at or before 16:20:00 is **16:17:08**, 2 min 52 s earlier and within
20 minutes, so it is served with `scan_time` 16:20:46 (F8). With `at = 16:23:30`
the answer is still 16:17:08, because 16:24:17 had not started. Level III at
`at = 16:20:00` serves `ATX_N0B_2026_11_30_16_17_08`.

**Caveats at the live edge**, stated the way the sibling design's anti-goal 2 is:

- `N` is the service's view of the newest scan. It can trail S3 by
  `DISCOVERY_TTL`, by 10 minutes in the stale-fallback state, or by the
  published-ref staleness bound (`pipeline.go:441-444`, 3 minutes by default).
  Right after a long outage ends, an `at` near now can return 404 until that
  view sees the new volume.
- Two or more volumes back inside `liveWindow`, an aborted volume that has not
  reached the archive yet (about 6 minutes after its last chunk, F3) is not
  listed. An `at` inside it gets the volume before it, if that is within 20
  minutes, or 404. One volume back, step 2.3 covers it.
- An archive ingest stall longer than `liveWindow` would make step 3 serve an
  older volume silently. That has not been observed (F3: 809 of 809 at
  0–2 s) and is accepted.
- `require=volume` inside `liveWindow` trusts `-E` (anti-goal 4, Q5).
- Outside `liveWindow` a past `at` always resolves to the same scan. Inside it,
  the answer can change as these views catch up.

### 4.4 Sources: `NewestIn`

`pipeline.Fetcher` (`interfaces.go:23`) gains:

```go
// NewestIn returns the newest scan of site whose ScanTime lies in [from, to],
// or nil when there is none. A from after to is nil, nil, without listing.
NewestIn(ctx context.Context, site sites.Site, product string, from, to time.Time) (*scan.Ref, error)
```

Both sources list only the UTC day prefixes that `[from, to]` touches: one LIST,
or two when the window crosses midnight. Both validate `product` as `History`
does.

**Level II** (`internal/source/level2`, new file `archive.go`):

- The archive bucket arrives by option, matching `s3.New`, `pipeline.New` and
  `server.New`: `level2.New(c *s3.Client, opts ...Option)` with
  `level2.WithArchive(a *s3.Client)`. Only `cmd/radar/serve.go:214-216` passes
  it, from `cfg.S3BucketL2Archive` and `cfg.AWSRegion`. The other six callers
  (`frames.go:96`, `perf_fetch.go:51`, `perf_measure.go:112`,
  `perf_turnover.go:125`, `readiness/checks.go:116`, `server_test.go:814`) are
  unchanged. Without the option, `NewestIn` returns `internal`, `the Level II
  archive is not configured`.
- LIST `YYYY/MM/DD/<ICAO>/` with no delimiter; the client follows continuation
  tokens. A key is a volume key when its base name is `<ICAO>` followed by a
  `YYYYMMDD_HHMMSS` stamp that parses, and does not end in `_MDM`. **One key per
  stamp:** prefer the key whose base name ends right after `_Vnn` (for example
  `_V06`). Otherwise take the first in key order. So `_V06` beats its `_V06.gz`
  and `_V06.001` twins, and a stamp that exists only as `.gz` is kept. That one
  fails to decode, with 502, instead of looking absent.
- The ref: `Source "l2"`, `Product` and `RequestedProduct` `base_reflectivity`,
  `Identity` = the stamp in the chunks format `YYYYMMDD-HHMMSS` (F4: same volume,
  same identity), `ScanTime` = that stamp in UTC, `UploadedAt` = the object's
  LastModified, `Locator []string{key}`, `Fallback ""`, **`Archive true`**, and
  **`Complete false`** (unknown until decoded; see below).
- `scan.Ref` gains `Archive bool`: "Locator names objects in the source's
  archive bucket". `level2.Source.Download` reads from the archive bucket when
  it is set, and from the chunks bucket otherwise, as today. `Download` of an
  `Archive` ref returns `internal` "object download failed" when no archive
  bucket is configured or the locator does not hold exactly one key.
- **Completeness from the file (F10).** `internal/nexrad/archive2` gains
  `EndsVolume(ctx, raw []byte) (bool, error)` (new file `endsvolume.go`). It splits the LDM records as
  `Decode` does, decompresses only the **last** record under its own budget with the default limits,
  and reports whether any Message 31 radial in it has radial status 4, end of
  volume: byte 21 of the Message 31 header (NOAA ROC ICD 2620002AA Table
  XVII-A; the parser reads byte 22 at `messages.go:115`), tested as
  `status & 0x7F == 4` because `0x84` is end of volume with the bad-data bit
  (Table III-C). Status is not
  parsed today. `level2.Source.Decode` sets `DecodedScan.Complete` from it for an
  `Archive` ref; an error from it means false (fail closed), except that when
  the context is done `Decode` returns the context error instead, so a
  cancelled render never caches `complete=false`. For every other ref,
  `Complete` stays `ref.Complete`, as today. The metadata's `complete` therefore
  reports the file, and `require=volume` judges the file.

**Level III** (`internal/source/level3`): LIST `SSS_PPP_YYYY_MM_DD` for each day
touched, then build refs exactly as `History` does (`source.go:99-111`). Same
bucket, no new configuration.

**Fakes.** `fakeFetcher` (`internal/pipeline/pipeline_test.go:34`) gains
`NewestIn` with a call counter and a settable result. The server's fake
(`internal/server/helpers_test.go`) counts `NewestIn` calls (`newestInCalls`)
and returns its `Latest` ref when that ref's `ScanTime` is in `[from, to]`,
else nil; only the pipeline fake has a settable result.

### 4.5 Caching (issue #4's cache item)

Already true by construction (F9); this design keeps it so:

- `at` never enters `cacheKey`.
- An `at` that resolves to `N` (step 2.2) uses `N` itself, so it hits the entry a
  request without `at` filled.
- An `at` that resolves to `P` (step 2.3) uses the ref `require=volume`'s rung 3
  uses, so the two share an entry.
- **Archive refs get their own locator tag.** `cacheKey` writes `a%d` instead of
  `n%d` when `ref.Archive` is set. Without it, an archive ref and a one-chunk
  chunks ref of the same stamp would share a key and a render flight.
  Discovery can return a header-only set when nothing else exists
  (`level2/discover.go:319`), and that set has one chunk. Keys of refs without
  `Archive` are unchanged (G3). An archive ref of a volume that is still in the
  chunks bucket is therefore a separate entry with identical pixels. That
  overlap lasts about two volumes per site and is accepted.
- `renderWork` does **not** call `recordFull` for an archive ref (gate pass 2,
  M1; `pipeline.go:268`). Otherwise an archive ref with `N`'s identity could
  enter the rung 2 memory, and a request without `at` and with `require=sweep`
  would download from the archive through rung 2, which G3 forbids.

### 4.6 Response

Unchanged: `scan_time`, `complete` and `data_age_seconds` already say what was
served. No `Warning` or `Memento-Datetime` header; `scan_time` carries the
answer. `data_age_seconds` counts from the object's LastModified. For archive
objects older than about August 2025 that is the date the bucket was copied
(2017-06-01 objects show July 2025), not the scan's upload date. The docs say so.

### 4.7 Cost and bounds

- `at` within `liveWindow` that resolves to `N` costs what a request without
  `at` costs.
- Resolving to `P` costs one History(2) listing per newest volume per target,
  memoised by the require machinery, then usually a cache hit.
- Archive: one day-prefix LIST (F7), then on a cache miss one ~10 MB GET and a
  render, through the render queue like any miss. A loop of five past times
  costs five LISTs on every request, even when the renders are cached.
- **Bounds.** At most 4 archive listings run at once
  (`maxConcurrentAtListings`), each holding one of the 8
  `maxConcurrentDiscoveries` slots it shares with discovery and rung 3, so
  newest-scan discovery and the require step-back always reach at least 4. Flights run under the
  root context with `discoveryTimeout` (30 s) and outlive callers who leave. They
  are keyed per distinct `at`, so their number is bounded by the distinct `at`
  requests started in the last 30 s. Unlike the discovery map, which is bounded by sites and products
  (`discovery.go:25-27`), nothing is stored per `at`. Renders are bounded by the
  render queue as today. A caller can churn the payload cache with distinct past
  scans, as distinct render options already allow.

### 4.8 Configuration, readiness, metrics

- `S3_BUCKET_L2_ARCHIVE`, default `unidata-nexrad-level2`: a `stringEntry`
  beside `S3_BUCKET_L2` (`internal/config/config.go:249`), rejected when blank,
  and listed in `cmd/radar/config.go` `envValues` (pinned by
  `TestEnvValuesCoverEveryKnownKey`). Same `AWS_REGION`; both buckets are
  `us-east-1`.
- No readiness check. An unreachable or mistyped archive bucket fails `at`
  requests with `internal` and never takes the pod out of rotation; requests
  without `at` never touch it.
- No new instrument. The archive LIST is timed into
  `radar_discovery_duration{source}`, as rung 3's History is. When `require` is
  set and a historical candidate (step 2.3 or 3) is served,
  `radar_require_served{rung}` counts it under the new value `at`. Step 2.2
  counts under the ladder's own rungs.

### 4.9 Rollout

A service older than this release ignores unknown query parameters (Huma's
`RejectUnknownQueryParameters` is not set). It would serve the **newest** scan to
an `at` request silently, so deploy the service before clients rely on `at`.
`WithAt`'s doc says so, as `WithRequire`'s does.

## 5. Approaches considered

**Where a past Level II scan comes from (D1, owner: A).**

- **A. Archive bucket, with the live path for the last few minutes (chosen).**
  Reaches 2016-06-02 onward. One LIST and one GET per cold request.
  Byte-identical data for whole volumes (F4). One new bucket setting.
- **B. Chunks ring only.** Needs no new bucket. But it reaches only 24–48 h (F1),
  needs a new binary search over the ring with its counter-reset cases (~9
  sequential LISTs), and downloads the ~67-chunk burst that is slow today.
  Rejected.
- C. A, then B for the last 48 h. Two paths to the same data. Rejected: A plus
  the live edge (§4.3 step 2) already covers the only window the archive lacks.

**Which scan "nearest" picks (D2, owner: at or before, 20 min).**

- **At or before the volume start (chosen).** It gives the volume under way at
  `at`. Outside `liveWindow` a past `at` always resolves the same way. This is
  the rule of SQL:2011 `AS OF`, and RFC 7089 §3.1 names "nearest in the past" as
  a TimeGate rule. For Level II the image's sweep can follow `at` by minutes
  (F8).
- Closest either side, the rule of OGC WMS 1.3.0 §C.4.3. It can return a volume
  that had not started at `at`, and near now its answer changes once the next
  volume appears. Rejected.

## 6. Clients and docs

- **`radarclient`** (`radarclient/options.go`): `WithAt(t time.Time)
  SharedOption` sets `at` to `t.UTC().Format(time.RFC3339)`, which drops
  sub-second precision. The zero `time.Time` is a no-op and sends nothing, like
  `WithRequire("")`. The client does not check for future times; the service
  answers 400, which surfaces as `ErrUnsupported`. The `PNG`/`GeoJSON` doc
  comments (`radarclient/client.go:215`) change from "most recent scan" to "most
  recent scan, or the scan at `WithAt`".
- Server: the operation's `Summary` and `Description` (`scan.go:208`)
  mention `at`.
- `docs/radarclient.md`: the `WithAt` row.
- `docs/running-the-container.md` §4: a curl example
  (`at=2026-11-30T16:20:00Z`), the 400 and 404 texts, the volume-start rule and
  the `scan_time` caveat (F8), the live-edge caveats, the 2016-06-02 floor, the
  `data_age_seconds` note, and the rollout note. §5 gets the `at` value of
  `rung`, and the configuration table the `S3_BUCKET_L2_ARCHIVE` row.
- README: one line under the scan endpoint.
- OpenAPI comes from the `scanInput` tags. The `doc:` tag states the format, the
  rule and the 400.

## 7. Acceptance tests (named; the plan pins their assertions)

`internal/pipeline` (fakes; clock via `WithClock`):

1. Without `at`: no `NewestIn` call, same cache key and payload as today (G3).
2. `at` after `N.ScanTime`, within `liveWindow`: serves `N`, a cache hit on the
   entry a request without `at` filled (G4), with no `NewestIn` call.
3. `at` between `P.ScanTime` and `N.ScanTime`: serves `P`, no `NewestIn` call.
4. `at` older than `liveWindow`: no `Latest` or `History` call; `NewestIn` is
   called with `[at-20m, at]` and its ref is served.
5. Never after `at`: a `NewestIn` result with `ScanTime > at` (a broken source)
   → 404.
6. Window: a candidate 20 min 1 s before `at` → 404 `no_recent_scan` with the
   detail; 20 min 0 s → served.
7. Future: `at = now + 61 s` → 400; `now + 59 s` → served as step 2.2.
8. Radar down: `at = now`, `N.ScanTime = now - 25 min` → 404, not `N`.
9. `require=sweep` on a historical candidate whose sweep is partial → 404,
   never the partial. `require=volume` on an archive ref whose decode reports
   `Complete false` → 404. On one reporting `true` → served, counted `rung=at`.
10. Ladder floor: `N` incomplete, `at - N.ScanTime = 15 min`, previous volume
    21 min before `at`, `require=volume` → 404 with the combined detail, the
    previous volume not rendered. Previous volume 19 min before `at` → served.
11. Ladder ceiling: `N` at 14:32:07 incomplete, History holding a complete
    volume at 14:42:07, `at = 14:33:07`, `require=volume` → that volume is not
    rendered; 404.
12. Without `at`, the ladder's window is zero, and every existing require test
    passes unchanged.
13. `stepBackRef` error in step 2.3 → the error is returned; `NewestIn` is not
    called.
14. Concurrent identical `at` requests → one `NewestIn` call (single flight). A
    concurrent discovery for the same target gets its own result.
15. `NewestIn` error → returned as discovery errors are; the next request calls
    it again.
16. Cache key: an archive ref and a one-locator chunks ref with the same identity
    get different keys (`a1` / `n1`). Keys of non-archive refs are unchanged.
17. Step 2.3 with an aborted previous volume (listed, `Complete false`,
    `floor <= ScanTime <= at`): served without `require`; with
    `require=volume` → 404; no `NewestIn` call either way.
18. Fall-through to step 3: `P` newer than `at`; no listed ref other than `N`;
    `N` nil. Each ends in exactly one `NewestIn` call. `N.ScanTime == at` is
    served as step 2.2.
19. `require` set, archive candidate fails decode → 502 `decode_failed`, not
    404.
20. Rung 3 window pick: the listing holds a complete ref newer than `at` and an
    older complete ref inside the window → the older one is served.
21. An archive render with a full sweep leaves the rung 2 memory unchanged.

`internal/nexrad/archive2`: `EndsVolume` is true on `KATX_test.ar2v.gz` and
`l2_storm.bin`, false on `l2_progress.bin` and `smoke_l2.bin` (gate pass 2
checked all four), and false on a volume cut before its last record (built in
the test from a whole one). It accepts status `0x84`. It errors, without
panicking, on hostile input, within the budget.

`internal/source/level2` (fake buckets): `NewestIn` lists one day, or two across
midnight; skips `_MDM`; picks `_V06` over `_V06.gz` and `_V06.001` for one
stamp; keeps a `.gz`-only stamp; builds the ref of §4.4 (identity in chunks
format, `Archive true`, `Complete false`); without `WithArchive` returns
`internal`. `Download` of an `Archive` ref reads the archive bucket, any other
ref the chunks bucket. `Decode` of an `Archive` ref sets `Complete` from
`EndsVolume`.

`internal/source/level3`: the same window and day logic.

`internal/scan`: `StaleAfter` is 20 min, and level2 discovery uses it.

`internal/server`: `at=` empty → 400; `at=2026-11-30` → 400;
`at=2026-11-30T08:20:00 08:00` (an unencoded `+`) → 400 with the `%2B` hint;
`at=2026-11-30T16:20:00.7Z` → `Request.At` = 16:20:00 UTC; `-08:00` → converted
to UTC.

`internal/config` and `cmd/radar`: `S3_BUCKET_L2_ARCHIVE` default and
`envValues`. Blank rejection is covered by `TestBlankGuard`, which walks every
known key; there is no dedicated row.

`radarclient`: `WithAt` sets `at` in UTC RFC 3339; the zero time sends nothing.

The `at` rung value is pinned in `internal/pipeline` (`servedRung(…, "at")`),
not by an `internal/metrics` test: `RequireServed` takes any rung string.

## 8. Open questions

- Q1. *Could not verify:* one archive GET through Go took 9.2 s once. The gate
  saw 2.8–3.0 s through an `internal/s3`-like transport, and curl 1.0–1.65 s. The
  plan's last task measures an archive-served request end to end on a cold and a
  warm process and records the result. Nothing in the design depends on the
  number. Measured 2026-12-04: cold 4.71 s, warm 0.11 s (ODE pod, KATX
  at=2026-11-30T16:20:00Z).
- Q2. Stamps that exist only as `.gz` (before 2016-06-02 at the sites checked)
  return 502 `decode_failed`. Reading them needs decoder work, tracked
  separately. The cut-over may differ by site.
- Q3. *Could not verify:* that every one of the 163 sites follows F2's key
  pattern. It was checked at 13. A site whose keys do not match gets 404 for an
  `at` older than `liveWindow`, which fails loud, not silent.
- Q4. Gate pass 2 sampled 747 archive volumes (18 sites, 2016–2026, VCPs
  12/32/35/121/212/215). In all 734 whole volumes, status 4 was the last radial
  of the last record; the other 13 were cut short. 120 of 120 hourly volumes
  with an `_MDM` twin agree. *Not verified:* VCPs 31, 112 and the legacy ones.
  `EndsVolume` also depends on the bucket's assembler filing Model Data (and,
  after RDA Build 25.0, LTAR records; ICD 2620010K §7.3.4) as separate objects,
  not as trailing records of the volume. If that changes, `EndsVolume` reports
  false, and `require=volume` returns 404 for archive scans: fail closed, never
  a partial.
- Q5. Parked for the sibling require design (its Q2): `-E` can mark an aborted
  volume complete. KMOB 20261202-132434, -141635 and -165917 carry `-E`, but
  their archive files stop at cut 10, 1 and 9 of 14, and 7 of 18 aborted volumes
  end with the `-E`-equivalent control word. The fix is
  `Complete = ref.Complete && EndsVolume(raw)` in `level2.Source.Decode` for
  chunk refs too. It changes requests without `at` and costs one record's
  decompression per render, so it gets its own issue, not this design.
  Until then anti-goal 4 is scoped as stated.

## 9. Left to the builder

- Helper names inside the pipeline, the sources and `archive2`.
- How the fake buckets in the source tests are laid out.
