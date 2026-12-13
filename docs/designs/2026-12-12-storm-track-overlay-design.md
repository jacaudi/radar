# Storm-Track Overlay: Design

Issue [#49](https://github.com/jacaudi/radar/issues/49). Owner decisions of
2026-12-12 are marked **(owner)**.

## 1. What It Adds

`GET /v1/scan/{site}?overlay=storm_tracks` draws the radar's own SCIT storm
tracks (Level III Storm Tracking Information, NST, product 58) over the scan:
each cell's current position, storm ID and forecast track.
`overlay=storm_track_history` draws the current positions and IDs with the
past tracks instead, and naming both draws everything **(owner)**: the
default shows where storms are going, and the history is asked for. It works
for both sources and both formats. Without `overlay` every response is byte
for byte what it was.

It is the first overlay: an option a request turns on that draws something
besides the scan. ProbSevere (#50) is meant to be the second. §6 is the part
of the design #50 relies on.

## 2. Request

- `overlay` is a query parameter, as #51's decision record requires
  ([comment](https://github.com/jacaudi/radar/issues/51#issuecomment-7634946891)).
  It takes a comma-separated list of names. The pipeline validates the names
  against the configured overlays, then sorts them and drops repeats.
- An empty value, an empty name or an unknown name is `400 unsupported`, and
  the detail lists the valid names
  (`overlay must be a comma-separated list of [storm_track_history
  storm_tracks]`). Names are
  case-sensitive, like `require`.
- Unknown query parameters stay ignored.
- `radarclient.WithOverlays` sends the names sorted and once each, so one set
  is one URL to a cache.

## 3. Which NST Is Drawn **(owner)**

The NST drawn is the newest one whose volume time is at or before the scan's
start and at most 20 minutes earlier. The volume time is the NST key's time,
which equals its PDB volume start.

- **Level III** uses the cut's key time, which for a SAILS cut is the cut's own
  time.
- **Level II** uses the volume stamp. It equals the NST volume time to the
  second (KATX, 2026-12-12 03:13:45 to 03:31:53).
- **`at=`** works the same way, applied to the scan `at` resolved to.

An NST is published about six minutes after its volume starts. Measured from
the bucket listings (ATX and EWX on 2026-12-11, LSX on 2025-05-16), the newest
N0B has its own volume's NST only 10–25% of the time. The newest available
NST is a median 5.6–8.2 minutes older than the scan. Strict volume matching
would therefore leave the newest scan without tracks most of the time. The
owner chose the rule above instead. For a past scan its own volume's NST
exists, so the rule picks it.

When no NST is in that window, the scan is served without tracks and the
metadata reports `"drawn":false` **(owner)**. A volume without storm cells has
an NST with no symbology block. It is drawn with `"cells":0`.

## 4. Output

- **Metadata.** `overlays` lists one status per requested name, in name
  order, for example
  `{"name":"storm_tracks","drawn":true,"volume_time":"…","cells":6}` or
  `{"name":"storm_tracks","drawn":false}`. The member is absent when no
  overlay is requested, so the envelope keeps its contract.
- **PNG (owner).** The overlay is drawn over the basemap's annotations:
  - the current position: an open circle, always;
  - the forecast (`storm_tracks`): a solid line, with a dot at each
    forecast position;
  - the past track (`storm_track_history`): a dashed line, with a cross at
    each past position.

  Every line is black on a white casing. Storm IDs go through the label placer
  before peak and city names, so they never overlap a label or a marker. A
  cell whose current position is off the map gets no label, but the part of
  its track inside the frame is drawn.
- **GeoJSON (owner).** Point and LineString features follow the isobands in
  the same `features` array. Each has `layer: "storm_tracks"`, `storm_id` and
  `kind`: `current` always; `forecast_track` and `forecast` with
  `storm_tracks`; `past_track` and `past` with `storm_track_history`.
  The current and forecast points also carry `minutes` (0, 15, 30, 45, 60).
  Past positions carry no time, because the product gives none. They are
  ordered newest first. Coordinates are rounded to 5 decimals, as the
  isobands' are. The isobands and the `metadata` member are unchanged. Every
  cell is included, because GeoJSON has no view.

- **How many cells (owner, 2026-12-12).** `track_limit=auto|all|<n>` (n 1–50)
  keeps an outbreak readable:
  - `auto`, the default: on a PNG the cells are taken strongest first by
    block 2's maximum reflectivity (DBZM), the product's list order breaking
    ties. Only cells whose current position is on the map count. At most 12
    are kept at the default request's map size, scaled by map area and never
    below 3, and none within 50 px of a stronger kept cell. In GeoJSON every
    cell is kept, because clients filter their own data.
  - `all`: every cell.
  - `n`: the n strongest (on the map, for a PNG).

  The rule is option C of the proposal on #59. On the LSX outbreak it keeps
  12 of the 32 cells on the map, and on KSHV at 2026-12-12 05:56Z 12 of 28,
  covering every cluster. A cap alone bunched the kept cells, and spacing
  alone still kept 18. `track_limit` needs a storm-track overlay; `auto`
  adds nothing to the cache key, while `all` and `n` join it. Each status
  gains `shown`, how many of its `cells` were drawn. The renderer sets
  `StormTracks.Shown`; the pipeline copies it into the status once the render
  is done, so the cached metadata holds the value. A malformed block 2 fails
  the overlay as `decode_failed`, as any malformed part of the product does,
  rather than quietly drawing an unranked set.

## 5. Decoding

`nids.DecodeNST` takes the cells and their positions from the symbology
block only, because block 3 can leave cells out (LSX 2025-05-16 lists 34 of
36). It reads:

- each packet 15 as a cell: its ID, and its I,J position as the current
  position;
- the packet 2 symbols nested in packet 23 as the past positions;
- the packet 2 symbols nested in packet 24 as the forecast positions.

It skips the top-level packet 2 marker, packet 6, packet 25 and unknown
packets by their length. It also reads block 2: its packet 8 text lines give
each cell's maximum reflectivity on the `DBZM HGT` line, under the
`STORM ID` line that names the page's cells. A product without block 2
leaves the maxima unknown (0); a block 2 length that runs past what holds it
is `decode_failed`. Positions are I,J in quarter kilometres east and
north of the radar. `level3.StormTracks` converts them to lon/lat with a
geodesic from the PDB's radar position, at bearing atan2(I, J) and distance
hypot(I, J) × 250 m.

Every length is checked against what contains it, and the decoder allocates
no more than the input holds. It is fuzzed (`FuzzDecodeNST`), and malformed
input is `decode_failed`. The committed fixtures cover NEW cells, a cell with
a past track and no forecast, forecasts of 1–4 steps, cells missing from
block 3, and a volume with no cells. Their positions agree with block 3's
AZ/RAN within ±1° and ±1 nmi.

## 6. Pipeline, Caching and the Overlay Seam

- **The seam.** `pipeline.Overlay` has two methods:
  - `Match(ref)` returns the object to draw over a scan, or nil.
  - `Load(match, names, *scan.Overlays)` decodes it into its member of
    `scan.Overlays`, drawing the parts the requested names ask for, and
    returns one metadata status per name.

  `cmd/radar` registers each overlay with `pipeline.WithOverlay(ov, names...)`.
  The names of one overlay are one family: a request naming several of them
  matches and loads the overlay once. `storm_tracks` and
  `storm_track_history` are one family. The pipeline sets
  `RenderOptions.Overlays`, as it sets `Floors`. The renderer interface is
  unchanged.
- **Adding #50.** A second overlay is:
  - a new `Overlay` implementation;
  - a member of `scan.Overlays`;
  - a draw file in each renderer, called from the one place each renderer
    draws overlays (`annotate` in PNG, `appendOverlays` in GeoJSON);
  - one `WithOverlay` registration.

  None of the existing overlays is edited. `Match` must depend only on the
  scan's site and start time, because that is what its memo is keyed on.
- **Matching.** Matches are single-flighted and memoised per (overlay family,
  site, scan time) for `DISCOVERY_TTL_SECONDS`. They run under the service root
  context with a discovery slot, as a discovery does. They share the
  discovery slots (8): a burst of overlay requests for new scans can make an
  unrelated discovery wait for a slot, bounded by its own 30 s deadline, as a
  burst of discoveries already can. Expired memo entries are dropped on each
  store, so `at=` requests cannot grow the memo without bound.
- **The cache key** gains `|o<name>=<matched identity or ->` per requested
  name, so `storm_tracks`, `storm_track_history` and both are three
  payloads. It gains nothing when no overlay is requested. The `ETag` follows
  the key, so it changes when the NST for a scan is published.
- **Loading** happens inside the render flight, under the queue's bound, with
  the scan's own download and decode.
- **Failures.** A failed listing or a failed load fails the request: a corrupt
  NST is `502 decode_failed`. A render without the tracks is never served or
  cached in place of one that has them. Under `require=`, an overlay's decode
  failure is the request's error, never a rung the ladder steps over.
- **Pinning.** An `at=` answer that did not draw every requested overlay is
  never `immutable`: the product may still be published.

## 7. Out of Scope

- Hail index (NHI) and mesocyclone (NMD) markers. The same seam would take
  them.
- ProbSevere, which is #50 ([its design](2026-12-12-prob-severe-overlay-design.md)).
