package render

import (
	"cmp"
	"slices"

	"github.com/jacaudi/radar/internal/scan"
)

// StrongestFirst is the order in which a storm-track overlay keeps cells
// under a track limit: the indices of cells by maximum reflectivity, highest
// first, the product's list order breaking ties (owner, issue #49). A cell
// whose maximum is unknown (0) comes last. Both renderers rank by it.
func StrongestFirst(cells []scan.StormCell) []int {
	idx := make([]int, len(cells))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int { return cmp.Compare(cells[b].MaxDBZ, cells[a].MaxDBZ) })
	return idx
}
