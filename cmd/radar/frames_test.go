package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

const geoBody = `{"type":"FeatureCollection","features":[]}`

func ksgf(t *testing.T) sites.Site {
	t.Helper()
	s, ok := sites.Lookup("KSGF")
	if !ok {
		t.Fatal("KSGF missing from the site table")
	}
	return s
}

type manifestFile struct {
	Site   string  `json:"site"`
	ICAO   string  `json:"icao"`
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Frames []struct {
		File     string    `json:"file"`
		Time     string    `json:"time"`
		BBox     []float64 `json:"bbox"`
		Complete bool      `json:"complete"`
	} `json:"frames"`
}

func readManifest(t *testing.T, dir string) manifestFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "frames.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m manifestFile
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestFramesFromHTTP pins issue #51 item 3: the frame is fetched by its
// canonical pinned URL, at=<scan_time> with the parameters sorted as
// url.Values.Encode sorts them, after a HEAD of the latest scan names it.
func TestFramesFromHTTP(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/geo+json")
		w.Header().Set("X-Radar-Metadata", `{"scan_time":"2026-11-29T12:00:00Z","bbox":[-95.5,36.1,-93.1,38.0],"complete":true}`)
		_, _ = w.Write([]byte(geoBody))
	}))
	t.Cleanup(srv.Close)

	out := t.TempDir()
	stale := filepath.Join(out, "f07.geojson")
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fromService(t.Context(), srv.Client(), srv.URL+"/", ksgf(t), out, new(bytes.Buffer)); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"HEAD /v1/scan/KSGF?format=geojson&source=l3",
		"GET /v1/scan/KSGF?at=2026-11-29T12%3A00%3A00Z&format=geojson&source=l3",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("requests %q, want %q", got, want)
	}
	body, err := os.ReadFile(filepath.Join(out, "f00.geojson"))
	if err != nil || string(body) != geoBody {
		t.Fatalf("f00.geojson = %q, %v", body, err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale frame survived: %v", err)
	}
	m := readManifest(t, out)
	if m.Site != "SGF" || m.ICAO != "KSGF" || m.Lat == 0 || m.Lon == 0 || len(m.Frames) != 1 {
		t.Fatalf("manifest = %+v", m)
	}
	f := m.Frames[0]
	if f.File != "f00.geojson" || f.Time != "2026-11-29T12:00:00Z" || len(f.BBox) != 4 || !f.Complete {
		t.Fatalf("frame = %+v", f)
	}
	raw, _ := os.ReadFile(filepath.Join(out, "frames.json"))
	if !bytes.Contains(raw, []byte("\n \"site\": \"SGF\"")) {
		t.Fatalf("frames.json is not indented by one space:\n%s", raw)
	}
}

func TestFromServiceRejects(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"not_found": func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) },
		"wrong_media_type": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Radar-Metadata", `{}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			if err := fromService(t.Context(), srv.Client(), srv.URL, ksgf(t), t.TempDir(), &bytes.Buffer{}); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

// fakeHistory records the n it was asked for in *asked when set.
type fakeHistory struct {
	refs  []scan.Ref
	asked *int
}

func (f fakeHistory) History(_ context.Context, _ sites.Site, _ string, n int) ([]scan.Ref, error) {
	if f.asked != nil {
		*f.asked = n
	}
	return f.refs, nil
}

// fakeFetcher decodes a one-ray sweep, or a 360-ray one for identities in
// full; identities in decodeErr fail to decode.
type fakeFetcher struct {
	full      map[string]bool
	decodeErr map[string]error
}

func (fakeFetcher) Download(context.Context, scan.Ref) ([]byte, error) { return []byte("raw"), nil }

