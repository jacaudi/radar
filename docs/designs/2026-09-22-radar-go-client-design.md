# radar Go client — design

**Status:** revised 2026-09-22 after three adversarial reviews (Python contract
fidelity, Go mechanics, principles and executability). Every file:line reference
below was verified against `main` at `c2656e1`.
**Spec it refines:** `docs/designs/2026-09-18-radar-service-design.md` §4 (the Go
client), §6 (the error model), §9 (the test plan), §10 (migration)
**Module:** `github.com/jacaudi/radar`, directory `client/`, **package
`radarclient`**

> **Amended 2026-09-30 — go-standards.md is binding.** During execution the
> plan's code was linted with go-tricorder's baseline (the config go-standards
> §8.5 names) rather than stock `golangci-lint`, and items 1 to 4 below
> changed in this document as a result; the items after them record what
> changed later. The body below is left as approved; where it
> disagrees with this note, this note wins. The full account is the
> "Amendment 2026-09-30" section of the go-client implementation plan,
> `docs/plans/2026-09-22-radar-go-client-implementation.md`, which is no
> longer in the tree; read it from git history.
>
> 1. **The directory is `radarclient/`, not `client/`** — the import path is
>    `github.com/jacaudi/radar/radarclient`. The baseline's
>    `package-directory-mismatch` requires the package name and the directory
>    to match; the package identifier §2 argues for is unchanged.
> 2. **Option constructors return concrete types** (§4). `WithSource`,
>    `WithProduct` and `WithEncoding` return `SharedOption`; the PNG-only four
>    return `PNGOnlyOption`; `WithMinDBZ` returns `GeoJSONOnlyOption`. Each is a
>    struct holding one unexported func, so `PNGOption` and `GeoJSONOption` stay
>    sealed and §4.5's compile error is unchanged. The union interface `Option`
>    is removed — nothing accepts or returns it.
> 3. **The site-table panic lives in `mustParseSites`** (§8); `loadSites` is
>    still a lazy `sync.OnceValue`. The code→sentinel map (§5.1) is a function,
>    `sentinelFor`. `RoundTrip` (§6.1) is split into helpers to meet the
>    complexity limit, so the port is no longer line-diffable inside that
>    function.
> 4. **The gate is `task ci`** (§10): `.taskfiles/go.yml` is included as `go:`,
>    lint runs through `bin/custom-gcl`, tests run with `-race`, and the leaves
>    are `go:test` / `py:test` rather than `test:go` / `test:py`.
>
> 5. **Changes from the whole-branch review (2026-10-01).** `Metadata.Source`
>    is the named type `Source`, not `string` (§7), so it compares against
>    `SourceL2` / `SourceL3`. `New` trims every trailing slash and rejects a
>    `BaseURL` carrying a query or fragment (§3.1). The three option types
>    have distinct field names, so one cannot be converted into another and
>    §4.5's compile error has no bypass. A server that answers an HTTPS client
>    in plain HTTP gets one attempt (§6.2): the `http.ErrSchemeMismatch` row
>    alone never fired, because `net/http` raises that error only after the
>    transport returns.
> 6. **`otelhttp` is a recorded departure from go-standards**, whose SDK row
>    says "stdlib `net/http` only; consumers inject `*http.Client`". §3.3 and
>    §6.3 give the reasons: an injected client would silently discard the
>    retry policy, and one span with one `traceparent` per call needs
>    `otelhttp` outside the retry layer, where a consumer cannot put it. The
>    cost is one direct dependency and eight indirect ones in every consumer.
> 7. **Changes from the follow-ups (2026-10-02).** The client does not follow
>    redirects (§5.2, §6.3): a 3xx reaches the caller as the non-envelope
>    `APIError` carrying its status, so `BaseURL` must be the address that
>    answers. A transport removes `Location` from every 3xx response rather
>    than setting `CheckRedirect`, because `net/http` parses that header
>    before it consults `CheckRedirect` and puts an unparseable value into its
>    error verbatim. `New` also rejects a bare trailing `?` or `#` (§3.1). On a
>    non-2xx, a `detail` that is empty, absent or of the wrong JSON type falls
>    back to the status text and no longer costs the code (§5.2). An integer
>    `Retry-After` too large to convert is capped at `MaxBackoff` instead of
>    overflowing into an immediate retry (§6.2).
>
> Unchanged, deliberately: `http.Client.Timeout` and `ResponseHeaderTimeout`
> both stay zero (§6.3), the first with a justified `//nolint`.

---

## 1. Why this document exists

The service design specifies the Go client in §4 in unusual detail: a surface, a
sentinel set, a per-code retry table. It was written on 2026-09-18, before M1 and
M2 shipped. Three gaps opened between then and now:

1. **§4's option structs are stale.** They show
   `PNGOptions{Source, RangeKM, Width, Height}` and
   `GeoJSONOptions{Source, Product}`. Four more parameters shipped afterwards:
   `center_lat`, `center_lon`, `view`, `min_dbz`.
2. **`min_dbz` is tri-state and a Go struct field cannot express it.** On the
   wire, absence means "the caller did not ask", and the service then supplies
   its own default (`app.py:195-200`, `service.py:44-47`). A `float64` zero value
   cannot distinguish that from `min_dbz=0`.
3. **Whether `view` and `center_*` belong in the client at all** was never asked.

A fourth gap surfaced during review: **§4's stated layout is not buildable.** The
parent design's repository sketch puts the `go:embed` inside `client/`
(`2026-09-18-radar-service-design.md:87`), which the Go toolchain rejects — see
§2.1. That part of §4 is wrong, not merely stale.

§4's *settled* decisions are carried forward unchanged: the six error codes map
onto the six sentinels; `Encoding` is a transport detail; the client holds no
cache; and §4's per-code attempt counts stand as written (their *justifications*
are corrected in §6.2).

### 1.1 What the consumers send today

