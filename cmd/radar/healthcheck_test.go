package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func portOf(t *testing.T, rawURL string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(rawURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func probe(t *testing.T, port string) error {
	t.Helper()
	return dispatch(t.Context(), []string{"healthcheck"}, lookupFrom(map[string]string{"PORT": port}), &bytes.Buffer{})
}

func TestHealthcheckSubcommand(t *testing.T) {
	t.Run("healthy_succeeds", func(t *testing.T) {
		var path string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path = r.URL.Path
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		if err := probe(t, portOf(t, srv.URL)); err != nil || path != "/health" {
			t.Errorf("err = %v, path = %q; want nil, /health", err, path)
		}
	})
	t.Run("unhealthy_fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()
		if err := probe(t, portOf(t, srv.URL)); !errors.Is(err, errUnhealthy) {
			t.Errorf("err = %v, want errUnhealthy", err)
		}
	})
	t.Run("nothing_listening_fails", func(t *testing.T) {
		l := loopback(t)
		port := portOf(t, "http://"+l.Addr().String())
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if err := probe(t, port); err == nil {
			t.Error("err = nil, want a connection failure")
		}
	})
	t.Run("bad_port_fails", func(t *testing.T) {
		if err := probe(t, "x"); err == nil {
			t.Error("err = nil, want a refusal of PORT=x")
		}
	})
}

func TestVersionJSON(t *testing.T) {
	info := versionInfo{Version: "1.2.3", Commit: "abc1234", Date: "2026-11-30"}
	var plain, js bytes.Buffer
	if err := printVersion(&plain, info, false); err != nil {
		t.Fatal(err)
	}
	if plain.String() != "1.2.3\n" {
		t.Errorf("plain = %q", plain.String())
	}
	if err := printVersion(&js, info, true); err != nil {
		t.Fatal(err)
	}
	if want := `{"version":"1.2.3","commit":"abc1234","date":"2026-11-30"}` + "\n"; js.String() != want {
		t.Errorf("json = %q, want %q", js.String(), want)
	}
	var back map[string]string
	if err := json.Unmarshal(js.Bytes(), &back); err != nil || len(back) != 3 {
		t.Errorf("json does not round-trip: %v %v", back, err)
	}
}

// Ports service/tests/test_version.py: the build default is "development".
func TestVersionDefaultsToDevelopment(t *testing.T) {
	if version != "development" {
		t.Errorf("version = %q, want development", version)
	}
}

func TestDispatch(t *testing.T) {
	var out bytes.Buffer
	if err := dispatch(t.Context(), []string{"version", "--json"}, lookupFrom(nil), &out); err != nil || !strings.Contains(out.String(), `"version"`) {
		t.Errorf("version --json: err %v, out %q", err, out.String())
	}
	err := dispatch(t.Context(), []string{"version", "--bogus"}, lookupFrom(nil), &out)
	if _, ok := errors.AsType[usageError](err); !ok {
		t.Errorf("version --bogus: err = %v, want a usageError", err)
	}
	err = dispatch(t.Context(), nil, lookupFrom(map[string]string{"PORT": "0x10"}), &out)
	//nolint:tricorder // the contract under test is that a bad environment names the variable (Review Focus 4)
	if err == nil || !strings.Contains(err.Error(), "PORT") {
		t.Errorf("serve with a bad environment: err = %v, want one naming PORT", err)
	}
}

// PORT goes through the service's own parser: a value the service accepts
// (Python's int() strips whitespace) is a value the probe must accept.
func TestHealthcheckReadsPortLikeTheService(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	if err := probe(t, " "+portOf(t, srv.URL)); err != nil {
		t.Errorf("PORT with a leading space: %v, want a healthy probe", err)
	}
	for _, bad := range []string{"", "0x10", "0", "70000"} {
		//nolint:tricorder // the contract under test is that a bad PORT names the variable (Review Focus 4)
		if err := probe(t, bad); err == nil || !strings.Contains(err.Error(), "PORT") {
			t.Errorf("PORT=%q: err = %v, want a refusal naming PORT", bad, err)
		}
	}
}
