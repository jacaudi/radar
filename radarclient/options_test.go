package radarclient

import (
	"net/url"
	"testing"
	"time"
)

func TestOptions_WritePresenceIntoTheQuery(t *testing.T) {
	// Key presence in url.Values IS the "was it supplied" fact. Each option
	// writes its own key and nothing else.
	pngCases := []struct {
		name  string
		opt   PNGOption
		key   string
		value string
	}{
		{"source", WithSource(SourceL2), "source", "l2"},
		{"source_l3", WithSource(SourceL3), "source", "l3"},
		{"product", WithProduct("N0B"), "product", "N0B"},
		{"encoding_raw", WithEncoding(EncodingRaw), "encoding", "raw"},
		{"encoding_base64", WithEncoding(EncodingBase64), "encoding", "base64"},
		{"width", WithWidth(1200), "width", "1200"},
		{"height", WithHeight(900), "height", "900"},
		{"range_km", WithRangeKM(230), "range_km", "230"},
	}
	for _, tc := range pngCases {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{}
			tc.opt.applyPNG(q)
			if got := q.Get(tc.key); got != tc.value {
				t.Errorf("q[%q] = %q, want %q", tc.key, got, tc.value)
			}
			if len(q) != 1 {
				t.Errorf("query has %d keys, want exactly 1: %v", len(q), q)
			}
		})
	}

	t.Run("center_writes_both_halves", func(t *testing.T) {
		q := url.Values{}
		WithCenter(35.25, -97.5).applyPNG(q)
		if got := q.Get("center_lat"); got != "35.25" {
			t.Errorf("center_lat = %q, want 35.25", got)
		}
		if got := q.Get("center_lon"); got != "-97.5" {
			t.Errorf("center_lon = %q, want -97.5", got)
		}
		if len(q) != 2 {
			t.Errorf("query has %d keys, want 2: %v", len(q), q)
		}
	})

	t.Run("min_dbz_on_the_geojson_side", func(t *testing.T) {
		q := url.Values{}
		WithMinDBZ(20).applyGeoJSON(q)
		if got := q.Get("min_dbz"); got != "20" {
			t.Errorf("min_dbz = %q, want 20", got)
		}
	})

	t.Run("a_zero-valued_option_writes_nothing", func(t *testing.T) {
		// Each concrete option type documents its zero value as a no-op.
		q := url.Values{}
		for _, opt := range []PNGOption{SharedOption{}, PNGOnlyOption{}} {
			opt.applyPNG(q)
		}
		for _, opt := range []GeoJSONOption{SharedOption{}, GeoJSONOnlyOption{}} {
			opt.applyGeoJSON(q)
		}
		if len(q) != 0 {
			t.Errorf("query = %v, want empty", q)
		}
	})
}

func TestOptions_AbsentKeyWhenTheOptionIsNotCalled(t *testing.T) {
	// The tri-state, directly: absence of a WithX call is absence of the
	// key, and the service then supplies its own default
	// (app.py:195-200, service.py:44-47).
	q := url.Values{}
	WithSource(SourceL3).applyGeoJSON(q)
	if got := q.Get("source"); got != "l3" {
		t.Errorf(`q["source"] = %q, want l3 — a shared option must write on the GeoJSON side too`, got)
	}
	if len(q) != 1 {
		t.Errorf("query has %d keys, want exactly 1: %v", len(q), q)
	}
	for _, key := range []string{"min_dbz", "width", "height", "range_km", "center_lat", "center_lon", "product", "encoding", "view"} {
		if _, ok := q[key]; ok {
			t.Errorf("q has key %q with no option called", key)
		}
	}
}

func TestWithMinDBZ_ExplicitZeroIsSent(t *testing.T) {
	// The whole point of the mechanism: min_dbz=0 is distinguishable from
	// "not supplied". A float64 struct field could not express this.
	q := url.Values{}
	WithMinDBZ(0).applyGeoJSON(q)
	if got, ok := q["min_dbz"]; !ok || len(got) != 1 || got[0] != "0" {
		t.Errorf(`q["min_dbz"] = %v (present=%v), want ["0"]`, got, ok)
	}
}

func TestWithProduct_EmptyStringIsANoOp(t *testing.T) {
	// The service treats an empty product as unset (service.py:119), so
	// sending product= to mean "default" would be a second way to say the
	// same thing.
	q := url.Values{}
	WithProduct("").applyPNG(q)
	if len(q) != 0 {
		t.Errorf("query = %v, want empty", q)
	}
}

