package geojson

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// probObjects are three objects: 94% and 10% inside the scan's extent bbox
// (positions with more than five decimals, to show the rounding), and 80%
// twenty degrees east of it.
func probObjects(bbox []float64) *scan.ProbSevere {
	lon, lat := (bbox[0]+bbox[2])/2, (bbox[1]+bbox[3])/2
	sq := func(lon, lat float64) [][2]float64 {
		return [][2]float64{{lon, lat}, {lon + 0.1, lat}, {lon + 0.1, lat + 0.1234567}, {lon, lat + 0.1234567}, {lon, lat}}
	}
	return &scan.ProbSevere{
		ValidTime: time.Date(2026, 6, 17, 22, 2, 41, 0, time.UTC), Product: "ProbSevere 3.0",
		Objects: []scan.ProbSevereObject{
			{ID: "502517", Ring: sq(lon, lat), Severe: 94, Hail: 89, Wind: 86, Tor: 59},
			{ID: "7", Ring: sq(lon-0.2, lat-0.15), Severe: 10, Hail: 1, Wind: 9, Tor: 0},
			{ID: "8", Ring: sq(bbox[2]+20, lat), Severe: 80},
		},
	}
}

func probFeatures(t *testing.T, payload []byte) (isobands int, layers []string, ps []trackFeature) {
	t.Helper()
	var doc struct {
		Features []trackFeature `json:"features"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	for _, f := range doc.Features {
		layer, _ := f.Properties["layer"].(string)
		if layer == "" {
			if len(layers) > 0 {
				t.Error("an isoband follows an overlay feature")
			}
			isobands++
			continue
		}
		if len(layers) == 0 || layers[len(layers)-1] != layer {
			layers = append(layers, layer)
		}
		if layer == scan.OverlayProbSevere {
			ps = append(ps, f)
		}
	}
	return isobands, layers, ps
}

// TestProbSevereFeatures: every object over the scan is a Polygon feature
// after the isobands with layer prob_severe, its ID and its four
// probabilities; under auto, low ones included (a client filters its own
// data); an object outside the scan's extent is left out (issue #50).
func TestProbSevereFeatures(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	r := newRenderer()
	plain, bbox, err := r.Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	wantBands, _, _ := probFeatures(t, plain)
	ps := probObjects(bbox)
	opts.Overlays.ProbSevere = ps
	with, _, err := r.Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	bands, _, fs := probFeatures(t, with)
	if bands != wantBands {
		t.Errorf("%d isobands, want %d", bands, wantBands)
	}
	if len(fs) != 2 || ps.InView != 2 || ps.Shown != 2 {
		t.Fatalf("%d features, in view %d, shown %d; want 2, 2, 2", len(fs), ps.InView, ps.Shown)
	}
	f := fs[0]
	if f.Type != "Feature" || f.Geometry.Type != "Polygon" {
		t.Errorf("feature %s / %s", f.Type, f.Geometry.Type)
	}
	want := map[string]any{"layer": "prob_severe", "id": "502517", "prob_severe": 94.0, "prob_hail": 89.0, "prob_wind": 86.0, "prob_tor": 59.0}
	for k, v := range want {
		if f.Properties[k] != v {
			t.Errorf("property %s = %v, want %v", k, f.Properties[k], v)
		}
	}
	var rings [][][2]float64
	if err := json.Unmarshal(f.Geometry.Coordinates, &rings); err != nil || len(rings) != 1 || len(rings[0]) != 5 {
		t.Fatalf("coordinates %s: %v", f.Geometry.Coordinates, err)
	}
	if got, want := rings[0][2][1], round5(ps.Objects[0].Ring[2][1]); got != want {
		t.Errorf("latitude %v, want %v (five decimals)", got, want)
	}
	if !bytes.Contains(with, []byte(`"id":"7"`)) {
		t.Error("the 10% object is missing under auto")
	}
}

// TestProbSevereFeaturesThreshold: an explicit prob_min filters GeoJSON too.
func TestProbSevereFeaturesThreshold(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	ps := probObjects(scanBBox(t, d, ex, opts))
	opts.Overlays.ProbSevere = ps
	opts.ProbMin = scan.ProbMin{Set: true, N: 50}
	with, _, err := newRenderer().Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, fs := probFeatures(t, with); len(fs) != 1 || fs[0].Properties["id"] != "502517" || ps.InView != 2 || ps.Shown != 1 {
		t.Errorf("%d features, in view %d, shown %d; want the 94%% object only", len(fs), ps.InView, ps.Shown)
	}
}

// TestProbSevereFeaturesWithStormTracks: the storm tracks' features come
// first, then the ProbSevere objects', one layer after the other.
func TestProbSevereFeaturesWithStormTracks(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	opts.Overlays.ProbSevere = probObjects(scanBBox(t, d, ex, opts))
	opts.Overlays.StormTracks = twoCells()
	with, _, err := newRenderer().Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, layers, _ := probFeatures(t, with); !slices.Equal(layers, []string{scan.OverlayStormTracks, scan.OverlayProbSevere}) {
		t.Errorf("layers in order %v", layers)
	}
}

// TestNoProbSevereWritesNothing: a nil overlay or one without objects leaves
// the payload as it is without overlays.
func TestNoProbSevereWritesNothing(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	r := newRenderer()
	plain, _, err := r.Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Overlays.ProbSevere = &scan.ProbSevere{}
	with, _, err := r.Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, with) {
		t.Error("an empty ProbSevere file changed the payload")
	}
}

// scanBBox is the extent of the gates the isobands draw, without a render.
func scanBBox(t *testing.T, d *scan.DecodedScan, ex []bool, _ scan.RenderOptions) []float64 {
	t.Helper()
	bbox := validBBox(d, ex)
	if len(bbox) != 4 {
		t.Fatalf("bbox %v", bbox)
	}
	return bbox
}

// TestProbSevereIgnoresFloors: which objects are written depends on the
// sweep's data, never on the floors: with every gate masked (no isobands)
// the objects over the scan are still written.
func TestProbSevereIgnoresFloors(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	ps := probObjects(scanBBox(t, d, ex, opts))
	opts.Overlays.ProbSevere = ps
	masked := make([]bool, len(ex))
	for i := range masked {
		masked[i] = true
	}
	with, _, err := newRenderer().Render(t.Context(), d, masked, opts)
	if err != nil {
		t.Fatal(err)
	}
	if bands, _, fs := probFeatures(t, with); bands != 0 || len(fs) != 2 {
		t.Errorf("%d isobands, %d objects; want 0 and 2", bands, len(fs))
	}
}

// TestProbSevereFeaturesBoundaries: auto writes a 0% object; an explicit
// threshold keeps an object exactly at it and drops one percent under.
func TestProbSevereFeaturesBoundaries(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	ps := probObjects(scanBBox(t, d, ex, opts))
	ps.Objects[0].Severe, ps.Objects[1].Severe = 30, 0
	opts.Overlays.ProbSevere = ps
	for _, c := range []struct {
		min  scan.ProbMin
		want int
	}{{scan.ProbMin{}, 2}, {scan.ProbMin{Set: true, N: 30}, 1}, {scan.ProbMin{Set: true, N: 31}, 0}, {scan.ProbMin{Set: true}, 2}} {
		opts.ProbMin = c.min
		with, _, err := newRenderer().Render(t.Context(), d, ex, opts)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, fs := probFeatures(t, with); len(fs) != c.want || ps.Shown != c.want {
			t.Errorf("%+v: %d features, shown %d; want %d", c.min, len(fs), ps.Shown, c.want)
		}
	}
}
