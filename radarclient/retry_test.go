package radarclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// attemptCountingServer answers with a scripted status sequence, repeating
// the last entry once the script runs out, and counts requests.
//
// Retry-After: 0 on every response keeps the test fast: the ported
// backoffFor honours an integer Retry-After for ANY status, so a 4-attempt
// row costs no wall-clock instead of ~3s at the 1s default backoff.
func attemptCountingServer(t *testing.T, seen *atomic.Int32, statuses ...int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i := int(seen.Add(1)) - 1
		status := statuses[len(statuses)-1]
		if i < len(statuses) {
			status = statuses[i]
		}
		w.Header().Set("Retry-After", "0")
		if status == 200 {
			w.Header().Set("X-Radar-Metadata", testEnvelope)
			_, _ = w.Write(testPayload)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"internal","detail":"internal error"}`))
	}))
}

func TestRetryTable_ThroughTheRealStack(t *testing.T) {
	cases := []struct {
		name     string
		statuses []int
		want     int32
	}{
		// Every row of design §6.2, homogeneous.
		{"400_is_deterministic", []int{400}, 1},
		{"404_is_deterministic", []int{404}, 1},
		{"502_replays_the_same_bytes", []int{502}, 1},
		{"503_queue_full_gets_2", []int{503}, 2},
		{"500_internal_gets_4", []int{500}, 4},
		{"408_is_transient", []int{408}, 4},
		{"429_is_transient", []int{429}, 4},
		{"504_is_dropped_from_the_stock_set", []int{504}, 1},
		// The default row.
		{"401_default_row", []int{401}, 1},
		{"403_default_row", []int{403}, 1},
		{"501_default_row", []int{501}, 1},
		{"505_default_row", []int{505}, 1},
		{"200_terminates_immediately", []int{200}, 1},
		// The three mixed sequences named in §6.2 rule 3: the budget is
		// the one belonging to the response that just arrived.
		{"503_then_500s_runs_to_four", []int{503, 500, 500, 500}, 4},
		{"500_then_503_stops_at_two", []int{500, 503}, 2},
		{"500,500,503_stops_at_three", []int{500, 500, 503}, 3},
		// And a recovery.
		{"500,500,200_succeeds_on_the_third", []int{500, 500, 200}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seen atomic.Int32
			srv := attemptCountingServer(t, &seen, tc.statuses...)
			defer srv.Close()

			// cfg.Transport is deliberately NIL: this must exercise the
			// stack New builds, not internal/httpretry in isolation.
			c, err := New(Config{BaseURL: srv.URL, Timeout: 5 * time.Second})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			scan, err := c.PNG(t.Context(), "TLX")

			last := tc.statuses[min(int(tc.want), len(tc.statuses))-1]
			if last == 200 {
				if err != nil {
					t.Fatalf("PNG: %v", err)
				}
				if scan == nil {
					t.Fatal("scan is nil on a 200")
				}
			} else {
				if err == nil {
					t.Fatalf("got no error for status %d, want one", last)
				}
				var apiErr *APIError
				if !errors.As(err, &apiErr) {
					t.Fatalf("errors.As did not yield *APIError; err = %v", err)
				}
				if apiErr.Status != last {
					t.Errorf("Status = %d, want the last response %d", apiErr.Status, last)
				}
			}
			if got := seen.Load(); got != tc.want {
				t.Errorf("server saw %d attempts, want %d", got, tc.want)
			}
		})
	}
}
