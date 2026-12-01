package scan

import "testing"

func TestErrorCodesAreTheSixWithDistinctStatuses(t *testing.T) {
	want := map[ErrorCode]int{
		UnknownSite: 400, Unsupported: 400, NoRecentScan: 404, DecodeFailed: 502, QueueFull: 503, Internal: 500,
	}
	got := ErrorCodes()
	if len(got) != len(want) {
		t.Fatalf("ErrorCodes = %v, want %d codes", got, len(want))
	}
	for _, c := range got {
		if s, ok := want[c]; !ok || c.Status() != s {
			t.Errorf("code %q status %d, want %d (known %v)", c, c.Status(), s, ok)
		}
	}
}
