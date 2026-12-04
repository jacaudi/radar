package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

const atParseDetail = "at must be an RFC 3339 time such as 2026-11-30T16:20:00Z (encode + as %2B)"

// atInput is a scanInput as Resolve leaves it for ?at=v.
func atInput(v string) *scanInput {
	return &scanInput{present: map[string]bool{"at": true}, raw: map[string]string{"at": v}}
}

// TestAtRejectsBadValues pins design §4.1: any value that is not an RFC 3339
// time, the empty value and an unencoded + (decoded to a space) included, is a
// 400 with the parse detail. So is the zero time, which the pipeline would
// read as no bound.
func TestAtRejectsBadValues(t *testing.T) {
	for _, q := range []string{"at=", "at=2026-11-30", "at=2026-11-30T08:20:00%2008:00", "at=yesterday", "at=0001-01-01T00:00:00Z", "at=0001-01-01T00:00:00.5Z"} {
		t.Run(q, func(t *testing.T) {
			e := newEnv(t)
			rec := e.get(t, "/v1/scan/ATX?"+q)
			b := wantEnvelope(t, rec, http.StatusBadRequest, "unsupported")
			if b.Detail != atParseDetail {
				t.Errorf("detail = %q", b.Detail)
			}
		})
	}
}

func TestAtConvertsToUTC(t *testing.T) {
	got, err := atInput("2026-11-30T20:00:00-08:00").at()
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	if got == nil || !got.Equal(want) || got.Location() != time.UTC {
		t.Errorf("at = %v, want %v in UTC", got, want)
	}
}

func TestAtTruncatesToSeconds(t *testing.T) {
	got, err := atInput("2026-11-30T16:20:00.7Z").at()
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 11, 30, 16, 20, 0, 0, time.UTC)
	if got == nil || !got.Equal(want) || got.Nanosecond() != 0 {
		t.Errorf("at = %v, want %v", got, want)
	}
}

func TestAtAbsentIsNil(t *testing.T) {
	in := &scanInput{present: map[string]bool{"require": true}, raw: map[string]string{"require": "sweep"}}
	got, err := in.at()
	if got != nil || err != nil {
		t.Errorf("at() = %v, %v; want nil, nil", got, err)
	}
}

// TestAtReachesPipeline proves the handler forwards At: an hour before the
// fake's scan time goes through the archive leg, whose window misses the
// scan, so the answer is a 404. A handler that dropped At would answer 200.
func TestAtReachesPipeline(t *testing.T) {
	e := newEnv(t)
	rec := e.get(t, "/v1/scan/ATX?at=2026-09-18T13:32:07Z")
	b := wantEnvelope(t, rec, http.StatusNotFound, "no_recent_scan")
	if want := "no l2 scan for ATX in the 20 minutes up to 2026-09-18T13:32:07Z"; b.Detail != want {
		t.Errorf("detail = %q, want %q", b.Detail, want)
	}
	if n := e.l2.newestInCalls.Load(); n != 1 {
		t.Errorf("NewestIn calls = %d, want 1", n)
	}
}

func TestAtInOpenAPI(t *testing.T) {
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
		if p.Name == "at" && p.In == "query" {
			if !strings.Contains(p.Description, "RFC 3339") {
				t.Errorf("description = %q", p.Description)
			}
			return
		}
	}
	t.Error("OpenAPI has no query parameter at")
}