**Neither consumer sends a single render option.**

| Consumer | Request it makes now |
|---|---|
| DRAS | `GET /render/{station}` — no query parameters at all (`dras/internal/renderer/client.go:72`) |
| Stormglass | `GET /radar?site=&product=` — those two only (`stormglass/internal/radar/proxy.go:181`) |

So every one of the eleven live query parameters in `app.py:185-200` is new
surface for both consumers. There is no present caller for `width`, `height`,
`range_km`, `center_lat`, `center_lon`, `view` or `min_dbz`.

**That measurement is an argument against exposing them, and the first draft of
this document mistook it for an argument for.** "The option list is a consequence
of the mechanism" is not a YAGNI argument: YAGNI's cost-asymmetry rule names
public API shape as expensive to retrofit, and for a Go module the expensive
direction is *removal*, which is semver-breaking. The real case for exposing nine
is narrower, and is stated here so a future reader is not left reconciling a
measurement with an opposite conclusion:

- **The wire contract is v1 and frozen.** A client that mirrors a frozen contract
  carries no drift risk, and the alternative is one contract expressed in two
  places with different subsets.
- **A consumer needing an unexposed parameter must drop to raw `net/http`**,
  which means hand-building a URL, re-implementing the retry policy and
  re-implementing envelope decoding — the three things this module exists to
  provide. Nine options make that outcome unreachable for anything the service
  supports today.
- **Each option is a constructor and one table row** (§4.1), and the mechanism
  makes a tenth purely additive.

The accepted cost: nine exported constructors with no present caller, each
carrying only a query-string-presence test, none removable later without a major
version.

---

## 2. Module layout

```
radar/
  go.mod                  module github.com/jacaudi/radar   (go 1.25)
  go.sum                  committed
  .golangci.yml           go-standards §8.5 minimum linter set
  sites.json              UNMOVED — service/pyproject.toml:37-38 force-includes it from here
  sites.go                package radar — //go:embed sites.json, the site table,
                          NearestSite, IsValidSite
  client/                 package radarclient
    client.go             Config, New, PNG, GeoJSON, Scan
    options.go            PNGOption / GeoJSONOption / Option and every WithX
    errors.go             the six sentinels and APIError
    metadata.go           X-Radar-Metadata decoding AND the base64 envelope's
                          metadata member — one decoder, two call sites
    sites.go              one-line re-exports of radar.NearestSite / radar.IsValidSite
    integration_test.go   //go:build integration — §9.6, runs against the container
    testdata/badopts/     a package that must NOT compile; §9.5 drives go vet at it
  internal/httpretry/     ported from dras; see §6.1 — a restructure, not a swap
    transport.go
    transport_test.go
```

**Package name.** The directory is `client/` and the package clause is
`package radarclient`. This matches the parent design
(`2026-09-18-radar-service-design.md:87, 847, 850`) and every usage example in
this document. The first draft declared `package client` while writing
`radarclient.New(...)` in its examples, which does not compile
(`undefined: radarclient`). `radarclient` is also the better identifier on its
own merits: `client` is generic enough to collide in a consumer that imports more
than one.

**Go version: `1.25`.** Stormglass is `go 1.25.0` / `toolchain go1.26.6`; DRAS is
`go 1.24.0` with no toolchain line. Targeting 1.25 therefore still moves DRAS —
by one minor version, deliberately, rather than the three `go 1.27` would have
forced. The one consequence for this design: **`errors.AsType[T]` is Go 1.26+ and
is not available**, so §5.1 uses `errors.As` with a declared variable.

### 2.1 Why the embed lives in a root package

`sites.json` stays at the repository root: `service/pyproject.toml:37-38`
force-includes it from that location into the wheel, and it was put there
specifically so a Go consumer could `go:embed` it.

**`go:embed` cannot reach a parent directory.** Measured, not assumed — a scratch
module with `//go:embed ../sites.json` inside `client/`:

```
client/sites.go:5:12: pattern ../sites.json: invalid pattern syntax
```

(`go doc embed`: "Patterns may not contain '.' or '..'".) A root package
embedding the file in its own directory, with `client` importing it, builds
clean; a separate module importing both packages resolves them with no name
collision. So:

- `package radar` at the repository root owns the embed and the site table.
- `package radarclient` imports it and re-exports `NearestSite` and
  `IsValidSite` as one-line wrappers, so §4's documented
  `radarclient.NearestSite(lat, lon)` surface holds and both parents import
  exactly one package.

Rejected: a committed `client/sites.json` copy with a CI equality check — a Tier
A DRY violation, the 163-entry table twice in one repository, kept honest only by
a check that can be skipped.

### 2.2 Module packaging consequences

Stated so they are decided rather than discovered:

- **The module zip is the whole repository** — 89 committed files, ~10 MB, of
  which `service/tests/fixtures/KATX_test.ar2v.gz` is 8.3 MB. Every `go get`
  pulls the Python service, `uv.lock`, fixtures and the viewer. Go 1.25's
  `ignore` directive does not help: ignored directories are still included in
  module zips. A nested `client/go.mod` would fix it and would put `sites.json`
  outside the module — the exact constraint §2.1 measured. **Accepted as-is.**
- **A `vX.Y.Z` tag now versions the Go module and the Python image together.**
  Tagging policy is a follow-up for the migration plan, not this design.
- **`.dockerignore` should exclude `go.mod`, `go.sum`, `*.go`, `client/` and
  `internal/`** — the build context is the repository root and none of that
  belongs in the Python image.
- **Stormglass's existing package is also named `radar`**
  (`internal/radar/proxy.go:1`). Its migration needs an import alias while both
  exist. Not this design's defect; recorded so it is not rediscovered.

---

## 3. Public surface

