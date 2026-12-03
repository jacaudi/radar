package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestRequireEmptyIs400 pins design §4.1: an empty require is a 400 with the
// design's detail text, not a Huma-level rejection.
func TestRequireEmptyIs400(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX?require=")
	b := wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
	if b.Detail != "require must be sweep or volume" {
		t.Errorf("detail = %q", b.Detail)
	}
}

func TestRequireUnknownIs400(t *testing.T) {
	for _, v := range []string{"bogus", "Sweep"} {
		t.Run(v, func(t *testing.T) {
			e := newEnv(t)
			rec := e.get(t, "/v1/scan/ATX?require="+v)
			b := wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
			if b.Detail != "require must be sweep or volume" {
				t.Errorf("detail = %q", b.Detail)
			}
		})
	}
}

// TestRequireVolumePassesThrough proves the handler forwards the value: the
// fake's ref is complete, so volume is served at rung 1 and counted.
func TestRequireVolumePassesThrough(t *testing.T) {
	e := newEnv(t)
	if body := e.scrape(t); hasLine(body, "radar_require_served_total{") {
		t.Fatalf("counter present before any require request:\n%s", body)
	}
	if rec := e.get(t, "/v1/scan/ATX"); rec.Code != http.StatusOK {
		t.Fatalf("no require: status = %d; %s", rec.Code, rec.Body.String())
	}
	if hasLine(e.scrape(t), "radar_require_served_total{") {
		t.Error("counter present for a request without require")
	}

	rec := e.get(t, "/v1/scan/ATX?require=volume")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; %s", rec.Code, rec.Body.String())
	}
	if h := rec.Header().Get("X-Radar-Metadata"); !strings.Contains(h, `"complete":true`) {
		t.Errorf("X-Radar-Metadata lacks complete:true: %s", h)
	}
	if !hasLine(e.scrape(t), "radar_require_served_total{", `require="volume"`, `rung="newest"`, "} 1") {
		t.Errorf("no counter line for require=volume rung=newest:\n%s", e.scrape(t))
	}
}

func TestRequireInOpenAPI(t *testing.T) {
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
		if p.Name == "require" && p.In == "query" {
			if !strings.Contains(p.Description, "sweep") || !strings.Contains(p.Description, "volume") {
				t.Errorf("description = %q", p.Description)
			}
			return
		}
	}
	t.Error("OpenAPI has no query parameter require")
}
