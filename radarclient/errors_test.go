package radarclient

import (
	"errors"
	"testing"
)

func TestAPIError_ErrorString(t *testing.T) {
	err := &APIError{Code: "queue_full", Detail: "render queue is full", Status: 503}
	want := "radar: queue_full (HTTP 503): render queue is full"
	if got := err.Error(); got != want { //nolint:tricorder // errstrcmp: the rendered message is the contract under test
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestAPIError_UnwrapsToTheMatchingSentinel(t *testing.T) {
	// The closed set from errors.py:22-31. Six codes, five distinct
	// statuses — unknown_site and unsupported share 400.
	cases := []struct {
		code     string
		status   int
		sentinel error
	}{
		{"unknown_site", 400, ErrUnknownSite},
		{"unsupported", 400, ErrUnsupported},
		{"no_recent_scan", 404, ErrNoRecentScan},
		{"decode_failed", 502, ErrDecodeFailed},
		{"queue_full", 503, ErrQueueFull},
		{"internal", 500, ErrInternal},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			var err error = &APIError{Code: tc.code, Detail: "d", Status: tc.status}
			if !errors.Is(err, tc.sentinel) {
				t.Errorf("errors.Is(%q, %v) = false, want true", tc.code, tc.sentinel)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatal("errors.As did not yield *APIError")
			}
			if apiErr.Code != tc.code || apiErr.Status != tc.status || apiErr.Detail != "d" {
				t.Errorf("fields = %+v, want code=%q status=%d detail=%q",
					apiErr, tc.code, tc.status, "d")
			}
		})
	}
}

func TestAPIError_UnrecognizedCodeUnwrapsToInternal(t *testing.T) {
	// A seventh code must never become a seventh sentinel invented at
	// runtime, and must never yield a nil error. The received Code is
	// preserved so a caller can log it.
	var err error = &APIError{Code: "teapot", Detail: "short and stout", Status: 418}
	if !errors.Is(err, ErrInternal) {
		t.Error("errors.Is(unrecognized, ErrInternal) = false, want true")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatal("errors.As did not yield *APIError")
	}
	if apiErr.Code != "teapot" {
		t.Errorf("Code = %q, want %q preserved", apiErr.Code, "teapot")
	}
}

func TestSentinels_AreMutuallyDistinct(t *testing.T) {
	all := []error{ErrUnknownSite, ErrNoRecentScan, ErrDecodeFailed, ErrUnsupported, ErrQueueFull, ErrInternal}
	for i := range all {
		for j := i + 1; j < len(all); j++ {
			if errors.Is(all[i], all[j]) {
				t.Errorf("sentinel %d and %d are the same error: %v", i, j, all[i])
			}
		}
	}
}
