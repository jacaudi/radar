package clutter

import (
	"context"
	"fmt"

	"github.com/jacaudi/radar/internal/scan"
)

// objectFloorDBZ is despeckle_field's default object threshold: a gate below
// it never belongs to an object.
const objectFloorDBZ = -100

// despeckleField excludes, in place, every connected object of included gates
// smaller than size gates. It ports Py-ART 2.2.5 correct/despeckle.py
// despeckle_field and find_objects for one sweep.
func despeckleField(ctx context.Context, d *scan.DecodedScan, excluded []bool, size int) error {
	rays, gates := d.NRays(), d.NGates
	if size <= 1 || rays == 0 || gates == 0 {
		return nil // every object has at least one gate
	}
	object := make([]bool, len(excluded))
	for i, x := range excluded {
		object[i] = !x && float64(d.REF[i]) >= objectFloorDBZ
	}
	var labels []int32
	var err error
	if d.Spans360() {
		labels, err = labelPeriodic(ctx, object, rays, gates)
	} else {
		labels, _, err = label(ctx, object, rays, gates)
	}
	if err != nil {
		return err
	}
	counts := make(map[int32]int)
	for i, l := range labels {
		if l > 0 && !excluded[i] {
			counts[l]++
		}
	}
	for i, l := range labels {
		if l > 0 && !excluded[i] && counts[l] < size {
			excluded[i] = true
		}
	}
	return nil
}

// labelPeriodic ports _adjust_for_periodic_boundary: it labels the sweep
// appended to itself, merges each object of the second copy's first ray into
// the smallest label found at the same gates of the first copy's first ray,
// and returns the labels of the first copy.
func labelPeriodic(ctx context.Context, object []bool, rays, gates int) ([]int32, error) {
	doubled := make([]bool, 0, 2*len(object))
	doubled = append(doubled, object...)
	doubled = append(doubled, object...)
	labels, n, err := label(ctx, doubled, 2*rays, gates)
	if err != nil {
		return nil, err
	}
	// alias[l] is the label l was merged into. labels[labels == lab] = new
	// in Python is alias[lab] = new here, resolved lazily.
	alias := make([]int32, n+1)
	resolve := func(l int32) int32 {
		for l != 0 && alias[l] != 0 {
			l = alias[l]
		}
		return l
	}
	second, first := labels[rays*gates:rays*gates+gates], labels[:gates]
	seen := make(map[int32]bool)
	var oldLabs []int32 // np.unique: ascending
	for _, l := range second {
		if l > 0 && !seen[l] {
			seen[l] = true
			oldLabs = append(oldLabs, l)
		}
	}
	sortInt32(oldLabs)
	for _, lab := range oldLabs {
		newLab := int32(0)
		for g := range gates {
			if resolve(second[g]) != lab {
				continue
			}
			if r := resolve(first[g]); newLab == 0 || r < newLab {
				newLab = r
			}
		}
		if newLab != 0 && newLab != lab {
			alias[lab] = newLab
		}
	}
	out := labels[:rays*gates]
	for i, l := range out {
		out[i] = resolve(l)
	}
	return out, nil
}

func sortInt32(s []int32) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// sets is a union-find over provisional labels; a root is always the smallest
// label of its set, so roots follow first appearance in raster order.
type sets []int32

func (s sets) find(l int32) int32 {
	for s[l] != l {
		s[l] = s[s[l]]
		l = s[l]
	}
	return l
}

func (s sets) union(a, b int32) {
	ra, rb := s.find(a), s.find(b)
	switch {
	case ra < rb:
		s[rb] = ra
	case rb < ra:
		s[ra] = rb
	}
}

// label ports scipy.ndimage.label with a 3×3 structure: connected components
// of true cells under 8-connectivity, numbered from 1 in the raster order of
// each component's first cell, 0 for background. It returns the labels and
// the number of components.
func label(ctx context.Context, data []bool, rays, gates int) ([]int32, int, error) {
	labels := make([]int32, len(data))
	parent := sets{0}
	var next int32
	for r := range rays {
		if err := ctx.Err(); err != nil {
			return nil, 0, fmt.Errorf("despeckle: %w", err)
		}
		for g := range gates {
			i := r*gates + g
			if !data[i] {
				continue
			}
			// The already-visited neighbours: W, NW, N, NE.
			var cur int32
			for _, j := range earlier(r, g, i, gates) {
				if j < 0 || labels[j] == 0 {
					continue
				}
				if cur == 0 {
					cur = labels[j]
				} else {
					parent.union(cur, labels[j])
				}
			}
			if cur == 0 {
				next++
				cur = next
				parent = append(parent, cur)
			}
			labels[i] = cur
		}
	}
	final := make([]int32, len(parent))
	var n int32
	for l := int32(1); l <= next; l++ {
		if parent.find(l) == l {
			n++
			final[l] = n
		}
	}
	for i, l := range labels {
		if l != 0 {
			labels[i] = final[parent.find(l)]
		}
	}
	return labels, int(n), nil
}

// earlier lists the indices of cell i's W, NW, N and NE neighbours, -1 where
// the neighbour lies outside the grid (no wrap across a row edge).
func earlier(r, g, i, gates int) [4]int {
	out := [4]int{-1, -1, -1, -1}
	if g > 0 {
		out[0] = i - 1
	}
	if r > 0 {
		if g > 0 {
			out[1] = i - gates - 1
		}
		out[2] = i - gates
		if g+1 < gates {
			out[3] = i - gates + 1
		}
	}
	return out
}
