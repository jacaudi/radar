package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/scan"
)

// tracksOverlay is a storm-track overlay that always matches one NST of
// three cells, six minutes before the scan.
type tracksOverlay struct{}

func (tracksOverlay) Match(_ context.Context, ref scan.Ref) (*scan.Ref, error) {
	at := ref.ScanTime.Add(-6 * time.Minute)
	return &scan.Ref{Identity: "ATX_NST_" + at.Format("2006_01_02_15_04_05"), ScanTime: at}, nil
}

func (tracksOverlay) Load(_ context.Context, m scan.Ref, names []string, dst *scan.Overlays) ([]scan.OverlayStatus, error) {
	dst.StormTracks = &scan.StormTracks{VolumeTime: m.ScanTime, Cells: make([]scan.StormCell, 3)}
	sts := make([]scan.OverlayStatus, len(names))
	for i, n := range names {
		sts[i] = scan.StormTracksStatus(n, m.ScanTime, 3)
	}
	return sts, nil
}

func withTracks(ec *envCfg) {
	ec.pipelineOpts = append(ec.pipelineOpts, pipeline.WithOverlay(tracksOverlay{}, scan.OverlayStormTracks, scan.OverlayStormTrackHistory))
}

const overlayDetail = "overlay must be a comma-separated list of [storm_track_history storm_tracks]"

// TestOverlayBadValuesAre400: an empty value, an empty item, an unknown name
// or another case is a 400 unsupported listing the valid names (issue #49).
func TestOverlayBadValuesAre400(t *testing.T) {
	for _, q := range []string{"overlay=", "overlay=hail", "overlay=storm_tracks,", "overlay=,storm_tracks", "overlay=STORM_TRACKS", "overlay=storm_tracks,%20hail"} {
		t.Run(q, func(t *testing.T) {
			e := newEnv(t, withTracks)
			b := wantEnvelope(t, e.get(t, "/v1/scan/ATX?"+q), http.StatusBadRequest, "unsupported")
			if b.Detail != overlayDetail {
				t.Errorf("detail = %q, want %q", b.Detail, overlayDetail)
			}
		})
	}
}

// TestOverlayStormTracksIsDrawnAndReported: the renderer gets the tracks and
// the metadata says what was drawn.
func TestOverlayStormTracksIsDrawnAndReported(t *testing.T) {
	e := newEnv(t, withTracks)
	rec := e.get(t, "/v1/scan/ATX?overlay=storm_tracks")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; %s", rec.Code, rec.Body.String())
	}
	if st := e.png.seen().Overlays.StormTracks; st == nil || len(st.Cells) != 3 {
		t.Errorf("renderer got storm tracks %+v", st)
	}
	vt := scan.Timestamp(when.Add(-6 * time.Minute)).String()
	want := `"overlays":[{"name":"storm_tracks","drawn":true,"volume_time":"` + vt + `","cells":3}]`
	if h := rec.Header().Get("X-Radar-Metadata"); !strings.Contains(h, want) {
		t.Errorf("X-Radar-Metadata = %s, want it to hold %s", h, want)
	}
}

// TestNoOverlayIsByteIdentical: without overlay=, a service with overlays
// answers exactly as one without: body, metadata and ETag.
func TestNoOverlayIsByteIdentical(t *testing.T) {
	for _, target := range []string{"/v1/scan/ATX", "/v1/scan/ATX?format=geojson", "/v1/scan/ATX?encoding=base64"} {
		plain := newEnv(t).get(t, target)
		with := newEnv(t, withTracks).get(t, target)
		if with.Body.String() != plain.Body.String() {
			t.Errorf("%s: body differs", target)
		}
		for _, h := range []string{"X-Radar-Metadata", "ETag", "Content-Type", "Cache-Control"} {
			if with.Header().Get(h) != plain.Header().Get(h) {
				t.Errorf("%s: %s %q, without overlays %q", target, h, with.Header().Get(h), plain.Header().Get(h))
			}
		}
	}
}

// TestOverlayIsPartOfTheETag: the overlay set changes the tag; a repeated
// name does not.
func TestOverlayIsPartOfTheETag(t *testing.T) {
	e := newEnv(t, withTracks)
	plain := e.get(t, "/v1/scan/ATX").Header().Get("ETag")
	with := e.get(t, "/v1/scan/ATX?overlay=storm_tracks").Header().Get("ETag")
	twice := e.get(t, "/v1/scan/ATX?overlay=storm_tracks,storm_tracks").Header().Get("ETag")
	if plain == with || with != twice || with == "" {
		t.Errorf("ETags: none %s, storm_tracks %s, twice %s", plain, with, twice)
	}
	want304(t, e.getWith(t, "/v1/scan/ATX?overlay=storm_tracks", map[string]string{"If-None-Match": with}), with)
}

func TestOverlayInOpenAPI(t *testing.T) {
	rec := newEnv(t, withTracks).get(t, "/openapi.json")
	var spec struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name        string `json:"name"`
				In          string `json:"in"`
				Description string `json:"description"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	for _, p := range spec.Paths["/v1/scan/{site}"]["get"].Parameters {
		if p.Name == "overlay" && p.In == "query" {
			if !strings.Contains(p.Description, "storm_tracks") || !strings.Contains(p.Description, "storm_track_history") {
				t.Errorf("description = %q", p.Description)
			}
			return
		}
	}
	t.Error("OpenAPI has no query parameter overlay")
}

// TestOverlayHistoryAndBoth: storm_track_history is a name of its own, and
// both names report a status each, in name order, whatever order they came in.
func TestOverlayHistoryAndBoth(t *testing.T) {
	e := newEnv(t, withTracks)
	vt := scan.Timestamp(when.Add(-6 * time.Minute)).String()
	status := func(name string) string {
		return `{"name":"` + name + `","drawn":true,"volume_time":"` + vt + `","cells":3}`
	}
	for q, want := range map[string]string{
		"overlay=storm_track_history":              `"overlays":[` + status("storm_track_history") + `]`,
		"overlay=storm_tracks,storm_track_history": `"overlays":[` + status("storm_track_history") + "," + status("storm_tracks") + `]`,
	} {
		rec := e.get(t, "/v1/scan/ATX?"+q)
		if h := rec.Header().Get("X-Radar-Metadata"); rec.Code != http.StatusOK || !strings.Contains(h, want) {
			t.Errorf("%s: status %d, X-Radar-Metadata %s; want it to hold %s", q, rec.Code, h, want)
		}
	}
}
