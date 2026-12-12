package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// An unknown product is 400 unsupported, and the detail names the products
// the source does serve (issue #48).
func TestUnknownProductIs400ListingTheValidOnes(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX?product=reflectivity")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	var body struct {
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error != "unsupported" || !strings.Contains(body.Detail, testProduct) {
		t.Errorf("error %+v, want unsupported naming %q", body, testProduct)
	}
}

func TestProductsInOpenAPI(t *testing.T) {
	e := newEnv(t)
	var spec struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(e.get(t, "/openapi.json").Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, p := range spec.Paths["/v1/scan/{site}"]["get"].Parameters {
		switch p.Name {
		case "product":
			found++
			for _, name := range []string{"base_reflectivity", "N0B", "N0Q", "velocity", "correlation_coefficient", "differential_reflectivity"} {
				if !strings.Contains(p.Description, name) {
					t.Errorf("product description lacks %s: %q", name, p.Description)
				}
			}
		case "min_dbz":
			found++
			if !strings.Contains(p.Description, "reflectivity products only") {
				t.Errorf("min_dbz description %q", p.Description)
			}
		}
	}
	if found != 2 {
		t.Errorf("found %d of the product and min_dbz parameters", found)
	}
}