```go
package radarclient // import "github.com/jacaudi/radar/client"

type Config struct {
    BaseURL   string        // required; parsed at New, trailing "/" trimmed
    Timeout   time.Duration // PER ATTEMPT, not per call; zero means the 60s default
    UserAgent string        // sent when non-empty
    Transport http.RoundTripper // BASE transport; nil means the §6.3 default.
                                // Retry and otel ALWAYS wrap it.
}

func New(cfg Config) (*Client, error)

func (c *Client) PNG(ctx context.Context, site string, opts ...PNGOption) (*Scan, error)
func (c *Client) GeoJSON(ctx context.Context, site string, opts ...GeoJSONOption) (*Scan, error)

type Scan struct {
    Data     []byte   // decoded payload bytes, whatever the encoding
    Metadata Metadata // the parsed X-Radar-Metadata envelope
}
```

Usage:

```go
c, err := radarclient.New(radarclient.Config{
    BaseURL:   "http://radar:8080",
    Timeout:   60 * time.Second,
    UserAgent: "dras/1.2.3",
})

scan, err := c.PNG(ctx, "TLX",
    radarclient.WithSource(radarclient.SourceL2),
    radarclient.WithRangeKM(230),
    radarclient.WithWidth(1200),
)

scan, err := c.GeoJSON(ctx, "TLX",
    radarclient.WithProduct("N0B"),
    radarclient.WithMinDBZ(20),
)
```

### 3.1 `New` and its validation

`New` returns an error where DRAS's `renderer.New` panics on an empty `BaseURL`
(`client.go:53-55`). A panic in a library constructor takes the consumer's
process down at wiring time with a stack trace instead of a message it can log;
go-standards §4.4 asks for actionable errors. `New` fails when:

- `BaseURL` is empty — `radarclient.New: BaseURL is required`
- `BaseURL` does not `url.Parse` — `radarclient.New: parse BaseURL %q: %w`
- the parsed scheme is not `http` or `https` —
  `radarclient.New: BaseURL scheme must be http or https, got %q`

A trailing `/` is trimmed, as DRAS does (`client.go:64`).

### 3.2 `Timeout` defaults to 60 seconds, and why it is not 30

A PNG render takes **10–16 s native and ~40 s under Rosetta** (project
`CLAUDE.md`), on top of up to `RENDER_QUEUE_TIMEOUT=10` s of queue wait and a
10–20 MB Level II download. Three properties compound:

- the ported transport treats a per-attempt deadline as **retryable**
  (`transport.go:131-133`),
- the route handler is synchronous in a threadpool (`app.py:176-181`), so a
  client disconnect does **not** cancel an in-flight render,
- and there is **no render coalescing** — concurrent misses for one scan each
  render it (project `CLAUDE.md`).

At a 30 s per-attempt timeout, one slow-but-healthy render therefore becomes up
to four renders of the same scan from a single caller, each holding a worker.
60 s clears the native worst case (≈10 + 16 + download) with margin while staying
under the 120 s `--max-time` the project documents for `curl`. A zero `Timeout`
means the default, not "no timeout"; a caller who genuinely wants no per-attempt
deadline sets a very large value.

### 3.3 Two departures from §4, and one deletion

**`Scan.Data` is `[]byte` for both formats.** §4 says "`[]byte` for PNG,
`json.RawMessage` for GeoJSON". `json.RawMessage` *is* `[]byte` — one field
serves both.

**`Transport`, not `HTTPClient`.** §4 implies DRAS's `HTTPClient *http.Client`
seam. That seam is a trap: setting it silently discards the retry policy, the
otel wrapping and `Timeout`, with no signal, so a consumer injecting a client
merely to set a proxy loses retries without knowing. Taking the **base**
`http.RoundTripper` instead means retry and otel always wrap it, `httptest` still
works (`srv.Client().Transport`), and §9.3's retry test exercises the real wiring
rather than a bypass.

**`Scan.MediaType` is deleted.** It has no present consumer; it duplicates
`Metadata.Format`; it cannot come from the response `Content-Type` on the base64
path, which is `application/json` (`app.py:269-277`); so it could only ever be a
per-method constant. DRAS's adapter already hard-codes `image/png`
(`client.go:129`) and Stormglass sets its own header when proxying.

---

## 4. Options

**Functional options, in two type families.**

```go
type PNGOption     interface{ applyPNG(url.Values) }
type GeoJSONOption interface{ applyGeoJSON(url.Values) }
type Option        interface{ PNGOption; GeoJSONOption } // applies to both
```

| Kind | Options |
|---|---|
| Shared (`Option`) | `WithSource(Source)`, `WithProduct(string)`, `WithEncoding(Encoding)` |
| PNG only (`PNGOption`) | `WithWidth(int)`, `WithHeight(int)`, `WithRangeKM(float64)`, `WithCenter(lat, lon float64)` |
| GeoJSON only (`GeoJSONOption`) | `WithMinDBZ(float64)` |

```go
type Source string
const (
    SourceL2 Source = "l2"
    SourceL3 Source = "l3"
)

type Encoding string
const (
    EncodingRaw    Encoding = "raw"
    EncodingBase64 Encoding = "base64"
)
```

Both are named string types per go-standards §4.1/§4.3 and implement
`fmt.Stringer`. Neither gets custom JSON marshalling; neither appears in
serialized output. The wire is case-sensitive on `source` (`?source=L2` returns
400), which the typed constants close.

### 4.1 The mechanism: options write straight into `url.Values`

Each option's `apply` method calls `q.Set(key, value)` on the request's
`url.Values`. **A parameter is in the query string exactly when its option was
called**, because key presence in `url.Values` *is* the "was it supplied" fact —
there is no parallel struct of fields plus set-flags to keep in step.

That matters for more than tidiness. With a params struct, a tenth parameter
would touch three places: a new `WithX`, a new field and flag on a shared struct,
and a new `if set { q.Set(...) }` branch in a shared encoder — two mutable units
every parameter edits. Writing into `url.Values` makes a tenth parameter exactly
one new constructor and nothing else.

