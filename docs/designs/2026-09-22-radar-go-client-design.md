# radar Go client — design

**Status:** approved 2026-09-22
**Spec it refines:** `docs/designs/2026-09-18-radar-service-design.md` §4 (the Go
client), §6 (the error model), §9 (the test plan), §10 (migration)
**Module:** `github.com/jacaudi/radar`, package `github.com/jacaudi/radar/client`
(`radarclient`)

---

## 1. Why this document exists

The service design specifies the Go client in §4 in unusual detail: a surface,
a sentinel set, a per-code retry table. It was written on 2026-09-18, before M1
and M2 shipped. Three gaps opened between then and now, and each one is a
decision §4 cannot make for us:

1. **§4's option structs are stale.** They show
   `PNGOptions{Source, RangeKM, Width, Height}` and
   `GeoJSONOptions{Source, Product}`. Four more parameters shipped afterwards:
   `center_lat`, `center_lon`, `view`, `min_dbz`.
2. **`min_dbz` is tri-state and a Go struct field cannot express it.** On the
   wire, absence means "the caller did not ask" — the service supplies its own
   default so a cached payload is never keyed on a floor nobody requested
   (`app.py:195-200`, `service.py:44-47`). A `float64` zero value cannot
   distinguish that from `min_dbz=0`.
3. **Whether `view` and `center_*` belong in the client at all** was never
   asked.

§4's *settled* decisions are carried forward unchanged and are not relitigated
here: the six error codes map onto the six sentinels; `Encoding` is a transport
detail the client decodes transparently; the client holds no cache; and §4's
per-code retry table deliberately narrows DRAS's stock policy.

### 1.1 The measurement that reframed all three gaps

**Neither consumer sends a single render option today.**

| Consumer | Request it makes now |
|---|---|
| DRAS | `GET /render/{station}` — no query parameters at all (`dras/internal/renderer/client.go:72`) |
| Stormglass | `GET /radar?site=&product=` — those two only (`stormglass/internal/radar/proxy.go:181`) |

So every one of the eleven live query parameters in `app.py:184-200` is new
surface for both consumers. There is no present caller for `width`, `height`,
`range_km`, `center_lat`, `center_lon`, `view`, or `min_dbz`. That fact is what
makes the option *mechanism* the load-bearing decision and the option *list* a
consequence of it: with a mechanism where every addition is additive, "which
parameters to expose" stops being an irreversible API-shape commitment.

---

## 2. Module layout

```
radar/
  go.mod                  module github.com/jacaudi/radar   (go 1.27)
  sites.json              UNMOVED — service/pyproject.toml force-includes it from here
  sites.go                package radar — //go:embed sites.json, the site table,
                          NearestSite, IsValidSite
  client/                 package client ("radarclient")
    client.go             Config, New, PNG, GeoJSON, Scan
    options.go            PNGOption / GeoJSONOption / Option and every WithX
    errors.go             the six sentinels and APIError
    metadata.go           X-Radar-Metadata decoding
    sites.go              one-line re-exports of radar.NearestSite / radar.IsValidSite
  internal/httpretry/     ported from dras; shouldRetry replaced by §4's table
    transport.go
    transport_test.go
```

### 2.1 Why the embed lives in a root package

`sites.json` stays at the repository root: `service/pyproject.toml`
force-includes it from that location into the wheel, and it was put there
specifically so a Go consumer could `go:embed` it.

**`go:embed` cannot reach a parent directory.** This was measured, not assumed.
A scratch module with `//go:embed ../sites.json` inside `client/`:

```
client/sites.go:5:12: pattern ../sites.json: invalid pattern syntax
```

A root package embedding the file in its own directory, with `client` importing
it, builds clean. So:

- `package radar` at the repository root owns the embed and the site table.
- `package client` imports it and re-exports `NearestSite` and `IsValidSite` as
  one-line wrappers, so §4's documented `radarclient.NearestSite(lat, lon)` and
  `radarclient.IsValidSite(code)` surface holds unchanged and both parents
  import exactly one package.

The rejected alternative was a committed `client/sites.json` copy with a CI
equality check. That is a Tier A DRY violation — an external contract
duplicated, kept honest only by a check that can be skipped — and the
163-entry table would exist twice in one repository.

---

## 3. Public surface

