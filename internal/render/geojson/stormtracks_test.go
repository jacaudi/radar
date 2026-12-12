package geojson

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

// trackFeature is an overlay feature as a client reads it.
type trackFeature struct {
	Type     string `json:"type"`
	Geometry struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	} `json:"geometry"`
	Properties map[string]any `json:"properties"`
}

// twoCells are A0, with two past positions and three forecasts, and B0, a
// NEW cell, both tracks drawn; positions carry more than five decimals to
// show the rounding.
func twoCells() *scan.StormTracks {
	return &scan.StormTracks{
		VolumeTime: time.Date(2026, 12, 11, 20, 13, 40, 0, time.UTC),
		Forecast:   true, History: true,
		Cells: []scan.StormCell{
			{
				ID: "A0", MaxDBZ: 57, Current: [2]float64{-97.1234567, 35.7654321},
				Past:     [][2]float64{{-97.2, 35.8}, {-97.3, 35.85}},
				Forecast: [][2]float64{{-97.0, 35.7}, {-96.9, 35.65}, {-96.8, 35.6}},
			},
			{ID: "B0", Current: [2]float64{-98, 36}},
		},
	}
}

func overlayFeatures(t *testing.T, payload []byte) (isobands int, tracks []trackFeature) {
	t.Helper()
	var doc struct {
		Features []trackFeature `json:"features"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	for _, f := range doc.Features {
		if f.Properties["layer"] == scan.OverlayStormTracks {
			tracks = append(tracks, f)
		} else {
			if len(tracks) > 0 {
				t.Error("an isoband follows an overlay feature")
			}
			isobands++
		}
	}
	return isobands, tracks
}

// TestStormTrackFeaturesFollowTheIsobands: the tracks are Point and
// LineString features in the same features array, after the isobands, each
// with layer storm_tracks; the isobands are exactly those of a render
// without the overlay (owner, issue #49).
func TestStormTrackFeaturesFollowTheIsobands(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	r := newRenderer()
	plain, _, err := r.Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.Overlays.StormTracks = twoCells()
	with, _, err := r.Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	// The plain document's features, then the overlay's, then the same metadata.
	head := plain[:bytes.LastIndex(plain, []byte(`],"metadata":`))]
	if !bytes.HasPrefix(with, head) || !bytes.HasSuffix(with, plain[len(head):]) {
		t.Fatal("the overlay changed the isobands or the metadata")
	}
	isobands, tracks := overlayFeatures(t, with)
	if isobands == 0 {
		t.Fatal("no isobands")
	}
	type want struct {
		geom, kind, id string
		minutes        any // nil: no minutes property
		coords         string
	}
	wants := []want{
		{"Point", "current", "A0", 0.0, `[-97.12346,35.76543]`},
		{"LineString", "past_track", "A0", nil, `[[-97.12346,35.76543],[-97.2,35.8],[-97.3,35.85]]`},
		{"Point", "past", "A0", nil, `[-97.2,35.8]`},
		{"Point", "past", "A0", nil, `[-97.3,35.85]`},
		{"LineString", "forecast_track", "A0", nil, `[[-97.12346,35.76543],[-97,35.7],[-96.9,35.65],[-96.8,35.6]]`},
		{"Point", "forecast", "A0", 15.0, `[-97,35.7]`},
		{"Point", "forecast", "A0", 30.0, `[-96.9,35.65]`},
		{"Point", "forecast", "A0", 45.0, `[-96.8,35.6]`},
		{"Point", "current", "B0", 0.0, `[-98,36]`},
	}
	if len(tracks) != len(wants) {
		t.Fatalf("%d overlay features, want %d", len(tracks), len(wants))
	}
	for i, w := range wants {
		f := tracks[i]
		p := f.Properties
		if f.Type != "Feature" || f.Geometry.Type != w.geom || p["kind"] != w.kind || p["storm_id"] != w.id ||
			!reflect.DeepEqual(p["minutes"], w.minutes) || string(f.Geometry.Coordinates) != w.coords {
			t.Errorf("feature %d = %s %s %v, want %+v", i, f.Geometry.Type, f.Geometry.Coordinates, p, w)
		}
	}
}

// TestStormTracksInAnEmptyCollection: a clear sky still carries the tracks.
func TestStormTracksInAnEmptyCollection(t *testing.T) {
	d, _, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	for i := range d.REF {
		d.REF[i] = float32(math.NaN())
	}
	opts.Overlays.StormTracks = twoCells()
	payload, bbox, err := newRenderer().Render(t.Context(), d, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if isobands, tracks := overlayFeatures(t, payload); isobands != 0 || len(tracks) != 9 || bbox != nil {
		t.Errorf("%d isobands, %d overlay features, bbox %v; want 0, 9, nil", isobands, len(tracks), bbox)
	}
}

// TestNoStormTracksAddNothing: a volume with no cells writes the same bytes
// as no overlay, in both the full and the empty collection.
func TestNoStormTracksAddNothing(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	r := newRenderer()
	for _, clear := range []bool{false, true} {
		if clear {
			ex = nil
			for i := range d.REF {
				d.REF[i] = float32(math.NaN())
			}
		}
		opts.Overlays.StormTracks = nil
		plain, _, err := r.Render(t.Context(), d, ex, opts)
		if err != nil {
			t.Fatal(err)
		}
		opts.Overlays.StormTracks = &scan.StormTracks{}
		empty, _, err := r.Render(t.Context(), d, ex, opts)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(plain, empty) {
			t.Errorf("clear %v: a volume with no cells changed the document", clear)
		}
	}
}

// TestStormTrackFeaturesFollowTheNames: storm_tracks writes the current
// positions and the forecasts, storm_track_history the current positions
// and the past tracks (owner, issue #49, 2026-12-12).
func TestStormTrackFeaturesFollowTheNames(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	for _, c := range []struct {
		forecast, history bool
		kinds             map[string]int
	}{
		{true, false, map[string]int{"current": 2, "forecast_track": 1, "forecast": 3}},
		{false, true, map[string]int{"current": 2, "past_track": 1, "past": 2}},
	} {
		st := twoCells()
		st.Forecast, st.History = c.forecast, c.history
		opts.Overlays.StormTracks = st
		payload, _, err := newRenderer().Render(t.Context(), d, ex, opts)
		if err != nil {
			t.Fatal(err)
		}
		_, tracks := overlayFeatures(t, payload)
		got := map[string]int{}
		for _, f := range tracks {
			kind, _ := f.Properties["kind"].(string)
			got[kind]++
		}
		if !reflect.DeepEqual(got, c.kinds) {
			t.Errorf("forecast %v history %v: kinds %v, want %v", c.forecast, c.history, got, c.kinds)
		}
	}
}

// TestCurrentPointsCarryMaxDBZ: every current point has max_dbz, null when
// the product gave none.
func TestCurrentPointsCarryMaxDBZ(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	opts.Overlays.StormTracks = twoCells()
	payload, _, err := newRenderer().Render(t.Context(), d, ex, opts)
	if err != nil {
		t.Fatal(err)
	}
	_, tracks := overlayFeatures(t, payload)
	got := map[string]any{}
	for _, f := range tracks {
		v, has := f.Properties["max_dbz"]
		if f.Properties["kind"] != "current" {
			if has {
				t.Errorf("a %v feature has max_dbz", f.Properties["kind"])
			}
			continue
		}
		if !has {
			t.Errorf("current point of %v has no max_dbz", f.Properties["storm_id"])
		}
		id, _ := f.Properties["storm_id"].(string)
		got[id] = v
	}
	if want := map[string]any{"A0": 57.0, "B0": nil}; !reflect.DeepEqual(got, want) {
		t.Errorf("max_dbz = %v, want %v", got, want)
	}
}

// TestGeoJSONTrackLimit: auto and all keep every cell; n keeps the n
// strongest; Shown counts the cells written (owner, issue #49).
func TestGeoJSONTrackLimit(t *testing.T) {
	d, ex, opts := clippedScan(t, "tlx-n0b", floorDBZ)
	for _, c := range []struct {
		limit scan.TrackLimit
		want  []string
	}{
		{scan.TrackLimit{}, []string{"A0", "B0", "C0"}},
		{scan.TrackLimit{All: true}, []string{"A0", "B0", "C0"}},
		{scan.TrackLimit{N: 2}, []string{"A0", "C0"}},
		{scan.TrackLimit{N: 1}, []string{"C0"}},
	} {
		st := &scan.StormTracks{Forecast: true, Cells: []scan.StormCell{
			{ID: "A0", MaxDBZ: 50, Current: [2]float64{-97, 35}},
			{ID: "B0", MaxDBZ: 40, Current: [2]float64{-98, 36}},
			{ID: "C0", MaxDBZ: 60, Current: [2]float64{-99, 37}},
		}}
		opts.Overlays.StormTracks, opts.TrackLimit = st, c.limit
		payload, _, err := newRenderer().Render(t.Context(), d, ex, opts)
		if err != nil {
			t.Fatal(err)
		}
		_, tracks := overlayFeatures(t, payload)
		var got []string
		for _, f := range tracks {
			id, _ := f.Properties["storm_id"].(string)
			got = append(got, id)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) || st.Shown != len(c.want) {
			t.Errorf("%+v: cells %v (shown %d), want %v", c.limit, got, st.Shown, c.want)
		}
	}
}