func TestWithRequire_WritesTheQuery(t *testing.T) {
	cases := []struct {
		name string
		req  Require
		want string
	}{
		{"sweep", RequireSweep, "sweep"},
		{"volume", RequireVolume, "volume"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Shared option: it must write on both the PNG and GeoJSON side.
			for side, apply := range map[string]func(url.Values){
				"png":     func(q url.Values) { WithRequire(tc.req).applyPNG(q) },
				"geojson": func(q url.Values) { WithRequire(tc.req).applyGeoJSON(q) },
			} {
				q := url.Values{}
				apply(q)
				if got := q.Get("require"); got != tc.want {
					t.Errorf("%s: q[require] = %q, want %q", side, got, tc.want)
				}
				if len(q) != 1 {
					t.Errorf("%s: query has %d keys, want exactly 1: %v", side, len(q), q)
				}
			}
		})
	}
}

func TestWithRequire_EmptyIsANoOp(t *testing.T) {
	// Same rule as WithProduct: empty means unset, so require= is never sent.
	q := url.Values{}
	WithRequire("").applyPNG(q)
	WithRequire("").applyGeoJSON(q)
	if _, ok := q["require"]; ok {
		t.Errorf("query = %v, want no require key", q)
	}

	// And with no WithRequire call at all.
	q = url.Values{}
	WithSource(SourceL2).applyPNG(q)
	if _, ok := q["require"]; ok {
		t.Errorf("query = %v, want no require key without WithRequire", q)
	}
}

// WithTilt is shared: both formats send tilt=n (issue #47).
func TestWithTilt_WritesTheQuery(t *testing.T) {
	for side, apply := range map[string]func(url.Values){
		"png":     func(q url.Values) { WithTilt(3).applyPNG(q) },
		"geojson": func(q url.Values) { WithTilt(3).applyGeoJSON(q) },
	} {
		q := url.Values{}
		apply(q)
		if got := q.Get("tilt"); got != "3" || len(q) != 1 {
			t.Errorf("%s: query = %v, want exactly tilt=3", side, q)
		}
	}
}

// Zero is unset, as with WithRequire: tilt= is never sent. A negative tilt
// is sent, so the service refuses it loudly as ErrUnsupported.
func TestWithTilt_ZeroIsANoOpNegativeIsSent(t *testing.T) {
	q := url.Values{}
	WithTilt(0).applyPNG(q)
	if _, ok := q["tilt"]; ok {
		t.Errorf("query = %v, want no tilt key", q)
	}
	WithTilt(-1).applyGeoJSON(q)
	if got := q.Get("tilt"); got != "-1" {
		t.Errorf("q[tilt] = %q, want -1", got)
	}
}

func TestWithAtSetsUTCSeconds(t *testing.T) {
	// An offset time is converted to UTC and its sub-second part dropped.
	at := time.Date(2026, 11, 30, 8, 20, 0, 700_000_000, time.FixedZone("PST", -8*3600))
	q := url.Values{}
	WithAt(at).applyPNG(q)
	if got, want := q.Get("at"), "2026-11-30T16:20:00Z"; got != want {
		t.Errorf("q[at] = %q, want %q", got, want)
	}
	if len(q) != 1 {
		t.Errorf("query has %d keys, want exactly 1: %v", len(q), q)
	}
}

func TestWithAtZeroIsNoOp(t *testing.T) {
	// Same rule as WithRequire: the zero value means unset, so at= is never sent.
	q := url.Values{}
	WithAt(time.Time{}).applyPNG(q)
	WithAt(time.Time{}).applyGeoJSON(q)
	if _, ok := q["at"]; ok {
		t.Errorf("query = %v, want no at key", q)
	}
}

func TestWithAtOnBothFormats(t *testing.T) {
	// Shared option: it must be accepted, and write, on both sides.
	opt := WithAt(time.Date(2026, 11, 30, 16, 20, 0, 0, time.UTC))
	for side, apply := range map[string]func(url.Values){
		"png":     func(q url.Values) { PNGOption(opt).applyPNG(q) },
		"geojson": func(q url.Values) { GeoJSONOption(opt).applyGeoJSON(q) },
	} {
		q := url.Values{}
		apply(q)
		if got, want := q.Get("at"), "2026-11-30T16:20:00Z"; got != want {
			t.Errorf("%s: q[at] = %q, want %q", side, got, want)
		}
	}
}

