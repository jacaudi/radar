package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const tiltParseDetail = "tilt must be a whole number of 1 or more, such as tilt=2"

// Tests of the tilt query parameter (issue #47).

// Any value that is not a whole number of 1 or more, the empty value
// included, is a 400 naming the valid form, before anything is fetched.
func TestTiltRejectsBadValues(t *testing.T) {
	for _, q := range []string{"tilt=", "tilt=0", "tilt=-1", "tilt=1.5", "tilt=two", "tilt=%2B2", "tilt=02", "tilt=99999999999999999999"} {
		t.Run(q, func(t *testing.T) {
			e := newEnv(t)
			rec := e.get(t, "/v1/scan/ATX?"+q)
			b := wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
			if b.Detail != tiltParseDetail {
				t.Errorf("detail = %q", b.Detail)
			}
			if n := e.l2.latest.Load(); n != 0 {
				t.Errorf("Latest called %d times", n)
			}
		})
	}
}

// The served tilt is in the metadata header of PNG and GeoJSON and in the
// base64 body; a tilt has its own ETag, and tilt=1 is the default's.
func TestTiltReachesTheMetadataAndTheETag(t *testing.T) {
	e := newEnv(t)
	base := e.get(t, "/v1/scan/ATX")
	if !strings.Contains(base.Header().Get("X-Radar-Metadata"), `"tilt":1`) {
		t.Errorf("default metadata lacks tilt 1: %s", base.Header().Get("X-Radar-Metadata"))
	}
	if one := e.get(t, "/v1/scan/ATX?tilt=1"); one.Header().Get("ETag") != base.Header().Get("ETag") {
		t.Errorf("tilt=1 ETag %s, default %s", one.Header().Get("ETag"), base.Header().Get("ETag"))
	}
	for _, q := range []string{"format=png", "format=geojson"} {
		rec := e.get(t, "/v1/scan/ATX?tilt=3&"+q)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d; %s", q, rec.Code, rec.Body.String())
		}
		if h := rec.Header().Get("X-Radar-Metadata"); !strings.Contains(h, `"tilt":3`) {
			t.Errorf("%s: metadata lacks tilt 3: %s", q, h)
		}
		if rec.Header().Get("ETag") == base.Header().Get("ETag") {
			t.Errorf("%s: tilt 3 shares the default's ETag", q)
		}
	}
	rec := e.get(t, "/v1/scan/ATX?tilt=3&encoding=base64")
	var body struct {
		Metadata struct {
			Tilt int `json:"tilt"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Metadata.Tilt != 3 {
		t.Errorf("base64 body tilt = %d, %v; want 3", body.Metadata.Tilt, err)
	}
}

func TestTiltInOpenAPI(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/openapi.json")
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
		if p.Name == "tilt" && p.In == "query" {
			for _, want := range []string{"1 is the lowest", "N0B, NAB, N1B, NBB, N2B, N3B"} {
				if !strings.Contains(p.Description, want) {
					t.Errorf("description %q lacks %q", p.Description, want)
				}
			}
			return
		}
	}
	t.Error("OpenAPI has no query parameter tilt")
}
