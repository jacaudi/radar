package render

import (
	"slices"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

// TestStrongestFirst ranks cells by maximum reflectivity, the product's
// list order breaking ties, and an unknown maximum (0) last (owner, issue #49).
func TestStrongestFirst(t *testing.T) {
	cells := []scan.StormCell{{ID: "A0", MaxDBZ: 50}, {ID: "B0"}, {ID: "C0", MaxDBZ: 60}, {ID: "D0", MaxDBZ: 50}, {ID: "E0", MaxDBZ: 55}}
	if got, want := StrongestFirst(cells), []int{2, 4, 0, 3, 1}; !slices.Equal(got, want) {
		t.Errorf("StrongestFirst = %v, want %v", got, want)
	}
	if got := StrongestFirst(nil); len(got) != 0 {
		t.Errorf("StrongestFirst(nil) = %v", got)
	}
}