func TestOptions_FloatsFormatWithoutTrailingZeros(t *testing.T) {
	// 230, not 230.000000: strconv.FormatFloat(v, 'f', -1, 64).
	cases := []struct {
		in   float64
		want string
	}{
		{230, "230"},
		{150.5, "150.5"},
		{-97.27779, "-97.27779"},
		{0, "0"},
		{-32, "-32"},
	}
	for _, tc := range cases {
		if got := formatFloat(tc.in); got != tc.want {
			t.Errorf("formatFloat(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got, want := SourceL2.String(), "l2"; got != want {
		t.Errorf("SourceL2.String() = %q, want %q", got, want)
	}
	if got, want := EncodingBase64.String(), "base64"; got != want {
		t.Errorf("EncodingBase64.String() = %q, want %q", got, want)
	}
}

func TestWithOverlays_WritesACommaSeparatedList(t *testing.T) {
	// Shared option: it must be accepted, and write, on both sides.
	opt := WithOverlays(OverlayStormTracks, "probsevere")
	for side, apply := range map[string]func(url.Values){
		"png":     func(q url.Values) { PNGOption(opt).applyPNG(q) },
		"geojson": func(q url.Values) { GeoJSONOption(opt).applyGeoJSON(q) },
	} {
		q := url.Values{}
		apply(q)
		if got, want := q.Get("overlay"), "probsevere,storm_tracks"; got != want {
			t.Errorf("%s: q[overlay] = %q, want %q", side, got, want)
		}
		if len(q) != 1 {
			t.Errorf("%s: query has %d keys, want exactly 1: %v", side, len(q), q)
		}
	}
}

func TestWithOverlays_NoneIsANoOp(t *testing.T) {
	// Same rule as WithRequire: no overlay means unset, so overlay= is never
	// sent; the service refuses an empty value.
	q := url.Values{}
	WithOverlays().applyPNG(q)
	WithOverlays().applyGeoJSON(q)
	if _, ok := q["overlay"]; ok {
		t.Errorf("query = %v, want no overlay key", q)
	}
}

func TestWithOverlays_SortsAndDropsRepeats(t *testing.T) {
	// One set, one URL: a cache keys on the URL (docs/schema/scan-http-caching.md).
	q := url.Values{}
	WithOverlays("b", OverlayStormTracks, "b").applyPNG(q)
	if got, want := q.Get("overlay"), "b,storm_tracks"; got != want {
		t.Errorf("q[overlay] = %q, want %q", got, want)
	}
}

func TestWithOverlays_StormTrackHistory(t *testing.T) {
	q := url.Values{}
	WithOverlays(OverlayStormTracks, OverlayStormTrackHistory).applyPNG(q)
	if got, want := q.Get("overlay"), "storm_track_history,storm_tracks"; got != want {
		t.Errorf("q[overlay] = %q, want %q", got, want)
	}
}

func TestWithTrackLimit(t *testing.T) {
	for _, c := range []struct {
		l    TrackLimit
		want string
	}{{TrackLimitAuto, "auto"}, {TrackLimitAll, "all"}, {TrackLimitN(5), "5"}} {
		q := url.Values{}
		WithTrackLimit(c.l).applyGeoJSON(q)
		if got := q.Get("track_limit"); got != c.want {
			t.Errorf("q[track_limit] = %q, want %q", got, c.want)
		}
	}
	q := url.Values{}
	WithTrackLimit("").applyPNG(q)
	if _, ok := q["track_limit"]; ok {
		t.Errorf("an empty limit was sent: %v", q)
	}
}

func TestWithProbMin(t *testing.T) {
	for _, c := range []struct {
		m    ProbMin
		want string
	}{{ProbMinAuto, "auto"}, {ProbMinPercent(0), "0"}, {ProbMinPercent(50), "50"}} {
		q := url.Values{}
		WithProbMin(c.m).applyPNG(q)
		if got := q.Get("prob_min"); got != c.want {
			t.Errorf("q[prob_min] = %q, want %q", got, c.want)
		}
	}
	q := url.Values{}
	WithProbMin("").applyGeoJSON(q)
	if _, ok := q["prob_min"]; ok {
		t.Errorf("an empty threshold was sent: %v", q)
	}
	q = url.Values{}
	WithOverlays(OverlayProbSevere, OverlayStormTracks).applyPNG(q)
	if got := q.Get("overlay"); got != "prob_severe,storm_tracks" {
		t.Errorf("q[overlay] = %q", got)
	}
}
