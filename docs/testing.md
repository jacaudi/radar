# Testing radar

How the test suite runs, and the rules that keep it inside CI's time limit.

## Run It

```bash
task ci      # everything CI runs: lint, vulnerabilities, go test -race
task test    # the Go suite only: CGO_ENABLED=1 go test -race -timeout 20m
task smoke   # the built image against real NOAA data, then look at the pictures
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
| `internal/render/png` | `smallOptions()` | The default render options at **400×440** instead of 1000×1100. Same aspect ratio, so the map covers the same ground with 0.4× the width and height (about 0.16× the pixels). A render costs its pixel area under `-race`: 2.6 s at full size, 0.8 s small. |
| `internal/render/geojson` | `defaultRender(tb, id)` | One `clippedScan(id, floorDBZ)` render per reference scan, shared read-only by the tests that check it. |
| `internal/nexrad/archive2` | `decoded(tb, name)` | One full decode per fixture, shared read-only. |
| `internal/nexrad/archive2` | `smallHostileArchive` | An 8-message hostile record, for tests that set their own small budgets. |

The rules:

- **Use the small size only when the size cannot matter.** Use `smallOptions()` when what the test checks holds at any size: counts, which objects are drawn, whether two renders are byte-equal.
- **Keep the real size for anything measured in pixels.** Goldens, label placement and crowding, pixel positions, the colour bar and footer, and the track limit's map-area scaling all render at their real size. Their goldens are never regenerated for speed.
- **Never change a shared value.** A test that changes the scan or the document gets its own copy: `clippedScan` plus `renderDoc`, or `decodeFixture`. So does a test of the render itself, such as determinism or leaving its inputs alone.
- **New tests follow the same split.** A new size-independent render test uses `smallOptions()` (PNG) or `defaultRender` (GeoJSON).