```go
package client // import "github.com/jacaudi/radar/client"

type Config struct {
    BaseURL    string        // required
    Timeout    time.Duration // PER ATTEMPT, not per call; default 30s
    UserAgent  string        // sent on every request when non-empty
    HTTPClient *http.Client  // test injection; when set, the retry and otel
                             // wrapping below is NOT applied
}

func New(cfg Config) (*Client, error)

func (c *Client) PNG(ctx context.Context, site string, opts ...PNGOption) (*Scan, error)
func (c *Client) GeoJSON(ctx context.Context, site string, opts ...GeoJSONOption) (*Scan, error)

type Scan struct {
    Data      []byte   // decoded payload bytes, whatever the encoding
    Metadata  Metadata // the parsed X-Radar-Metadata envelope
    MediaType string   // "image/png" or "application/geo+json"
}
```

Usage:

```go
c, err := radarclient.New(radarclient.Config{
    BaseURL:   "http://radar:8080",
    Timeout:   30 * time.Second,
    UserAgent: "dras/1.2.3",
})

scan, err := c.PNG(ctx, "TLX",
    radarclient.WithSource(radarclient.SourceL2),
    radarclient.WithRangeKM(230),
    radarclient.WithSize(1200, 1200),
)

scan, err := c.GeoJSON(ctx, "TLX",
    radarclient.WithProduct("N0B"),
    radarclient.WithMinDBZ(20),
)
```

### 3.1 Two deliberate departures from §4

**`New` returns an error where DRAS's `renderer.New` panics.** DRAS panics on an
empty `BaseURL` (`client.go:53-55`) on the theory that it is a wiring-time
programmer error. That is defensible inside one binary and wrong for a module
two repositories import: a panic in a library constructor takes the consumer's
process down at startup with a stack trace instead of a message it can log and
act on. go-standards §4.4 asks for actionable errors; `New` returns
`fmt.Errorf("radarclient.New: BaseURL is required")`.

**`Scan.Data` is `[]byte` for both formats.** §4 says "`[]byte` for PNG,
`json.RawMessage` for GeoJSON". `json.RawMessage` *is* `[]byte` — one field
serves both, and a GeoJSON caller that wants the named type converts at zero
cost. Two fields, or a format-dependent type, would make every caller branch on
something the method it called already determined.

---

## 4. Options — the mechanism, and the three gaps it closes

**Functional options, in two type families.**

```go
type PNGOption     interface{ applyPNG(*pngParams) }
type GeoJSONOption interface{ applyGeoJSON(*geoParams) }
type Option        interface{ PNGOption; GeoJSONOption } // applies to both
```

| Kind | Options |
|---|---|
| Shared (`Option`) | `WithSource(Source)`, `WithProduct(string)`, `WithEncoding(Encoding)` |
| PNG only (`PNGOption`) | `WithSize(w, h int)`, `WithRangeKM(float64)`, `WithCenter(lat, lon float64)` |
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

Both are named string types per go-standards §4.1/§4.3, and both implement
`fmt.Stringer`. Neither gets custom JSON marshalling; neither appears in
serialized output.

### 4.1 Gap 2 closed: "not supplied" is the absence of a call

Each `WithX` sets a field on an internal params struct *and* records that it was
set. A parameter appears in the query string only when its option was called.
`min_dbz` needs no pointer, no `sql.Null`-style wrapper and no sentinel value:
omitting `WithMinDBZ` omits `min_dbz`, the service supplies its own default, and
the cache is never keyed on a floor nobody asked for — which is exactly the
property `app.py:195-200` and `service.py:44-47` exist to preserve.

The same mechanism removes a bug the struct form would have shipped silently:
`PNGOptions{Source: SourceL2}` sends `width=0`, which the service rejects with
`400 unsupported` (`app.py:189`, `ge=200`). There is no way to express that
mistake here.

Rejected alternatives: pointer fields (`MinDBZ *float64`) are honest about
tri-state but make every optional field a pointer, and a struct mixing pointer
and value fields reintroduces the zero-value bug for the value ones;
client-side defaults duplicate the service's `DEFAULT_WIDTH` / `DEFAULT_HEIGHT`
/ `DEFAULT_RANGE_KM` across a network boundary, where they go stale in silence.

### 4.2 Gap 3 closed: `center_*` in, `view` out

**`center_lat` / `center_lon` are exposed, as one option.** `WithCenter(lat, lon)`
takes the pair. The wire accepts either alone — `app.py:187-188` declares them as
two independent optional floats — and a center with one coordinate is
meaningless. Taking the pair makes a half-set center unrepresentable rather than
merely discouraged.

