package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/jacaudi/radar/internal/config"
)

// versionInfo is what `radar version` reports.
type versionInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
}

// printVersion writes the version, or with asJSON the whole of info, and a
// newline.
func printVersion(w io.Writer, info versionInfo, asJSON bool) error {
	if !asJSON {
		_, err := fmt.Fprintln(w, info.Version)
		return err
	}
	return json.NewEncoder(w).Encode(info)
}

const (
	healthTimeout = 3 * time.Second
	maxPortNumber = 65535
)

// errUnhealthy is /health answering with anything but 200.
var errUnhealthy = errors.New("service unhealthy")

// healthcheck GETs /health on the service port and returns nil for a 200,
// an error for anything else. The image has no shell or curl, so its
// HEALTHCHECK runs this subcommand.
func healthcheck(ctx context.Context, lookup func(string) (string, bool)) error {
	port := strconv.Itoa(config.DefaultPort)
	if raw, ok := lookup("PORT"); ok {
		port = raw
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > maxPortNumber {
		return fmt.Errorf("PORT %q is not a port number", port)
	}
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", port)+"/health", http.NoBody)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := (&http.Client{Timeout: healthTimeout}).Do(req)
	if err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("close body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: /health answered %d", errUnhealthy, resp.StatusCode)
	}
	return nil
}