Number formatting is `strconv.FormatFloat(v, 'f', -1, 64)` for floats and
`strconv.Itoa` for ints, so `230` serializes as `230`, not `230.000000`.
`WithProduct("")` is a no-op — the service treats an empty `product` as unset
(`service.py:119`), and sending `product=` to mean "default" would be a second
way to say the same thing.

**Gap 2 closed.** `min_dbz` needs no pointer, no `sql.Null`-style wrapper and no
sentinel: omitting `WithMinDBZ` omits `min_dbz`, and the service applies its own
default. Precisely: the cache key always folds in a `min_dbz` value
(`service.py:137, 343`) — when the caller omits it, the value folded in is the
*operator's configured default*, not a floor the caller invented. That is the
property the tri-state preserves, and the first draft over-stated it as "never
keyed on a floor nobody requested".

Rejected alternatives: pointer fields are honest about tri-state but make every
optional field a pointer, and a struct mixing pointer and value fields
reintroduces the zero-value bug for the value ones; client-side defaults
duplicate `DEFAULT_WIDTH` / `DEFAULT_HEIGHT` / `DEFAULT_RANGE_KM`
(`model.py:19-23`) across a network boundary, where they go stale in silence.

### 4.2 The client does no range validation

The service enforces every bound and reports a violation as
`400 {"error":"unsupported","detail":"invalid <param>: ..."}` through its
validation handler (`app.py:72-84`):

| Parameter | Bound | Source |
|---|---|---|
| `width`, `height` | 200–4000 | `app.py:189-190` |
| `range_km` | 10–460 | `app.py:191`, `model.py:22-23` |
| `center_lat` / `center_lon` | ±90 / ±180 | `app.py:192-193` |
| `min_dbz` | −32…95 | `app.py:200`, `config.py:66-67` |
| `product` | ≤32 chars | `app.py:186` |

**The client does not duplicate these.** `WithWidth(0)` compiles, is sent, and
comes back `400 unsupported` → `ErrUnsupported` with 1 attempt. The first draft
claimed "there is no way to express that mistake here", which over-claimed: the
mechanism removes the *silent* `width=0` a zero-valued struct field would have
sent, not an explicitly wrong value. Duplicating the bounds would put five
numbers on both sides of a network boundary, which §4.1 rejects for defaults for
the same reason.

`WithProduct` is an untyped `string` because the vocabulary is **source-specific
and not a shared enum** (parent §2.3.3): `{"base_reflectivity"}` for Level II
(`level2.py:36`), `{"N0B","N0Q"}` for Level III (`level3.py:33`), matched
case-sensitively (`level3.py:68`). A Go enum would have to encode which constants
are legal with which `Source`, which the type system cannot express without a
third family of option types.

### 4.3 `center_*` in, `view` out

**`center_lat` / `center_lon` are exposed as one option.** The wire declares them
as two independent optional floats (`app.py:192-193`), and supplying one alone
succeeds — the renderer substitutes the radar's own coordinate for the missing
half (`png.py:73-74`). `WithCenter(lat, lon)` makes a half-set center
unrepresentable rather than merely discouraged.

**`WithWidth` and `WithHeight` are separate**, unlike center. The first draft
bundled them as `WithSize(w, h)`, which contradicted §4.1's own argument: the
wire defaults `width` and `height` independently (`app.py:189-190`), so a caller
wanting only `width=1200` would have had to write `WithSize(1200, 1100)` —
reproducing `DEFAULT_HEIGHT` (`model.py:20`) in the consumer, exactly the
cross-boundary duplication §4.1 forbids. Half a center is meaningless; half a
size is not.

**`view` is excluded.** It is the one parameter whose documented behavior is to
*silently ignore* what it does not recognize:

- `views.py:40-51` — "Unknown station/view combos return None rather than
  raising — the request still succeeds with the radar-centered default."
- `service.py:287-291` — an unknown combination resolves to the default, which
  the comment notes is deliberate and matches DRAS.

A typo'd preset therefore returns `200` with a correct-looking render and no
signal. No Go type can prevent that, because the valid set is a server-side
registry — and that registry holds exactly one entry, `("ATX", "metro")`
(`views.py:28-37`). This is the one place the client is deliberately narrower
than the wire; §5.4 records how a caller reaches it anyway.

### 4.4 The parameter map

| Wire parameter | In the client | How |
|---|---|---|
| `source` | yes | `WithSource` |
| `product` | yes | `WithProduct` |
| `format` | n/a | chosen by calling `PNG` or `GeoJSON` |
| `encoding` | yes | `WithEncoding`; unset means the **service's** default of `raw` (`app.py:188`) |
| `width`, `height` | yes | `WithWidth`, `WithHeight` |
| `range_km` | yes | `WithRangeKM` |
| `center_lat`, `center_lon` | yes | `WithCenter(lat, lon)` |
| `min_dbz` | yes | `WithMinDBZ` |
| `view` | **no** | §4.3 |

### 4.5 Why two option types rather than one

The service rejects a PNG-only parameter on a GeoJSON request **and** `min_dbz`
on a PNG request, both with `400 unsupported` (`service.py:200-218`, presence
detected via `app.py:42`). Parent §2.3.6 gives the reason: "Silent ignoring hides
caller bugs."

Two distinct option interfaces make that a compile error:

```
cannot use radarclient.WithRangeKM(230) (value of interface type PNGOption)
as GeoJSONOption value ... (missing method applyGeoJSON)
```

The `apply` methods are unexported, so the interfaces are sealed: a consumer
cannot implement `PNGOption` in its own package. The cost is three exported type
names and two one-line methods on each shared option. The runtime alternative —
one `Option` type, letting the service's 400 catch it — was rejected because a
deterministic caller bug should not need a network round trip to surface.

---

## 5. Errors

### 5.1 Sentinels and the structured error

