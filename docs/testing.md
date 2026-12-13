# Testing radar

How the test suite runs, and the rules that keep it inside CI's time limit.

## Run It

```bash
task ci      # everything CI runs: lint, vulnerabilities, go test -race
task test    # the Go suite only: CGO_ENABLED=1 go test -race -timeout 20m
task smoke   # the built image against real NOAA data, then look at the pictures

task test TEST_FULL_SIZE=true   # the Go suite, reduced-size render tests at 1000×1100
task ci TEST_FULL_SIZE=true     # everything CI runs, the same way
```

`.claude/CLAUDE.md` (Testing) describes each layer in full: golden PNGs, fuzz targets, the integration tests and the smoke test.

## The 20-Minute Timeout

`task test` passes `go test -race -timeout 20m`. Go's default is 10 minutes per package, which is too close on CI:

- **Contention.** Under `-race` on the 4-vCPU runners, `nexrad/archive2`, `render/geojson` and `render/png` run at the same time. Each takes 382–573 s on a normal runner, because they compete for the same cores.
- **Runner speed.** Speed varies about 1.5–1.9×. On 2026-12-12, packages no pull request touched (`geo`, `source/level2`) ran 50–90% slower on some runs, and all three heavy packages hit 600 s.
- **The limit.** 20 minutes covers the slowest runner seen. A package that hangs still fails.

The measurements are next to the flag in `.taskfiles/go.yml`. Keep a package's tests fast anyway: the timeout is headroom for slow hardware, not a budget.

## Faster Tests, Same Code

Some render tests share work or draw a smaller image purely to save test time. **The code under test is the same:**
- these helpers exist only in `*_test.go`;
- each test's assertions are the ones it would make at full size;
- no production code knows about them.

| Package | Helper | What it does |
|---|---|---|
| `internal/render/png` | `smallOptions(tb)` | The default render options at **400×440** instead of 1000×1100. Same aspect ratio, so the map covers the same ground with 0.4× the width and height (about 0.16× the pixels). A render costs its pixel area under `-race`: 2.6 s at full size, 0.8 s small. |
| `internal/render/png` | `sharedReport(tb, style, id, masked, opts)` | One `renderReport` per style, reference scan, mask (`maskFor`'s, or none) and options, drawn once and shared read-only by every test that asks for the same render. It renders at the size `opts` gives, so it reduces no image. |
| `internal/render/geojson` | `defaultRender(tb, id)` | One `clippedScan(id, floorDBZ)` render per reference scan, shared read-only by the tests that check it. |
| `internal/nexrad/archive2` | `decoded(tb, name)` | One full decode per fixture, shared read-only. |
| `internal/nexrad/archive2` | `smallHostileArchive` | An 8-message hostile record, for tests that set their own small budgets. |

The rules:

- **Use the small size only when the size cannot matter.** Use `smallOptions(tb)` when what the test checks holds at any size: counts, which objects are drawn, whether two renders are byte-equal.
- **Keep the real size for anything measured in pixels.** Goldens, label placement and crowding, pixel positions, the colour bar and footer, and the track limit's map-area scaling all render at their real size. Their goldens are never regenerated for speed.
- **Never change a shared value.** A test that changes the scan or the document gets its own copy: `clippedScan` plus `renderDoc`, or `decodeFixture`. So does a test of the render itself, such as determinism or leaving its inputs alone.
- **Share a PNG render only when it is identical and only read.** Use `sharedReport` when the test draws a reference scan exactly as another test does and then only reads the image and the report. A test renders its own when it changes the scan, reads a renderer's counter (`LabelsDropped`), draws an overlay (the render writes the overlay's counts, so `sharedReport` refuses one), or checks `Render`'s encoded PNG (the goldens, `TestRenderSizes`).
- **New tests follow the same split.** A new size-independent render test uses `smallOptions(tb)` (PNG) or `defaultRender` (GeoJSON). A new test that repeats another test's PNG render uses `sharedReport`.
- **Tests run in parallel.** Every PNG test calls `t.Parallel()` except `TestSmallOptionsSwitch`, which uses `t.Setenv`. A new test does the same unless it sets the environment.

### Running the Reduced-Size Tests at Full Size

Tests that use `smallOptions(tb)` render at 400×440 by default, which is what plain `task test`, `task ci` and CI do. To run them at their original 1000×1100 locally:

```bash
task test TEST_FULL_SIZE=true   # or: task ci TEST_FULL_SIZE=true
```

- **How it works.** `TEST_FULL_SIZE=true` makes the task set `RADAR_TEST_FULL_SIZE=1` on `go test` (the default sets `0`). `smallOptions(tb)` reads it, and it is read nowhere else. Each call logs the size it used, so `go test -v` shows `render size 1000×1100`.
- **Running one package directly:** `CGO_ENABLED=1 RADAR_TEST_FULL_SIZE=1 go test -race ./internal/render/png/`.
- **The assertions are the same in both modes,** so both must pass. A full-size run takes longer and is for checking, not for CI.
- **Only the image size switches.** The shared PNG and GeoJSON renders (`sharedReport`, `defaultRender`) and the `archive2` speed-ups (`decoded`, `smallHostileArchive`) do not change any image size, and they behave the same in both modes. `sharedReport` draws at the size its options give, so options from `smallOptions` draw at 1000×1100 under `TEST_FULL_SIZE=true` too.