// Decode builds a sweep whose last gate lies beyond 230 km.
func (f fakeFetcher) Decode(_ context.Context, _ []byte, ref scan.Ref) (*scan.DecodedScan, error) {
	if err := f.decodeErr[ref.Identity]; err != nil {
		return nil, err
	}
	const gates = 4
	az := []float64{0}
	if f.full[ref.Identity] {
		az = make([]float64, 360)
		for i := range az {
			az[i] = float64(i)
		}
	}
	d := &scan.DecodedScan{
		Site: ref.Site, ScanTime: ref.ScanTime, NGates: gates,
		FirstGateM: 100_000, GateSpacingM: 50_000,
		Azimuth: az, Elevation: make([]float64, len(az)),
		REF: make([]float32, len(az)*gates),
	}
	for i := range d.REF {
		d.REF[i] = 30
	}
	for i := range d.Elevation {
		d.Elevation[i] = 0.5
	}
	return d, nil
}

type fakeRenderer struct {
	opts  []scan.RenderOptions
	scans []*scan.DecodedScan
}

func (r *fakeRenderer) Render(_ context.Context, d *scan.DecodedScan, _ []bool, opts scan.RenderOptions) ([]byte, []float64, error) {
	r.opts = append(r.opts, opts)
	r.scans = append(r.scans, d)
	return []byte(geoBody), []float64{1, 2, 3, 4}, nil
}