```go
var (
    ErrUnknownSite  = errors.New("unknown site")
    ErrNoRecentScan = errors.New("no recent scan")
    ErrDecodeFailed = errors.New("decode failed")
    ErrUnsupported  = errors.New("unsupported")
    ErrQueueFull    = errors.New("queue full")
    ErrInternal     = errors.New("internal error")
)

type APIError struct {
    Code   string // one of errors.py:22-31's six
    Detail string // the service's short human string
    Status int    // the HTTP status it arrived with
}

// "radar: <code> (HTTP <status>): <detail>"
func (e *APIError) Error() string
func (e *APIError) Unwrap() error // the matching sentinel
```

One structured type wrapping the sentinels, per go-standards §4.4:

```go
if errors.Is(err, radarclient.ErrQueueFull) { ... }   // branch on the class

var apiErr *radarclient.APIError                       // read the detail
if errors.As(err, &apiErr) {
    log.Warn("radar rejected", "code", apiErr.Code, "detail", apiErr.Detail)
}
```

`errors.As` rather than `errors.AsType[T]` because the module targets Go 1.25
(§2).

**`Status` is not redundant with `Code`.** It looks like it should be
`STATUS_FOR_CODE[Code]`, and for every error the *service layer* raises it is.
The exception is the router: an unknown path or a wrong method is handled by
`app.py:88-105`, which passes the transport status through verbatim while
labelling the body `unsupported` — so a `POST` to a valid path arrives as `405`
with `"error":"unsupported"`, where `STATUS_FOR_CODE["unsupported"]` is 400.
`Status` is what distinguishes those.

### 5.2 Decoding order, and every non-2xx shape

**Status first. The metadata header is read only on a 2xx.** Error responses
carry **no** `X-Radar-Metadata` — `_error()` sets only `Retry-After`
(`app.py:286-294`) and the router handler sets no headers at all. Parsing the
header before branching on status would turn every 400 into a malformed-header
transport error.

On a non-2xx, in order:

1. **The body decodes as `{"error": ..., "detail": ...}` and `error` is one of
   the six** → `APIError` with that code, wrapping the matching sentinel.
2. **The body decodes but `error` is not one of the six** → `APIError` carrying
   the received `Code`, wrapping `ErrInternal`. Never a nil error, never a
   seventh sentinel invented at runtime.
3. **The body is not the envelope at all** — an ingress's HTML on a 502/503/504,
   or an empty body → `APIError{Code: "internal", Detail: "<status text>",
   Status: <status>}` wrapping `ErrInternal`. This matches what Stormglass
   already does (`proxy.go:206-210`), so cutover behavior is unchanged. The body
   is **not** echoed into `Detail`; an ingress error page is not a short human
   string.

On a 2xx with an **absent or malformed** `X-Radar-Metadata` header, or a base64
body whose `metadata` member is absent or malformed, the call fails with a
wrapped transport error — §5.3, not one of the six.

### 5.3 Errors the transport itself raises

Wrapped with `%w` and deliberately **not** mapped onto the six: a missing or
malformed metadata envelope, a body that is not valid base64 under
`encoding=base64`, a non-RFC3339 `scan_time`, and any `net/http` failure. These
are client-side or transport faults, and flattening them into `ErrInternal` would
tell a caller the service failed when it did not. A test asserts
`!errors.Is(err, ErrInternal)` for each.

**URLs are scrubbed from error text.** `*url.Error` embeds the full request URL,
and Stormglass deliberately strips the sidecar URL from every log line and error
it produces (`proxy.go:239-249`). A client that wrapped `*url.Error` verbatim
would reintroduce into both consumers exactly what one of them built a scrubber
to remove. Transport errors are wrapped as
`fmt.Errorf("radar %s %s: %w", method, path, scrubbed)`, where `scrubbed`
replaces the URL with the path.

**The client logs nothing.** go-standards §7 forbids package-level loggers in
library code; the ported transport's `slog.Debug` line (`transport.go:161-173`),
which also embeds the request URL, is **deleted** rather than replaced by a
`Logger` field the surface does not otherwise need.

### 5.4 Site validation, and reaching what the client does not expose

`IsValidSite` runs **before any request is built**. It is §4's SSRF allowlist
guard: an unknown site returns `ErrUnknownSite` locally with zero round trips,
mirroring the service's own ordering (`service.py:117` resolves the site before
any S3 call). The **normalized** form is what goes into the path, and it is
`url.PathEscape`d.

A caller who needs `view`, or a parameter added after this client ships, can
build the request directly with `net/http` against the same `BaseURL`; the wire
contract is public and frozen. The client is not the only way to reach the
service.

---

## 6. Retry transport

### 6.1 A port and a restructure, not a `shouldRetry` swap

§4 says the client "carries DRAS's retry transport". That code is
`dras/internal/httpretry` (`transport.go`, 271 lines; `transport_test.go`, 380
lines) — an `internal` package, unimportable by construction. It is **ported**
into `internal/httpretry` here: it is already modern Go (`math/rand/v2`,
`rand.Int64N`), and it already handles integer `Retry-After`, full-jitter
backoff, body draining, per-attempt timeouts and cancel-on-close. go-standards §1
prefers a little copy to a little dependency, and keeping it as its own package
keeps it diffable against DRAS.

**The edit is structural, and this design says so because a plan author would
otherwise transcribe "replace `shouldRetry`" and get stuck.** The existing
`Transport` supports one global `MaxAttempts` (`transport.go:32-34`, defaulted at
`81-84`, the loop bound at `110`, `isLast` at `144`). `shouldRetry`
(`transport.go:223-244`) is boolean. A per-status budget cannot be expressed by
swapping a boolean predicate: the loop bound and the terminal condition must both
read the table's number. Concretely:

- `shouldRetry(resp, err) bool` becomes `attemptsFor(resp, err) int`.
- The `MaxAttempts` field is **removed**; the table is the only source of the
  count. It is a package-level table in `internal/httpretry`, not injected —
  there is one policy and one caller.
