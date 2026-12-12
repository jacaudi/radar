# ProbSevere Overlay: Design

Issue [#50](https://github.com/jacaudi/radar/issues/50). Owner decisions of
2026-12-12 are marked **(owner)**; the decision record is
[the issue comment](https://github.com/jacaudi/radar/issues/50#issuecomment-7647980437).
It is the second overlay on the seam of the storm-track overlay
([design §6](2026-12-12-storm-track-overlay-design.md#6-pipeline-caching-and-the-overlay-seam)).

## 1. What It Adds

`GET /v1/scan/{site}?overlay=prob_severe` draws NOAA/CIMSS ProbSevere over the
scan. ProbSevere v3 is four machine-learning models that give, for each storm
object, the probability of severe hail (≥ 1 in), a severe gust (≥ 58 mph), a
tornado, and any of them in the next hour
([CIMSS ProbSevere v3](https://cimss.ssec.wisc.edu/probsevere/ps/)). It became
operational at NOAA in August 2025. It is an MRMS product, not a NEXRAD one:
one national GeoJSON file every two minutes, for the contiguous US only.

It works for both sources and both formats, live and with `at=`. Without
`overlay` every response is byte for byte what it was.

## 2. Source **(owner)**

The NOAA Open Data Dissemination bucket `noaa-mrms-pds`
([registry](https://registry.opendata.aws/noaa-mrms-pds/)) holds the feed under
`ProbSevere/YYYYMMDD/MRMS_PROBSEVERE_YYYYMMDD_HHMMSS.json`. CIMSS links it as
"ProbSevere on NODD". It carries the same files as
`https://mrms.ncep.noaa.gov/ProbSevere/PROBSEVERE/`: the 07:10:38 file of
2026-12-12 was the same 48,675 bytes in both.

- It is read with the existing anonymous S3 client. `S3_BUCKET_MRMS` (default
  `noaa-mrms-pds`) is validated at startup like the other buckets. The
  readiness check `s3_mrms` is reported but never gates, because only this
  overlay reads the bucket.
- The bucket keeps every file since 2020-10-14, so `at=` gets the file of its
  time **(owner; this replaces the live-only scope of 2026-12-11)**. The NCEP
  directory keeps about 26 hours. Our own archive of images and observations
  stays #52.
- NCEP over HTTPS was the alternative. It needs a new HTTP client, parsing of an
  HTML directory listing (138 KB per listing) and a User-Agent, and it keeps
  only 26 hours.

## 3. Which File

The file drawn is the newest whose time is at or before the scan's start and
at most 20 minutes earlier, the storm tracks' window **(owner, 2026-12-12;
first 8 minutes)**. The scan's start is a Level II volume's start or a
Level III cut's time, the `ScanTime` of the ref that the match memo is keyed
on. A file's time for matching is its key's. That is its `validTime`, except
on a few archive days (2021-06-10, 2022-06-15) whose keys are cut to the
minute while `validTime` is 38–39 s later. The metadata's `valid_time` is the
file's own, so there it can come out up to a minute after `scan_time`.

- **Why 20 minutes (owner, 2026-12-12).** Files are timed every 115–129 s.
  - **Quiet night.** Over 936 files on 2026-12-11/12, they reached the bucket a
    median 105 s after their time, p95 156 s and at worst 376 s. An 8-minute
    window, the first design, covered that.
  - **Busy day.** The feed falls behind. At 22Z on 2026-06-25 the median lag
    was 277 s and the worst 1144 s (19 minutes), and 11 of 30 files arrived
    more than 8 minutes late. There were two such episodes that evening
    (21:00–21:43 and 22:06–22:39 UTC). A file's `productionTime` shows the lag
    is in production, not in the upload.
  - **What 8 minutes did.** Replaying that evening, a live request found no
    file in an 8-minute window 16–24% of the time, in stretches of 14–22
    minutes, and was served with `"drawn":false`. Severe days are when the
    overlay matters, so the owner chose 20 minutes, the storm tracks' window,
    which covers the worst delay seen.
  - **The cost.** During such a delay the outlines are as old as the file:
    storms move about 10 km in 8 minutes, so a 19-minute-old file is visibly
    displaced. The metadata's `valid_time` shows how old it is, and a newer
    file replaces it within `DISCOVERY_TTL_SECONDS` of reaching the bucket,
    because the match is listed again and the file's key is in the cache key.
- **Listing.** The window is listed one hour prefix at a time
  (`…/MRMS_PROBSEVERE_YYYYMMDD_HH`, at most 30 keys each, two hours at most),
  never a day's 720 keys. A window across midnight lists both days.
- **No file in the window** is served without the overlay, as
  `"drawn":false`.
- **Fetching** (accepted call). Each file is downloaded and decoded once
  however many sites and requests ask for it together (single flight per key).
  The shared download runs under its own 30 s deadline, not the first caller's,
  so one request's deadline cannot fail another's.
  The 3 newest decoded files are kept. An older file, as for an `at=` scan, is
  decoded for its request but never evicts them.

## 4. Decoding

The file format is CIMSS's
[v3 file format description](https://cimss.ssec.wisc.edu/probsevere/wp-content/uploads/sites/29/2025/11/ProbSevere_v3_FileDescription.docx.pdf).

- **Probabilities.** Each object's four probabilities come from
  `models.{probsevere,probhail,probwind,probtor}.PROB`, which v2 and v3 files
  both carry. The top-level `ProbSevere` property exists only in v3. `PROB` is
  a string in the live files and a number in the description, and both are
  accepted.
- **Product.** It is the file's `product` member: `ProbSevere 3.0`, or
  `ProbSevere` in v2 files.
- **Validation.** Every value is checked:
  - A probability is a whole number from 0 to 100.
  - An outline is a closed ring of at least four `[lon, lat]` points in range.
  - An ID is 1–32 letters, digits, `_` or `-`.
  - `validTime` is `YYYYMMDD_HHMMSS UTC`.
  - The product is 1–64 printable ASCII characters.
  - An object over 32 MB is refused when it is matched, before it is
    downloaded, using the size from the listing; `Decode` checks it again.
    CIMSS gives 20 kB to 2 MB; the largest file seen, at 2026-06-25 22:00, was
    1.2 MB.
  - An outline is wound counterclockwise, as RFC 7946 §3.1.6 has exterior
    rings and as the isobands are. CIMSS writes every outline clockwise (all
    2,993 objects of 16 files, 2020–2026), so the decoder reverses them; the
    first point stays.
  - A file without a `features` member is malformed, not a file of no storms.

  Anything else is `decode_failed`. `FuzzDecodeProbSevere` fuzzes the decoder.

## 5. Output

- **PNG (owner).**
  - **Outline.** Each object drawn is outlined with a 1.8 pt line in the
    colour of its ProbSevere over a 3.0 pt dark edge, never filled. Objects are
    drawn lowest first, so the most severe is on top, and under the storm
    tracks.
  - **Colours.** The colour is our own ramp in the order of the AWIPS
    ProbSevere display, as the
    [CIMSS Quick Guide](https://cimss.ssec.wisc.edu/probsevere/wp-content/uploads/sites/29/2025/11/ProbSevere_QuickGuide.pdf)
    shows it: grey 0, violet 10, blue 25, light blue 40, pale 50, pink 60,
    magenta 70–100, interpolated linearly. A warm ramp was refused because it
    repeats the reflectivity's 35–60 dBZ colours, so outlines would vanish over
    storm cores.
  - **Labels.** Each drawn object is labelled with its ProbSevere as a bare
    number, above its highest point on the map. The labels go through the label
    placer after the storm IDs and before peak and city names, highest
    ProbSevere first.
- **GeoJSON (owner).**
  - **Features.** Polygon features follow the isobands and any storm-track
    features in the same `features` array. Each has `layer:"prob_severe"`, `id`,
    `prob_severe`, `prob_hail`, `prob_wind` and `prob_tor`. Coordinates are
    rounded to 5 decimals.
  - **Which objects.** It holds the objects whose bounding box meets the
    extent of every gate with data, within the range limit and before any
    floor, so `min_dbz` never changes which objects are written.
- **How many (owner).** `prob_min=auto|0–100`:
  - `auto`, the default, draws objects at 30% or more on a PNG, and writes
    every object in GeoJSON.
  - An explicit number applies to both formats.
  - `prob_min` without `overlay=prob_severe` is `400 unsupported`.
  - `auto` adds nothing to the cache key; a number joins it as `|p<n>`.
- **Metadata.** It reports
  `{"name":"prob_severe","drawn":true,"valid_time":"…","product":"ProbSevere 3.0","objects":17,"shown":7}`:
  - `objects` is how many objects met the view: the PNG's map, or the scan's
    extent in GeoJSON.
  - `shown` is how many of them were drawn.
  - The renderer sets both counts; the pipeline copies them out once the render
    is done, as it does `shown` for the storm tracks.
- **Coverage.** A site outside the contiguous US is drawn with `"objects":0`.

## 6. Seam

As the storm-track design §6 says, the overlay adds:

- a new `pipeline.Overlay` (`internal/probsevere`);
- a member of `scan.Overlays`;
- a draw file per renderer (`png/probsevere.go`, `geojson/probsevere.go`);
- one `WithOverlay` registration in `build()`.

Three edits outside the new files were needed:

- `annotate` takes the render options rather than the overlays and the track
  limit, so the next overlay option adds no parameter.
- `overlayRequest` checks `prob_min` beside `track_limit`. The seam has no
  per-overlay options.
- `settledStatuses` also copies `objects`.

## 7. Failures (owner)

Failures are handled as for storm tracks:

- A failed listing or download fails the request.
- A corrupt file is `502 decode_failed`.
- An image missing a requested overlay is never served or cached.
- An `at=` answer that did not draw it is never `immutable`.