**`view` is excluded.** It is the one parameter whose documented behavior is to
*silently ignore* what it does not recognize:

- `views.py:40-48` — "Unknown station/view combos return None rather than
  raising — the request still succeeds with the radar-centered default."
- `service.py:287-291` — an unknown combination resolves to the default, and the
  design notes this is deliberate, matching DRAS.

A typo'd preset therefore returns `200` with a correct-looking render and no
signal anywhere. No Go type can prevent that, because the set of valid values is
a server-side registry — and that registry holds exactly one entry today,
`("ATX", "metro")` (`views.py:29-37`). Shipping a client option whose only failure mode is silence,
for one preset, is not worth it. This is the one place where the client is
deliberately narrower than the wire; §5.2 records how a caller reaches it
anyway.

### 4.3 Gap 1 closed: nine of eleven parameters

| Wire parameter (`app.py`) | In the client | How |
|---|---|---|
| `source` | yes | `WithSource` |
| `product` | yes | `WithProduct` |
| `format` | n/a | chosen by calling `PNG` or `GeoJSON` |
| `encoding` | yes | `WithEncoding`; defaults to `raw` |
| `width`, `height` | yes | `WithSize(w, h)` |
| `range_km` | yes | `WithRangeKM` |
| `center_lat`, `center_lon` | yes | `WithCenter(lat, lon)` |
| `min_dbz` | yes | `WithMinDBZ` |
| `view` | **no** | §4.2 |

`format` is not an option because the method determines it; an option that
contradicted the method would be a second, weaker way to say the same thing.

### 4.4 Why two option types rather than one

The service returns `400 unsupported` for a PNG-only parameter on a GeoJSON
request, and for `min_dbz` on a PNG request — both directions
(`service.py:201-218`, `app.py:42`). §2.3.6 of the service design states the
reason: "Silent ignoring hides caller bugs."

Two distinct option interfaces make that class of bug a compile error:

```go
c.GeoJSON(ctx, "TLX", radarclient.WithRangeKM(230))
// cannot use WithRangeKM(230) as GeoJSONOption value
```

This is the loudest available version of §2.3.6, and it follows go-standards §1
("make invalid states unrepresentable"). The cost is three exported type names
instead of one, and two one-line `apply` methods on each shared option. The
runtime alternative — one `Option` type, with the service's existing `400
unsupported` catching the mismatch — was rejected because a deterministic caller
bug should not need a network round trip to surface.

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
    Code   string // one of errors.py's six
    Detail string // the service's short human string
    Status int    // the HTTP status it arrived with
}

func (e *APIError) Error() string { ... }
func (e *APIError) Unwrap() error { ... } // the matching sentinel
```

One structured type wrapping the sentinels, per go-standards §4.4, so a caller
gets both:

```go
if errors.Is(err, radarclient.ErrQueueFull) { ... }          // branch on the class
if e, ok := errors.AsType[*radarclient.APIError](err); ok {  // read the detail
    log.Warn("radar rejected", "code", e.Code, "detail", e.Detail)
}
```

`errors.AsType` is Go 1.26+ and the module targets 1.27.

The code→sentinel map is the closed set from `errors.py` and nothing else. **An
unrecognized `error` value in a response body maps to `ErrInternal`**, never to
a nil error and never to a seventh sentinel invented at runtime: a service that
grew a code this client does not know is a service the client cannot reason
about, and `ErrInternal` is the honest answer.

### 5.2 Errors the transport itself raises

Wrapped with `%w` and *not* mapped onto the six: a malformed `X-Radar-Metadata`
header, a body that is not valid base64 under `encoding=base64`, a non-RFC3339
`scan_time`, and any `net/http` failure. These are client-side or transport
faults, and flattening them into `ErrInternal` would tell a caller the service
failed when it did not.

**`IsValidSite` is checked before any request is built.** It is §4's SSRF
allowlist guard: an unknown site returns `ErrUnknownSite` locally, without a
round trip, matching the service's own ordering (`service.py` resolves the site
before any S3 call).

**Reaching a parameter the client does not expose.** A caller who needs `view`
— or a parameter added to the service after this client ships — can construct
the request directly with `net/http` against the same `BaseURL`; the wire
contract is public and frozen. The client is not the only way to reach the
service, and it does not pretend to be.

