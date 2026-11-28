package radar

import "testing"

// The table is compile-time embedded content, so a load failure is
// unreachable for any consumer of a build that passed this test. That is
// what makes the panic in mustParseSites acceptable (design §8).
func TestLoadSites_Has163Entries(t *testing.T) {
	tbl := loadSites()
	if got := len(tbl.ordered); got != 163 {
		t.Fatalf("len(ordered) = %d, want 163", got)
	}
}

func TestLoadSites_IndexesBothIdentifierForms(t *testing.T) {
	tbl := loadSites()
	// Two entries per site: the 3-char code and the 4-char ICAO. They never
	// collide, so the index is exactly twice the table.
	if got, want := len(tbl.index), 2*len(tbl.ordered); got != want {
		t.Fatalf("len(index) = %d, want %d", got, want)
	}
	for _, key := range []string{"TLX", "KTLX", "ABC", "PABC"} {
		if _, ok := tbl.index[key]; !ok {
			t.Errorf("index is missing %q", key)
		}
	}
}
