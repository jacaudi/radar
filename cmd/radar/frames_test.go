package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestFramesFromHTTP(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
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
	if gotPath != "/v1/scan/KSGF" || gotQuery != "source=l3&format=geojson" {
		t.Fatalf("requested %s?%s", gotPath, gotQuery)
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

type fakeHistory struct{ refs []scan.Ref }

func (f fakeHistory) History(context.Context, sites.Site, string, int) ([]scan.Ref, error) {
	return f.refs, nil
}

type fakeFetcher struct{}

func (fakeFetcher) Download(context.Context, scan.Ref) ([]byte, error) { return []byte("raw"), nil }

// Decode builds a sweep whose last gate lies beyond 230 km.
func (fakeFetcher) Decode(_ context.Context, _ []byte, ref scan.Ref) (*scan.DecodedScan, error) {
	const gates = 4
	d := &scan.DecodedScan{
		Site: ref.Site, ScanTime: ref.ScanTime, NGates: gates,
		FirstGateM: 100_000, GateSpacingM: 50_000,
		Azimuth: []float64{0}, Elevation: []float64{0.5},
		REF: []float32{30, 30, 30, 30},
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
	p := localParams{
		History: fakeHistory{refs}, Fetch: fakeFetcher{}, Render: rend,
		RangeKM: 230, FloorDBZ: 20, MinRHO: 0.7, Despeckle: 1, ClutterFilter: true,
	}
	out := t.TempDir()
	if err := inProcess(t.Context(), p, ksgf(t), 2, out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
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
	if err := inProcess(t.Context(), p, ksgf(t), 3, t.TempDir(), &bytes.Buffer{}); err == nil {
		t.Fatal("want an error for a site with no volumes")
	}
}