---

## 6. Retry transport

### 6.1 Ported, not imported

§4 says the client "carries DRAS's retry transport". That code is
`dras/internal/httpretry` (271 lines plus 158 lines of tests) — an `internal`
package, so it is unimportable by construction. It is **ported** into
`internal/httpretry` here: it is already modern Go (`rand.Int64N`), it already
handles integer `Retry-After`, full-jitter backoff, body draining, per-attempt
timeouts and cancel-on-close, and go-standards §1 prefers a little copy to a
little dependency. A third-party retry library was rejected because the custom
policy below has to be written either way, and it would put a public dependency
on a module both parents import.

Its tests port with it, and are extended with the table in §6.2.

### 6.2 `shouldRetry` is replaced by §4's table

DRAS's stock `shouldRetry` retries 502 and 503, which §4 shows is wrong for this
service in two places. The replacement is a status→attempts table:

| Status | Service code (§6) | Attempts | Why |
|---|---|---|---|
| 400 | `unknown_site`, `unsupported` | 1 | Deterministic |
| 404 | `no_recent_scan` | 1 | The reason §6 moved it off 503 |
| 502 | `decode_failed` | 1 | Deterministic. Retrying costs a LIST + a 10–20 MB GET + a decode guaranteed to fail |
| 503 | `queue_full` | 2 | 4 attempts against `RENDER_QUEUE_TIMEOUT=10` is ≈46 s, defeating §2.5's fail-fast |
| 500 | `internal` | 4 | Genuinely transient |
| 408, 429 | — | 4 | Transient; stock policy |
| network error | — | 4 | Transient; stock policy |

**The table is expressible on status alone**, which is why the transport needs
no body parsing to decide a retry. Note the arithmetic, because it is easy to
state wrongly: the six codes in `errors.py` map onto **five** distinct statuses,
not six — `unknown_site` and `unsupported` both return 400. That single
collision is harmless *for retry purposes only*, because both are deterministic
and both get 1 attempt, so status is a sufficient key for the attempt count even
though it is not sufficient to recover the code. The code itself is recovered
from the response body's `error` field for `APIError.Code` and the sentinel
(§5.1); the transport never needs it.

Known imprecision, stated rather than hidden: a `503` from an ingress or proxy
in front of the service is not `queue_full`, and gets 2 attempts rather than 4.
That is the conservative direction — fewer attempts against a saturated
path — and the alternative (parsing the error body before deciding) couples the
transport to the envelope for no gain.

`Retry-After` is honored as **integer seconds only**, matching
`httpretry/transport.go:247-260`, which does not parse the HTTP-date form. The
service sends `Retry-After: 2` on `queue_full` (`app.py:46`), an integer.

### 6.3 Transport stack

```
otelhttp.NewTransport( httpretry.New( http.DefaultTransport ) )
```

`otelhttp` on the **outside**, per §4. One span covers the whole logical call
rather than one per attempt, and `traceparent` is injected once and reused
across retries — which is what a server-side trace should show. It is a no-op
when the consumer has configured no `TracerProvider`: Stormglass already runs a
collector and gets end-to-end traces on cutover; DRAS, which does not, pays
nothing but the dependency.

`cfg.Timeout` is applied as `httpretry.Transport.PerAttemptTimeout`, and
`http.Client.Timeout` is left at zero — a single deadline shared across retries
lets one slow attempt starve the whole budget. This is DRAS's existing reasoning
(`renderer/client.go:49-52`), carried forward.

When `cfg.HTTPClient` is set, it is used verbatim and none of this wrapping is
applied. That is the `httptest` seam §9 depends on, and it means a caller who
supplies their own client owns their own retry policy.

---

## 7. Metadata

`Metadata` mirrors `model.py:Metadata.to_dict()` field for field — thirteen
fields, no more:

| JSON | Go |
|---|---|
| `site`, `icao`, `source`, `product`, `requested_product`, `format`, `service_version` | `string` |
| `scan_time` | `time.Time`, parsed as RFC3339 |
| `elevation_deg`, `data_age_seconds` | `float64` |
| `vcp` | `int` |
| `bbox` | `[]float64`, nil when the JSON value is `null` |
| `complete` | `bool` |

