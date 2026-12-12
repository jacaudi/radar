package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/pipeline"
	"github.com/jacaudi/radar/internal/scan"
)

// probSevereOverlay always matches one file of two objects, two minutes
// before the scan; the renderer double reports one drawn.
type probSevereOverlay struct{}

func (probSevereOverlay) Match(_ context.Context, ref scan.Ref) (*scan.Ref, error) {
	at := ref.ScanTime.Add(-2 * time.Minute)
	return &scan.Ref{Identity: "ProbSevere/" + at.Format("20060102_150405"), ScanTime: at}, nil
}

func (probSevereOverlay) Load(_ context.Context, m scan.Ref, names []string, dst *scan.Overlays) ([]scan.OverlayStatus, error) {
	ps := &scan.ProbSevere{ValidTime: m.ScanTime, Product: "ProbSevere 3.0", Objects: make([]scan.ProbSevereObject, 2), InView: 2, Shown: 1}
	dst.ProbSevere = ps
	sts := make([]scan.OverlayStatus, len(names))
	for i, n := range names {
		sts[i] = scan.ProbSevereStatus(n, ps.ValidTime, ps.Product, &ps.InView, &ps.Shown)
	}
	return sts, nil
}

func withProbSevere(ec *envCfg) {
	withTracks(ec)
	ec.pipelineOpts = append(ec.pipelineOpts, pipeline.WithOverlay(probSevereOverlay{}, scan.OverlayProbSevere))
}

// TestProbSevereIsDrawnAndReported: overlay=prob_severe reaches the renderer
// and the metadata reports the file and the counts (issue #50).
func TestProbSevereIsDrawnAndReported(t *testing.T) {
	e := newEnv(t, withProbSevere)
	rec := e.get(t, "/v1/scan/ATX?overlay=prob_severe")
	want := `"overlays":[{"name":"prob_severe","drawn":true,"valid_time":"` + scan.Timestamp(when.Add(-2*time.Minute)).String() +
		`","product":"ProbSevere 3.0","objects":2,"shown":1}]`
	if h := rec.Header().Get("X-Radar-Metadata"); rec.Code != http.StatusOK || !strings.Contains(h, want) {
		t.Errorf("status %d, X-Radar-Metadata %s; want it to hold %s", rec.Code, h, want)
	}
	if e.png.seen().Overlays.ProbSevere == nil {
		t.Error("the renderer got no ProbSevere objects")
	}
	b := wantEnvelope(t, e.get(t, "/v1/scan/ATX?overlay=probsevere"), http.StatusBadRequest, "unsupported")
	if b.Detail != "overlay must be a comma-separated list of [prob_severe storm_track_history storm_tracks]" {
		t.Errorf("detail %q", b.Detail)
	}
}

// TestProbMinValues: anything but auto or 0-100 is a 400; so is prob_min
// without the ProbSevere overlay.
func TestProbMinValues(t *testing.T) {
	const detail = "prob_min must be auto or a whole number from 0 to 100"
	for _, q := range []string{"prob_min=", "prob_min=101", "prob_min=-1", "prob_min=05", "prob_min=Auto", "prob_min=30%25", "prob_min=all"} {
		e := newEnv(t, withProbSevere)
		b := wantEnvelope(t, e.get(t, "/v1/scan/ATX?overlay=prob_severe&"+q), http.StatusBadRequest, "unsupported")
		if b.Detail != detail {
			t.Errorf("%s: detail %q", q, b.Detail)
		}
	}
	e := newEnv(t, withProbSevere)
	b := wantEnvelope(t, e.get(t, "/v1/scan/ATX?overlay=storm_tracks&prob_min=30"), http.StatusBadRequest, "unsupported")
	if b.Detail != "[prob_min] needs overlay=prob_severe" {
		t.Errorf("without the overlay: detail %q", b.Detail)
	}
	for q, want := range map[string]scan.ProbMin{
		"prob_min=auto": {}, "prob_min=0": {Set: true}, "prob_min=100": {Set: true, N: 100},
	} {
		rec := e.get(t, "/v1/scan/ATX?overlay=prob_severe&"+q)
		if rec.Code != http.StatusOK || e.png.seen().ProbMin != want {
			t.Errorf("%s: status %d, renderer threshold %+v, want %+v", q, rec.Code, e.png.seen().ProbMin, want)
		}
	}
}

func TestProbSevereInOpenAPI(t *testing.T) {
	body := newEnv(t, withProbSevere).get(t, "/openapi.json").Body.String()
	if !strings.Contains(body, `"name":"prob_min"`) || !strings.Contains(body, "prob_severe") {
		t.Error("OpenAPI does not document prob_min and prob_severe")
	}
}