- The `for` header and `isLast` read `attemptsFor` for the response just
  received.
- The now-unreachable trailing `return` is dropped.

A verbatim port plus these edits is roughly five hunks / ~56 diff lines.

**Two of DRAS's ten tests must be rewritten, not extended.**
`TestRoundTrip_RetriesOn5xxThenSucceeds` and
`TestRoundTrip_GivesUpAfterMaxAttempts` both encode the stock policy this design
deliberately abandons, and both fail against the ported code. The other eight
port unchanged.

**Port hygiene** under go-standards §8.5's linter set: `rand.Int64N`
(`transport.go:269`) needs a justified `//nolint:gosec // G404: jitter, not
crypto`, and the `slog.Debug` line is deleted (§5.3).

### 6.2 The policy table

DRAS's stock `shouldRetry` retries 408, 429, 500, 502, 503 **and 504**
(`transport.go:234-241`), which is wrong for this service in two places.

| Status | Service code | Attempts | Why |
|---|---|---|---|
| 400 | `unknown_site`, `unsupported` | 1 | Deterministic |
| 404 | `no_recent_scan` | 1 | The reason parent §6 moved it off 503 |
| 502 | `decode_failed` | 1 | Deterministic within the discovery TTL — `DISCOVERY_TTL_SECONDS=30` pins the same `ScanRef`, so an immediate retry replays the same failing bytes |
| 503 | `queue_full` | 2 | 4 attempts against `RENDER_QUEUE_TIMEOUT=10` is 4×10 + 3×2 ≈ 46 s, defeating parent §2.5's fail-fast |
| 500 | `internal` | 4 | See the caveat below |
| 408, 429 | — | 4 | Transient; stock policy |
| network error | — | 4 | Transient; stock policy, **except** `http.ErrSchemeMismatch`, which stays excluded as in `transport.go:229` — it is deterministic |
| **504** | — | **1** | See below |
| **anything else** | — | **1** | The default row |

**Three rules a plan author must not have to invent:**

1. **The default row.** Any status not named above gets 1 attempt. 3xx, 401, 403,
   501 and 505 are all deterministic from this client's point of view.
2. **504 is dropped from the stock retryable set**, deliberately. An ingress
   emits it when its upstream timeout is shorter than a 10–16 s render, and
   retrying re-renders a scan that is very likely still rendering. This is the
   one behavioral departure from DRAS's stock list other than 502/503, and it is
   a decision, not an oversight.
3. **Mixed sequences use the budget of the response that just arrived.** After
   attempt `n` with response `r`, retry iff `n < attemptsFor(r)`. This is what
   the loop gives for free, and it is conservative on 503: a 503 at attempt ≥ 2
   always terminates. Measured consequences: `[503,500,500,…]` → 4 attempts;
   `[500,503,…]` → 2; `[500,500,503]` → 3. Without this sentence the counts are
   order-dependent and §9.3's homogeneous rows cannot catch a wrong choice.

**The table is keyed on status alone**, so the transport needs no body parsing.
Note the arithmetic, because it is easy to state wrongly: the six codes in
`errors.py:22-31` map onto **five** distinct statuses, not six — `unknown_site`
and `unsupported` both return 400. That collision is harmless *for the attempt
count only*, since both are deterministic and both get 1. The code itself is
recovered from the response body for `APIError.Code` and the sentinel (§5.1); the
transport never needs it.

**Two known imprecisions, stated rather than hidden:**

- **`500 internal` is not uniformly transient.** The first draft justified 4
  attempts as "genuinely transient", which is false. `internal` also covers
  deterministic failures: a rendered payload over `MAX_PAYLOAD_BYTES`
  (`service.py:161-163`, "Reject rather than truncate, and never cache it"), any
  non-`ServiceError` exception in the PNG renderer, and an unparseable Level II
  volume stamp. For those, 4 attempts cost 4 × (S3 GET + decode + render) and 4
  queue slots — the exact cost this table uses to justify 1 attempt for 502. The
  count stays at 4 because parent §4 settled it and because genuinely transient
  S3 and render-resource failures share the code; a status-only transport cannot
  separate them without body sniffing. This is a cost accepted with open eyes,
  not a claim that the cost is absent.
- **A 503 from an ingress or proxy is not `queue_full`**, and gets 2 attempts
  rather than 4. That is the conservative direction, and the alternative couples
  the transport to the envelope for no gain.

`Retry-After` is honored as **integer seconds only**, matching
`transport.go:250-259`, which uses `strconv.Atoi` and does not parse the
HTTP-date form. The service sends `Retry-After: 2` on `queue_full`
(`app.py:46`), an integer.

### 6.3 Transport stack

```
otelhttp.NewTransport( httpretry.New( base ) )
```

`otelhttp` on the **outside**, per §4. Verified with a real exporter against a
handler that failed twice: the server saw 3 attempts, all three carried an
identical `traceparent`, and exactly one client span was produced. Stormglass
runs a collector and gets end-to-end traces on cutover; DRAS pays only the
dependency.

**`base` is not `http.DefaultTransport`.** That fails go-standards §15.1 — no
`ResponseHeaderTimeout`, a TLS floor of 1.2, and a connection pool shared with
every other `DefaultClient` user in the consumer's process. The default base is
`http.DefaultTransport.(*http.Transport).Clone()` with
`TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13}`. When
`cfg.Transport` is non-nil it is the base instead, and retry and otel still wrap
it.

`cfg.Timeout` is applied as `httpretry.Transport.PerAttemptTimeout`, and
`http.Client.Timeout` is left at zero — a single deadline shared across retries
lets one slow attempt starve the whole budget. DRAS's existing reasoning
(`client.go:49-52`), carried forward.

---

## 7. Metadata

`Metadata` mirrors `model.py:152-170`'s `to_dict()` — thirteen fields:

| JSON | Go |
|---|---|
| `site`, `icao`, `source`, `product`, `requested_product`, `format`, `service_version` | `string` |
| `scan_time` | `time.Time`, parsed as RFC3339 |
| `elevation_deg`, `data_age_seconds` | `float64` |
| `vcp` | `int` |
| `bbox` | `[]float64`, nil when the JSON value is `null` |
| `complete` | `bool` |

Decoded from the `X-Radar-Metadata` header on the raw path and from the
`metadata` member on the base64 path — one decoder, two call sites, since
`app.py:273` serializes the same `to_dict()` into both.

**Unknown fields are ignored**, i.e. plain `encoding/json` without
`DisallowUnknownFields`. Parent §3.1 relies on this ("Go ignores unknown fields
either way"); a fourteenth field added to the envelope must not break every
deployed client.

`iso_z()` (`model.py:90-105`) raises on a naive datetime and emits
`astimezone(UTC)` with a `Z` suffix, so `time.RFC3339` parses it and the result is
already UTC. **A parse failure is an error, not a fallback to `time.Now()`** —
DRAS tolerates one today (`client.go:113-120`) because its renderer's format was
not guaranteed; here it is.

**`product` and `requested_product` can differ, and a caller must not assume
otherwise.** Level III serves N0Q when N0B is absent (`level3.py:74-76`); the
envelope then carries `product: "N0Q"` with `requested_product: "N0B"`. A caller
that does `WithProduct("N0B")` and then tests `Metadata.Product == "N0B"` is
wrong with no signal from the wire. `RequestedProduct` echoes what was asked;
`Product` is what was served.

`bbox` describes the *data*, not the rendered view: `WithCenter` and `WithRangeKM`
change a PNG's framing and do not change `bbox` (parent §3.1). It is `null` on
both formats when no gate is finite and above the floor, so nil is a normal
value, not a decode failure.

---

## 8. Sites

```go
func NearestSite(lat, lon float64) (code string, distanceKM float64)
func IsValidSite(code string) bool
```

Both live in `package radar` and are re-exported from `radarclient`.

**`NearestSite` returns the 3-char `code`**, not the 4-char ICAO — the return is
named `code` and it matches `Metadata.Site`. Either form is accepted as *input*
everywhere (`sites.py:71-79`), so a caller may feed the result straight back to
`PNG`/`GeoJSON`. It is a haversine sweep over the 163 embedded entries with
`_EARTH_RADIUS_KM = 6371.0` (`sites.py:19`), and **ties break on table order**
with a strict `<`, exactly as `sites.py:87-96` does, so the two implementations
agree on a tie rather than merely on the common case.

**`IsValidSite` mirrors `sites.py:71-79` exactly**: either identifier form,
case-insensitive, normalized as `strings.ToUpper(strings.TrimSpace(v))`; empty
and whitespace-only are invalid.

The 16 sites with non-`K` ICAOs must round-trip under both forms. Enumerated,
because the first draft wrote "`PA*`, `PH*`, `PGUA`, `TJUA`", which is only 13:

```
PABC PACG PAEC PAHG PAIH PAKC PAPD PGUA
PHKI PHKM PHMO PHWA RKJK RKSG RODN TJUA
```

(The parent design is inconsistent here too — §2.7 says 13 and §9 says 14. The
count in `sites.json` is 16.)

**A malformed or empty `sites.json` panics, and that is deliberate.** The table is
parsed once via `sync.OnceValue`. `IsValidSite(string) bool` and
`NearestSite(float64, float64) (string, float64)` have no error channel, so a
load failure can only be a panic or silence, and silence is what the Python
counterpart explicitly refuses (`sites.py:57-58` raises
`ValueError("sites.json is empty")`). Because the file is **compile-time embedded
content**, the panic is unreachable for any consumer of a build that passed its
own tests — so §9.5 pairs it with a package test that loads the table and asserts
163 entries, mirroring `test_sites.py`. Note that `sync.OnceValue` re-panics on
every subsequent call, which is the correct behavior here.

---

## 9. Testing

`httptest`-driven for §9.1–§9.5, per parent §9. §9.6 adds the one thing a fixture
cannot prove.

### 9.1 Both encodings

`encoding=raw` reads the header and the body; `encoding=base64` reads the JSON
envelope. `Scan.Data` is byte-identical across the two for the same payload — the
assertion that `Encoding` really is only a transport detail.

### 9.2 Every error shape

One test per code in `errors.py`, asserting both `errors.Is` against the sentinel
and the `APIError` fields. Plus each branch of §5.2: an unrecognized code; a
non-envelope body; an empty body; a router 405 carrying `unsupported` at a status
that is not 400. Plus each §5.3 transport fault, asserting
`!errors.Is(err, ErrInternal)`.

### 9.3 The retry table

A counting handler asserts the exact attempt count for every row of §6.2 —
including the default row and 504 — plus the three mixed sequences named there.

**It runs through the real stack**, with `cfg.Transport` left nil, so the test
covers `New` actually wiring the table rather than `internal/httpretry` in
isolation. To keep it fast, the handler sends `Retry-After: 0`, which the ported
`backoffFor` honors as a zero wait for any status (`transport.go:250-259`);
without it a 4-attempt row costs ~3 s at DRAS's default backoff.

This is the regression test against inheriting DRAS's stock `shouldRetry`.

### 9.4 Option wiring

Each `WithX` appears in the query string when called and is **absent** when not —
the direct test of §4.1, with `min_dbz` as the named case and `WithMinDBZ(0)`
asserting that an explicit zero is sent. Plus `WithProduct("")` being a no-op,
and float formatting (`230`, not `230.000000`).

### 9.5 Sites, and the negative-compile check

`NearestSite` against known coordinates plus a constructed tie; `IsValidSite`
across both identifier forms, casing, surrounding whitespace, the empty string,
and all 16 non-`K` ICAOs. One test loads the embedded table and asserts 163
entries, which is what makes §8's panic unreachable.

**The compile-error guarantee is checked by driving `go vet` at a package that
must not compile.** The obvious approaches do not work, and were measured:
`go vet ./...` skips `testdata` entirely; a build-tagged file inside the client
package makes `go test -tags` report `[build failed]` for the whole package; an
example file that fails to compile breaks every command. What works:

```go
out, err := exec.Command("go", "vet", "./testdata/badopts").CombinedOutput()
// assert err != nil and bytes.Contains(out, []byte("missing method applyGeoJSON"))
```

with `client/testdata/badopts/` holding a package that calls
`c.GeoJSON(ctx, "TLX", radarclient.WithRangeKM(230))`.

### 9.6 Integration, against the running container

A `//go:build integration` test wired into `task smoke` as `smoke:client`, run
against the container that step already starts.

The project's standing rule is that a green unit suite has never proven a render
works, and every rendering defect this service has had shipped with the whole
suite green. The client's equivalent failure modes are exactly the ones a fixture
cannot show: real header-name casing through a real ASGI stack, the real
`Content-Type` on each encoding, the real base64 envelope, a real `Retry-After`.
It asserts: a PNG comes back with a decodable `X-Radar-Metadata` and non-empty
`Data`; a GeoJSON body parses as a `FeatureCollection`; the same scan through
`EncodingBase64` yields byte-identical `Data`; and an error path returns a code
from the closed set.

### 9.7 Coverage of the rest of §3–§8

Cheap tests, listed so §9 does not leave §3–§8's promises unchecked: `New` rejects
an empty, unparseable and wrong-scheme `BaseURL` and trims a trailing slash;
`Timeout` zero yields the 60 s default, `PerAttemptTimeout` carries it, and
`http.Client.Timeout` stays zero; `UserAgent` is sent only when non-empty;
`IsValidSite` short-circuits with **zero** requests (a counting handler);
`cfg.Transport` is wrapped rather than bypassed; `bbox: null` decodes to nil; a
non-RFC3339 `scan_time` is an error; `product` differing from
`requested_product` survives decoding.

### 9.8 Contract test

One fixture, `service/tests/fixtures/metadata_envelope.json`, **committed, with
Python as the source of truth**:

- a Python test builds a `Metadata` from a known `DecodedScan`, calls `to_dict()`
  and asserts it equals the fixture — so a field added, removed or renamed in
  `model.py` fails the Python suite;
- a Go test decodes the same file into `Metadata` and asserts every field.

Committing it rather than generating it at test time keeps `test:go` independent
of `test:py` having run, which §10's split does not order. No Python test emits a
JSON fixture today, so both halves are new.

---

## 10. Repository integration

`taskfile.yml` today runs every task with `dir: "{{.SERVICE_DIR}}"`. Go must run
at the repository root, where `go.mod` lives, and a task has one `dir` — so each
gate splits into two leaves and an aggregate:

| Task | Composition |
|---|---|
| `test` | aggregate: `test:py` then `test:go` |
| `test:py` | `dir: service/`, `uv run pytest -v` (today's `test`) |
| `test:go` | repo root, `go test` over the explicit package list below |
| `lint` | aggregate: `lint:py` then `lint:go` |
| `lint:py` | `dir: service/`, today's `lint` |
| `lint:go` | repo root, `go vet` over the package list, then `golangci-lint run` |
| `fmt` | aggregate: `fmt:py` then `fmt:go` |
| `fmt:go` | repo root, `goimports -w` over the package list (`goimports` subsumes `gofmt`) |
| `sync` | gains `go mod download` |
| `smoke` | gains `smoke:client` (§9.6) after the existing checks |

**The package list is explicit — `. ./client/... ./internal/...` — not `./...`.**
`task smoke` runs `npm install` under `tools/viewer/`, and the Go tool walks
`node_modules/` from the repository root. Playwright ships no `.go` files today,
so this is a walk cost and a latent hazard rather than a failure, but naming the
packages removes both.

`.golangci.yml` at the repository root enables go-standards §8.5's minimum set:
`govet`, `errcheck`, `staticcheck`, `gosec`, `unused`, `gocritic`. That set is
what makes `lint:go` a gate rather than a formality. `go.sum` is committed
alongside `go.mod`.

`task test` and `task lint` remain the merge gate and must be clean across both
languages.

---

## 11. What this design does not resolve

**There is no `origin` remote.** `git remote get-url origin` returns
`error: No such remote 'origin'`. Precisely what that blocks — the first draft
overstated it:

- **Blocked:** `go get` of a published version; `ghcr.io/jacaudi/radar`; parent
  §10 Phase 1's "CI green, image published", and every migration phase after it.
- **Not blocked:** both parents compiling and testing against this client
  *today*, via a `replace github.com/jacaudi/radar => ../radar` directive or a
  `go.work`. That is the strongest proof available before publication — the real
  adapters, compiled — and the first draft wrongly said it was unavailable.
- **Not blocked:** building and proving the client itself. §9.1–§9.5 are
  `httptest`-driven; §9.6 needs the local container, which `task smoke` already
  builds.

**One network dependency that is not a remote:** `go mod tidy` must reach the
module proxy once to resolve `otelhttp` and its transitive tree. An unattended
run needs that, and `go.sum` is committed afterwards.

**Integration for the client branch is a local merge**, not a PR.

**Deliberately out of scope**, from parent §12 and this milestone: the client does
not archive, does not cache, exposes no `/ready` or `/metrics` helpers, and ships
no `image.Source` adapter — that is a DRAS concept and DRAS keeps its own thin
adapter locally (parent §4).

**Carried forward as follow-ups**, not decided here: the module-zip size and the
shared-tag policy (§2.2), the `.dockerignore` additions (§2.2), and Stormglass's
`package radar` import-alias collision (§2.2).