func TestFramesInProcess(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	refs := []scan.Ref{
		{Site: ksgf(t), ScanTime: t0, Complete: true},
		{Site: ksgf(t), ScanTime: t0.Add(5 * time.Minute), Complete: false},
	}
	rend := &fakeRenderer{}
	var asked int
	p := localParams{
		History: fakeHistory{refs: refs, asked: &asked}, Fetch: fakeFetcher{}, Render: rend,
		RangeKM: 230, FloorDBZ: 20, MinRHO: 0.7, Despeckle: 1, ClutterFilter: true,
	}
	out := t.TempDir()
	if err := inProcess(t.Context(), p, ksgf(t), 2, "", out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if asked != 2 {
		t.Fatalf("History asked for %d, want 2", asked)
	}
	if len(rend.opts) != 2 {
		t.Fatalf("rendered %d scans", len(rend.opts))
	}
	for i, o := range rend.opts {
		// The renderer applies the owner's option-2 rule only when told the
		// floors the mask was built with.
		if o.Floors == nil || o.Floors.MinDBZ != 20 || o.Floors.MinRHO != 0.7 {
			t.Errorf("frame %d Floors = %+v", i, o.Floors)
		}
		// 100 km + 50 km*g: gates 0..2 are within 230 km, gate 3 (250 km) is not.
		if ref := rend.scans[i].REF; ref[2] != 30 || ref[3] == ref[3] {
			t.Errorf("frame %d REF = %v: not clipped to 230 km", i, ref)
		}
	}
	m := readManifest(t, out)
	if len(m.Frames) != 2 {
		t.Fatalf("manifest = %+v", m)
	}
	first, second := m.Frames[0], m.Frames[1]
	if first.File != "f00.geojson" || second.File != "f01.geojson" || second.Time != "2026-11-29T12:05:00Z" || first.Complete == second.Complete {
		t.Fatalf("manifest = %+v", m)
	}
}

func TestFramesInProcessNoVolumes(t *testing.T) {
	p := localParams{History: fakeHistory{}, Fetch: fakeFetcher{}, Render: &fakeRenderer{}, RangeKM: 230, FloorDBZ: 20}
	if err := inProcess(t.Context(), p, ksgf(t), 3, "", t.TempDir(), &bytes.Buffer{}); err == nil {
		t.Fatal("want an error for a site with no volumes")
	}
}

// requireRun runs inProcess with req over refs and returns the manifest, the
// n History was asked for and the error.
func requireRun(t *testing.T, refs []scan.Ref, f fakeFetcher, n int, req scan.Require) (manifestFile, int, error) {
	t.Helper()
	var asked int
	p := localParams{
		History: fakeHistory{refs: refs, asked: &asked}, Fetch: f, Render: &fakeRenderer{},
		RangeKM: 230, FloorDBZ: 20, MinRHO: 0.7,
	}
	out := t.TempDir()
	err := inProcess(t.Context(), p, ksgf(t), n, req, out, &bytes.Buffer{})
	if err != nil {
		return manifestFile{}, asked, err
	}
	return readManifest(t, out), asked, nil
}

func reqRefs(t *testing.T) (a, b, c scan.Ref, t0 time.Time) {
	t.Helper()
	t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	mk := func(id string, off time.Duration, complete bool) scan.Ref {
		return scan.Ref{Site: ksgf(t), Identity: id, ScanTime: t0.Add(off), Complete: complete}
	}
	return mk("A", 0, true), mk("B", 5*time.Minute, true), mk("C", 10*time.Minute, false), t0
}

func checkFrames(t *testing.T, m manifestFile, times ...time.Time) {
	t.Helper()
	if len(m.Frames) != len(times) {
		t.Fatalf("manifest = %+v, want %d frames", m, len(times))
	}
	for i, ts := range times {
		f := m.Frames[i]
		if want := fmt.Sprintf("f%02d.geojson", i); f.File != want || f.Time != ts.Format(timeLayout) {
			t.Errorf("frame %d = %+v, want %s at %s", i, f, want, ts.Format(timeLayout))
		}
	}
}

func TestFramesInProcessRequireSweep(t *testing.T) {
	a, b, c, t0 := reqRefs(t)
	f := fakeFetcher{full: map[string]bool{"A": true, "B": true}}
	m, asked, err := requireRun(t, []scan.Ref{a, b, c}, f, 2, scan.RequireSweep)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 3 {
		t.Errorf("History asked for %d, want n+1 = 3", asked)
	}
	checkFrames(t, m, t0, t0.Add(5*time.Minute))
}

func TestFramesInProcessRequireKeepsNewestN(t *testing.T) {
	a, b, c, t0 := reqRefs(t)
	c.Complete = true
	f := fakeFetcher{full: map[string]bool{"A": true, "B": true, "C": true}}
	m, _, err := requireRun(t, []scan.Ref{a, b, c}, f, 2, scan.RequireSweep)
	if err != nil {
		t.Fatal(err)
	}
	checkFrames(t, m, t0.Add(5*time.Minute), t0.Add(10*time.Minute))
}

func TestFramesInProcessRequireVolume(t *testing.T) {
	a, b, _, t0 := reqRefs(t)
	b.Complete = false
	f := fakeFetcher{full: map[string]bool{"B": true}}
	m, _, err := requireRun(t, []scan.Ref{a, b}, f, 1, scan.RequireVolume)
	if err != nil {
		t.Fatal(err)
	}
	checkFrames(t, m, t0)
}

func TestFramesInProcessRequireDropsDecodeFailure(t *testing.T) {
	a, _, c, t0 := reqRefs(t)
	bad := map[string]error{"C": &scan.Error{Code: scan.DecodeFailed}}
	f := fakeFetcher{full: map[string]bool{"A": true}, decodeErr: bad}
	m, _, err := requireRun(t, []scan.Ref{a, c}, f, 1, scan.RequireSweep)
	if err != nil {
		t.Fatalf("incomplete decode failure must be dropped: %v", err)
	}
	checkFrames(t, m, t0)

	c.Complete = true
	if _, _, err := requireRun(t, []scan.Ref{a, c}, f, 1, scan.RequireSweep); err == nil {
		t.Fatal("a decode failure on a complete ref must abort")
	}
}

func TestFramesInProcessDecodeFailureGuard(t *testing.T) {
	a, _, c, _ := reqRefs(t)
	for name, tc := range map[string]struct {
		req scan.Require
		err error
	}{
		"no require aborts on a decode failure": {"", &scan.Error{Code: scan.DecodeFailed}},
		"a rule aborts on another error":        {scan.RequireSweep, &scan.Error{Code: scan.Internal}},
	} {
		t.Run(name, func(t *testing.T) {
			f := fakeFetcher{full: map[string]bool{"A": true}, decodeErr: map[string]error{"C": tc.err}}
			if _, _, err := requireRun(t, []scan.Ref{a, c}, f, 2, tc.req); err == nil {
				t.Fatal("want an error: the incomplete ref's failure must abort")
			}
		})
	}
}

// downloadLog records the identities fetched.
type downloadLog struct {
	fakeFetcher

	ids *[]string
}

func (d downloadLog) Download(ctx context.Context, ref scan.Ref) ([]byte, error) {
	*d.ids = append(*d.ids, ref.Identity)
	return d.fakeFetcher.Download(ctx, ref)
}

func TestFramesInProcessVolumeSkipsIncompleteBeforeDownload(t *testing.T) {
	a, b, _, _ := reqRefs(t)
	b.Complete = false
	var ids []string
	var log bytes.Buffer
	p := localParams{
		History: fakeHistory{refs: []scan.Ref{a, b}, asked: new(int)}, Fetch: downloadLog{fakeFetcher{}, &ids}, Render: &fakeRenderer{},
		RangeKM: 230, FloorDBZ: 20, MinRHO: 0.7,
	}
	if err := inProcess(t.Context(), p, ksgf(t), 1, scan.RequireVolume, t.TempDir(), &log); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "A" {
		t.Errorf("downloaded %v, want only A", ids)
	}
	if !strings.Contains(log.String(), "  skip  12:05:00Z  incomplete volume\n") {
		t.Errorf("log = %q, want the skip line for the incomplete volume", log.String())
	}
}

func TestFramesInProcessLogsOnlyWrittenFrames(t *testing.T) {
	a, b, c, _ := reqRefs(t)
	c.Complete = true
	f := fakeFetcher{full: map[string]bool{"A": true, "B": true, "C": true}}
	var log bytes.Buffer
	p := localParams{
		History: fakeHistory{refs: []scan.Ref{a, b, c}, asked: new(int)}, Fetch: f, Render: &fakeRenderer{},
		RangeKM: 230, FloorDBZ: 20, MinRHO: 0.7,
	}
	if err := inProcess(t.Context(), p, ksgf(t), 2, scan.RequireSweep, t.TempDir(), &log); err != nil {
		t.Fatal(err)
	}
	var frames []string
	for l := range strings.SplitSeq(log.String(), "\n") {
		if strings.Contains(l, " MB ") && strings.Contains(l, "Z") {
			frames = append(frames, strings.Fields(l)[0]+" "+strings.Fields(l)[1])
		}
	}
	if want := []string{"0 12:05:00Z", "1 12:10:00Z"}; !slices.Equal(frames, want) {
		t.Errorf("frame lines = %v, want %v (written frames, numbered as their files)", frames, want)
	}
}

func TestFramesInProcessNoRequireUnchanged(t *testing.T) {
	a, b, c, _ := reqRefs(t)
	m, asked, err := requireRun(t, []scan.Ref{a, b, c}, fakeFetcher{}, 3, "")
	if err != nil {
		t.Fatal(err)
	}
	if asked != 3 || len(m.Frames) != 3 {
		t.Fatalf("asked %d, frames %d; want 3 and 3", asked, len(m.Frames))
	}
}

func TestFramesInProcessRequireNoneLeft(t *testing.T) {
	_, _, c, _ := reqRefs(t)
	_, _, err := requireRun(t, []scan.Ref{c}, fakeFetcher{}, 1, scan.RequireSweep)
	if err == nil || err.Error() != "no volumes of SGF meet --require=sweep" {
		t.Fatalf("err = %v", err)
	}
}

func TestFramesRequireFlagErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"frames", "--require", "bogus"}, `--require must be sweep or volume, got "bogus"`},
		{[]string{"frames", "--require", "sweep", "--from", "http://x"}, "--require cannot be used with --from"},
	} {
		_, err := execute(t, tc.args, nil, (&fakeServe{}).serve)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
}
