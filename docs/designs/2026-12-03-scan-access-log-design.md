# One log line per `/v1/scan` request

**Date:** 2026-12-03 · **Status:** approved by the owner 2026-12-03 · **Issue:** [#32](https://github.com/jacaudi/radar/issues/32) · **Release:** `fix` (patch)

## 1. Intent

The service writes nothing when it answers `/v1/scan`. At the default
`LOG_LEVEL=INFO` an operator cannot see which sites and sources are asked for,
how long they take, or which fail with a 4xx. The Python service had this
through uvicorn's access log, which its design kept at `INFO`
(`2026-09-18-radar-service-design.md` §8.3, line 1412). The Go design lists only
"`log/slog` JSON to stdout, `LOG_LEVEL`" (`2026-11-29-radar-go-service-design.md`
§8, line 834), so the rewrite dropped it. This restores it.

### Verified 2026-12-03

| Check | Result |
|---|---|
| Envoy access log, radar route, `/v1/scan`, last 24 h (VictoriaLogs) | 39 requests: 32 × 200, 4 × 400, 3 × 404 |
| radar pod, all lines, same window | 2 lines, both `WARN readiness check failed` |
| Local build of `origin/main` (29faeee), `LOG_LEVEL=INFO`: `/v1/scan/NOPE`, `?source=xx`, `?width=abc`, `/health`, `/ready`, `/v1/scan/KATX?source=l2` (200, 518 KB, 1.9 s) | 3 startup lines, then nothing for all six requests |

The only per-request line today is the error hook's
`WARN unhandled error serving request` (`cmd/radar/serve.go:252`), for internal
outcomes and recovered panics.

## 2. Goals, non-goals, anti-goals

**Goals**

- G1. Every request the scan operation (`GET /v1/scan/{site}`) handles writes
  exactly one line at `INFO` (or `WARN`, G3) after its response is decided,
  with what was asked (`site`,
  `source`, `format`, `product`, `require`), what was answered (`status`,
  `error`, `duration_ms`, `bytes`), and on success what was served
  (`product`, `scan_time`, `data_age_seconds`, `complete`).
- G2. A scan request Huma rejects before the handler runs (a bad `width`, an
  unknown `source`) still gets its line with the request fields and the exact
  error code it was sent.
- G3. One line per request. Every 5xx on the scan operation that is not a
  client hang-up is one `WARN` line (OpenTelemetry HTTP semantic conventions
  treat every server 5xx as an error): `internal` with its cause,
  `decode_failed` (502) and `queue_full` (503) without one. Never a `WARN`
  plus an `INFO`.
- G4. Every other request on the API port logs at `DEBUG` only: `/health`,
  `/ready`, the docs and OpenAPI routes, unrouted paths, and the router's own
  404/405 under `/v1/scan/` (such as `POST /v1/scan/KATX`), which never reach
  the operation. A recovered panic anywhere is the exception: `WARN`.
  (`/metrics` is on the admin port, which this does not wrap.)

**Non-goals**

- Client IP, user agent, request ID or trace ID. Envoy's access log already
  carries the client IP and `x-request-id`; adding them here is a separate
  decision (the IP is personal data, OWASP Logging Cheat Sheet, "Data to
  exclude").
- The raw query string. The parsed fields carry what matters; PNG view
  parameters (`width`, `center_lat`, …) are left out.
- OpenTelemetry semantic-convention field names (`http.request.method`,
  `http.response.status_code`). The service's other lines use flat snake_case
  keys (`check`, `site`, `source`), and the issue fixes the field names. Not
  adopted; additive later if logs ship to an OTel pipeline.
- Changing metrics. `radar_requests_total` and the render histogram stay as
  they are.

**Anti-goals**

- Kubernetes probes at `INFO`. They would outnumber real requests by orders of
  magnitude.
- A second line for one request.
- `internal/` code logging at `Info` or above. The lint baseline forbids it
  (`.golangci.yml:378-381`, go-standards §7); only `cmd/` may.

## 3. Today (what the change touches)

- `internal/server/server.go` `guard()` wraps every API request. It already
  wraps the writer (`trackWriter`, which notes whether the response started),
  recovers panics, and answers router 404/405 in the envelope.
- `internal/server/scan.go`: `scanInput.Resolve` runs on every request that
  reaches the scan route, including ones that then fail validation. Huma runs
  resolvers after parsing parameters and before it checks the collected
  errors (`huma.go:1283-1326`, v2.41.0). `scan()` has the served
  `scan.Metadata`; `fail()` classifies errors and calls the error hook for an
  internal outcome that is not a client disconnect.
- Error envelopes come from three writers: Huma, for handler errors and
  validation failures (both through `transformAndWrite`, which calls the API's
  `Transformers`, `huma.go:762-775`); `guard`'s `routerMiss`; and `guard`'s
  panic recovery. The status alone cannot give the code: `unknown_site` and
  `unsupported` are both 400 (`internal/scan/errors.go:21-34`).
- `server.WithErrorHook` is the library's only way to report; `cmd/radar`
  turns it into the `WARN` line. Tests use it through `hookLog`
  (`internal/server/helpers_test.go:177`, wired at line 264).

## 4. Approaches

| | Approach | Trade-off |
|---|---|---|
| **A (picked)** | **One access hook replaces the error hook.** `guard` builds one record per request and calls `WithAccessHook` once, after the response. The record carries the internal cause when there was one. `cmd/radar` picks the level (§5.2). | One reporting path, one line per request by construction. Replaces `WithErrorHook`, so its tests move to the new record (four call sites in `server_test.go`: 113, 319, 966, 1015). |
| B | Add an access hook, keep the error hook; `cmd/radar` skips the `INFO` line when the error hook already fired. | Smaller diff, but two hooks must agree per request, and the `WARN` line still lacks `site`, `status` and `duration_ms`, so a failed request is split across two shapes. |
| C | Pass a `*slog.Logger` into `internal/server` and log there. | Matches the issue's "test in `internal/server` asserts the line" literally, but `internal/` may not log at `Info` (anti-goal); it would need a lint deviation for one package. |

A is picked because "one line per request" then holds structurally rather than
by two hooks staying in step, and the failed line is as searchable as the
successful one.

## 5. Design

### 5.1 `internal/server`

- **Record.** An exported `AccessRecord`:

  ```go
  type AccessRecord struct {
      Method, Path string
      Status       int            // the first status written; 200 if only Write was called
      Bytes        int64          // body bytes the handler wrote (see HEAD below)
      Duration     time.Duration  // guard entry to guard exit
      Code         scan.ErrorCode // the envelope's code; "" on success; internal after any recovered panic
      Cause        error          // an internal outcome's cause or a recovered panic; nil otherwise
      ClientGone   bool           // the request's own context was cancelled: the client hung up
      Scan         *ScanRecord    // nil unless the scan operation's resolver ran
  }
  type ScanRecord struct {
      Site, Source, Format, Product, Require string // as asked (Source/Format resolved to their defaults)
      Served *scan.Metadata                         // nil unless a scan was served
  }
  ```

- **Option.** `WithAccessHook(func(ctx context.Context, rec AccessRecord))`
  replaces `WithErrorHook`. Default: a no-op. Called exactly once per request,
  from `guard`'s deferred function, after the handler returns or a panic is
  recovered. A panic with `http.ErrAbortHandler` is reported (with
  `ClientGone` or `Cause` as for any other request, no `Cause` for the abort
  itself) and then re-raised, so net/http still aborts the response; nothing
  in the repo raises it today, but the request must not escape the log.
- **Per-request state.** `guard` stores a pointer to the record in the request
  context under the existing `requestKey` (which today carries the
  `*http.Request` for `reportInternal`). Everything below writes into it; all
  writers run on the request's goroutine (`Resolve`, `scan`, `fail`, the
  Transformer, and the `/ready` stream body via `humago.Unwrap`).
- **Status and bytes.** `trackWriter` records the first status passed to
  `WriteHeader` (humago's `SetStatus` calls it at once; a later one, such as
  Huma's 499 after a failed write on a disconnect, is ignored, as net/http
  ignores it) and sums the bytes `Write` returned.
- **HEAD.** Go's mux routes `HEAD` to a `GET` pattern, so `HEAD /v1/scan/KATX`
  renders and logs like a `GET` with `method: HEAD`. `bytes` is what the
  handler wrote; net/http discards a HEAD body, so the wire carried none.
  Documented, not special-cased.
- **Request fields.** `scanInput.Resolve` sets `Scan` with `in.Site`,
  `in.choice("source", in.Source)`, `in.choice("format", in.Format)`,
  `in.Product`, and the raw `require` value. Huma runs it before it writes
  validation errors, so a 400 from Huma still has them (G2). Requests the
  router answers itself (404, 405) never reach it: `Scan` stays nil (G4).
- **Served fields.** `scan()` sets `Scan.Served` to the response's metadata
  after the request is counted `ok`.
- **Error code.** A Huma `Transformer` registered in `New` sets `Code` when the
  body it is about to write is an `*apiError`. That covers handler errors and
  Huma's validation errors with the code that actually went out (the `[]byte`
  success body does not reach transformers). `routerMiss` sets `Code` where it
  calls `writeEnvelope`. The panic path always sets `Code = internal`,
  whether or not it could still write the envelope: a panic after the
  headers went out (including Huma's own `writeResponseWithPanic`) leaves
  `Status` as the first status written, often 200, with `error: internal`
  and the cause. The line then says what the client saw and that the request
  failed.
- **Cause and ClientGone.** `fail()` sets `ClientGone` where it computes
  `disconnected` today, and `Cause` where it calls `reportInternal`
  (internal outcome, not a client disconnect). The panic path sets `Cause` to
  the panic and stack, as the hook receives today. `reportInternal` goes.

### 5.2 `cmd/radar`

`build` registers `server.WithAccessHook(accessLog(logger))`. The function
picks the first row that matches:

| Record | Level | `msg` |
|---|---|---|
| `Cause != nil` (internal outcome or recovered panic, any route) | `WARN` | `scan` if `Scan != nil`, else `request` |
| `Scan != nil`, `Status >= 500`, not `ClientGone` (`decode_failed`, `queue_full`) | `WARN` | `scan` |
| `Scan != nil` | `INFO` | `scan` |
| otherwise (probes, docs, router 404/405, `/ready`'s 503) | `DEBUG` | `request` |

The 5xx rule is scoped to the scan operation so `/ready`'s by-design 503
during startup and drain stays at `DEBUG`.

Attributes, in this order:

- always: `method`, `path`, `status`, `error` (the code, `""` on success),
  `duration_ms` (integer milliseconds), `bytes`;
- with `Scan`: `site`, `source`, `format`, `product`, `require`;
- with `Scan.Served`: `scan_time` (the envelope's text form), `data_age_seconds`,
  `complete`;
- when `ClientGone`: `client_gone: true`;
- with `Cause`: `cause` (the error text), plus `s3_code` and `s3_status` when an
  S3 response is in the chain.

`product` is the served product on success and the requested one (possibly
empty, meaning the source's default) on failure; the docs say so.

**Bounded input.** `path`, `site`, `source`, `format`, `product` and `require`
come from the client. Each is cut to 128 bytes (on a UTF-8 boundary, with a
trailing `…`) before it is logged: OWASP Logging Cheat Sheet, "Event data
sanitization". `slog`'s JSON handler already escapes them, so the cap is about
size, not injection. 128 bytes is far above any real value (`product` is
capped at 32 by the schema; a site is 3–4 letters).

`errAttrs` already extracts the S3 fields, but puts the error text under
`error` and adds the code under `code`. The S3 extraction is split out so the
access line can reuse it with the text under `cause` and no `code` (the issue
gives `error` to the code, so `code` would repeat it); prewarm and readiness
lines keep today's shape.
`sloglint`'s `static-msg` rule needs a literal message, so the two messages
are two `logger.Log` calls, not a variable.

Example, success:

```json
{"time":"…","level":"INFO","msg":"scan","method":"GET","path":"/v1/scan/KATX","status":200,"error":"","duration_ms":1853,"bytes":518364,"site":"KATX","source":"l2","format":"png","product":"N0B","require":"","scan_time":"…","data_age_seconds":50.7,"complete":true}
```

Example, unknown site:

```json
{"time":"…","level":"INFO","msg":"scan","method":"GET","path":"/v1/scan/NOPE","status":400,"error":"unknown_site","duration_ms":0,"bytes":55,"site":"NOPE","source":"l2","format":"png","product":"","require":""}
```

**Amendment 2026-12-13 (issue #67): blank strings are left out.** Owner
decision: "Omit blank strings, keep 0/false". Every string attribute above
(`method`, `path`, `error`, `site`, `source`, `format`, `product`, `require`,
`s3_code`) is written only when it is not `""`, so `error` is absent on
success, not `""`. Numbers and booleans (`status`, `duration_ms`, `bytes`,
`data_age_seconds`, `complete`, `s3_status`) are always written, `0` and
`false` included. The same rule covers `s3_code` and `code` on the readiness
and prewarm `WARN` lines, which share `s3Attrs`/`errAttrs`. Order of the keys
that are present is unchanged. It is done with `if` checks where the
attributes are built (`appendStrings` in `cmd/radar/access.go`), not a
handler-wide `ReplaceAttr`, which would touch every line and, on Go 1.27,
writes invalid JSON after a group it empties (golang/go#81970, fixed in
Go 1.28). VictoriaLogs already treats an empty value as missing, so stored
rows and queries do not change. The two examples above now read:

```json
{"time":"…","level":"INFO","msg":"scan","method":"GET","path":"/v1/scan/KATX","status":200,"duration_ms":1853,"bytes":518364,"site":"KATX","source":"l2","format":"png","product":"N0B","scan_time":"…","data_age_seconds":50.7,"complete":true}
{"time":"…","level":"INFO","msg":"scan","method":"GET","path":"/v1/scan/NOPE","status":400,"error":"unknown_site","duration_ms":0,"bytes":55,"site":"NOPE","source":"l2","format":"png"}
```

### 5.3 Behaviour changes an operator will see

- New: one `INFO msg=scan` line per scan request.
- New: `decode_failed` (502) and `queue_full` (503) on the scan operation log
  at `WARN`, so they survive `LOG_LEVEL=WARNING`.
- Changed: `WARN unhandled error serving request` becomes `WARN msg=scan` (or
  `msg=request` off the scan operation), with the cause under `cause`. The old
  message appears nowhere else in the repo (`chart/`, `docs/` searched).
- A client that hangs up mid-render logs `INFO` with `status: 500`,
  `error: internal`, `client_gone: true` and no `cause`.

## 6. Tests (the issue's acceptance, mapped)

`internal/server` (through the hook, replacing `hookLog`):

1. `GET /v1/scan/KATX?source=l2` → one record: status 200, `Code` empty,
   `Scan` request fields, `Scan.Served` set, `Bytes` equal to the body length.
2. `GET /v1/scan/NOPE` → one record: 400, `unknown_site`, `Scan.Site` `NOPE`.
3. `GET /v1/scan/KATX?width=abc` → one record: 400, `unsupported`, `Scan`
   request fields present (G2).
4. `GET /health`, `GET /ready`, an unrouted path, `POST /v1/scan/KATX` (405)
   → one record each, `Scan` nil.
5. Internal outcome → one record, `Cause` set, code `internal`; client
   disconnect → `ClientGone`, `Cause` nil; `queue_full` → 503, no `Cause`.
   These replace the existing error-hook tests.
6. Recovered panic before the response → one record, 500, `internal`,
   `Cause` set. Panic after the handler wrote a 200 → one record, status 200,
   `internal`, `Cause` set, no second envelope.
7. `http.ErrAbortHandler` panic → one record, then the panic propagates.

`cmd/radar` (the line, through a JSON handler on a buffer):

8. A success record at `LOG_LEVEL=INFO` → exactly one `INFO` line with every
   field in §5.2.
9. The `NOPE` record → one line, `status: 400`, `error: unknown_site`.
10. Probe records → nothing at `INFO`; a `/ready` 503 record → `DEBUG`.
11. `LOG_LEVEL=WARNING` → the success line is not written; a `queue_full`
    record is, at `WARN`.
12. A record with a cause → exactly one `WARN` line, no `INFO` line.
13. A 1 KB `site` → logged cut to 128 bytes.

The issue asks for "a test in `internal/server` that asserts the line". The
line is written in `cmd/radar` (anti-goal 3), so the fields are asserted in
`internal/server` (tests 1–7) and the line in `cmd/radar` (tests 8–13).

## 7. Docs

- `docs/running-the-container.md`: under the logs paragraph, name the `scan`
  line and its fields, the level rules (§5.2), that `product` is served on
  success and requested on failure, and that probes log only at `DEBUG`.
- `2026-11-29-radar-go-service-design.md` §8: add the access line next to the
  `log/slog` bullet.

## 8. Review

An independent review (sr-eng-review, 2026-12-03) approved with changes. Both
must-fix findings are folded in: the panic-after-write rule and test (§5.1,
tests 6–7), and G1/G3 made to match the level table (scan operation only;
every non-hang-up 5xx is `WARN`). Adopted from its suggestions: the 128-byte
cap, `client_gone`, reporting `ErrAbortHandler`, documenting HEAD and
`product`. Not adopted: renaming `error` to OTel's `error.type` (call 7).

## 9. Calls made without the owner (correct any)

1. Approach A: the error hook is replaced, not kept beside the new one.
2. Only the scan operation logs at `INFO`; `/docs`, `/openapi.json`, unrouted
   paths and the router's 404/405 under `/v1/scan/` are `DEBUG`. Envoy logs
   those already.
3. `decode_failed` and `queue_full` log at `WARN` (G3), not `INFO`.
4. `require` and `complete` are logged. The issue predates `require=` (#35).
5. `site` is logged as sent (any case), not normalized to the ICAO code.
6. `duration_ms` is the whole request in integer milliseconds, as in the
   issue's example; a cache hit can read 0.
7. `error` holds the code, as the issue specifies, though prewarm and
   readiness lines use `error` for the error text and `code` for the code.
   Renaming those is out of scope.
8. Client strings are cut at 128 bytes.