Decoded from the `X-Radar-Metadata` header on the raw path and from the
`metadata` member on the base64 path. `iso_z()` guarantees the `Z` suffix and
guarantees UTC (`model.py:90-112`), so `time.RFC3339` parses it and the result
is already UTC. A parse failure is an error, not a fallback to `time.Now()` —
DRAS tolerates one today (`client.go:116-120`) because its renderer's format was
not guaranteed; here it is.

`bbox` describes the *data*, not the rendered view: `WithCenter` and
`WithRangeKM` change a PNG's framing and do not change `bbox` (§3.1 of the
service design).

---

## 8. Sites

```go
func NearestSite(lat, lon float64) (code string, distanceKM float64)
func IsValidSite(code string) bool
```

Both live in `package radar` and are re-exported from `client`.

`NearestSite` is a haversine sweep over the 163 embedded entries with
`_EARTH_RADIUS_KM = 6371.0`, matching `sites.py:19`. Only relative ordering
decides the winner, so the constant does not affect which site is returned; it
is matched anyway so the reported distance agrees between the two
implementations.

`IsValidSite` mirrors `sites.py:resolve()` exactly: either identifier form
(3-char code or 4-char ICAO), case-insensitive, normalized as
`strings.ToUpper(strings.TrimSpace(v))`, and an empty string is invalid. The
16 sites with non-`K` prefixes (`PA*`, `PH*`, `PGUA`, `TJUA`) must round-trip
under both forms.

The table is parsed once, lazily, via `sync.OnceValue`. An empty or malformed
`sites.json` is a load failure surfaced on first use, not a silent empty table —
the Python side raises `ValueError("sites.json is empty")` and this must not be
quieter.

---

## 9. Testing

`httptest`-driven throughout, per §9 of the service design. No running service,
no published image, no network.

1. **Both encodings.** `encoding=raw` reads the header and the body;
   `encoding=base64` reads the JSON envelope. `Scan.Data` is byte-identical
   across the two for the same payload — the assertion that `Encoding` really is
   only a transport detail.
2. **Every sentinel.** One test per code in `errors.py`, asserting both
   `errors.Is` against the sentinel and the `APIError` fields. Plus the
   unrecognized-code case mapping to `ErrInternal`.
3. **The retry table.** A counting handler asserts the exact attempt count for
   each row of §6.2. This is the regression test against inheriting DRAS's stock
   `shouldRetry`, which retries 502 and 503.
4. **Option wiring.** Each `WithX` appears in the query string when called and
   is **absent** when not — the direct test of §4.1, with `min_dbz` as the named
   case. Plus the compile-failure cases as `go vet`-checked negative examples in
   a `// Output:`-free example file or a `testdata` build-tagged file.
5. **Sites.** `NearestSite` against known coordinates; `IsValidSite` across both
   identifier forms, casing, whitespace, the 16 non-`K` prefixes, and the empty
   string.

**Contract test.** One test asserting the `X-Radar-Metadata` shape, run in both
the Python and the Go suite, so the service and the client cannot drift. The Go
side decodes a fixture the Python side emits.

---

## 10. Repository integration

`taskfile.yml` today runs the Python suite only. It grows a second leaf:

| Task | Becomes |
|---|---|
| `test` | `test:py` (`uv run pytest -v`) and `test:go` (`go test ./...`) |
| `lint` | adds `go vet ./...` and `golangci-lint run` |
| `fmt` | adds `gofmt -w` / `goimports` |

`task test` and `task lint` remain the merge gate and must both be clean across
both languages.

---

## 11. What this design does not resolve

**There is no `origin` remote.** `git remote get-url origin` returns
`error: No such remote 'origin'`. `go mod init github.com/jacaudi/radar` works
locally — a module path is just a name — but nothing can be published or
`go get`-ed until a remote exists. Consequences, stated so they are not
rediscovered later:

- Neither DRAS nor Stormglass can import this module yet.
- §10 Phase 1's "CI green, image published to `ghcr.io/jacaudi/radar`" stays
  blocked, and every migration phase after it with it.
- Integration for this work is therefore a **local merge**; PR-based integration
  is unavailable.

None of this blocks building or proving the client: §9's suite is
`httptest`-driven and needs no remote, no CI and no running service.

**Deliberately out of scope**, carried from the service design's §12 and this
milestone's boundaries: the Go client does not archive, does not cache, does not
expose `/ready` or `/metrics` helpers, and ships no `image.Source` adapter —
that is a DRAS concept and DRAS keeps its own thin adapter locally (§4).
