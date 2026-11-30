package geojson

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
)

// Ring is a closed ring of [x, y] vertices in index space: x is the gate
// index and y the ray index, both fractional. The first and last vertex are
// equal, except for a ring that winds once around the radar on a full-circle
// sweep: its last vertex is its first plus one turn, (x, y±nrays), the same
// place on the map. Rings on a full-circle sweep are unrolled, so y may lie
// outside [0, nrays) and consecutive vertices are never more than one ray
// apart.
type Ring [][2]float64

// Polygon is one shell with the holes inside it. A shell runs counter-
// clockwise in index space (x right, y up) and a hole clockwise; a ring that
// winds around the radar is a shell when it runs towards higher y and a hole
// otherwise. A shell lying inside a hole is a Polygon of its own.
type Polygon struct {
	Outer Ring
	Holes []Ring
}

// Band is the region where Lower < value <= Upper (the lowest band includes
// Lower). Polygons are ordered by position.
type Band struct {
	Lower, Upper float64
	Polygons     []Polygon
}

// Vertex keys name a contour vertex without coordinates, so rings link by
// integer identity: a grid point (r, g), or the crossing of a level on a grid
// edge. key = (r*ngates+g)<<kindBits | kind.
const (
	kindPoint    = 0 // the grid point itself
	kindGateEdge = 1 // crossing on the edge (r,g)-(r,g+1); +1 for the upper level
	kindRayEdge  = 3 // crossing on the edge (r,g)-(r+1,g); +1 for the upper level
	kindDiagonal = 5 // crossing on a corner triangle's diagonal; +1 for the upper level
	kindBits     = 3
	kindMask     = 1<<kindBits - 1
	lvlLo        = 0 // the band's lower level
	lvlHi        = 1 // the band's upper level
	minWrapRays  = 3
	sides        = 4 // sides of a cell

	// Cell kinds: no part of the cell is contoured, the whole quad, or (cellTri
	// plus the index of the corner without data) the triangle of the other
	// three corners.
	cellNone = 0
	cellQuad = 1
	cellTri  = 2
)

// edge is one directed piece of band boundary with the band on its left.
type edge struct{ from, to int }

// grid is the sweep being contoured.
type grid struct {
	vals     []float32 // NaN where there is no data
	nr, ng   int
	wrap     bool
	levels   []float64
	cellKind []int8 // per cell (ray row, gate), ng-1 per row
	rows     int    // cell rows: nr, or nr-1 without a seam
}

// Isobands contours values (nrays x ngates, row per ray) into the bands
// between consecutive levels (ascending), in index space. Every finite value
// takes part, including those below the first level.
//
// NaN and excluded gates are no data, masked as contourpy does with
// corner_mask=True: a cell with exactly one such corner contributes the
// triangle of its other three corners, contoured linearly (its diagonal
// crossings interpolate between the two corners it joins); a cell with two or
// more is skipped. When wrap, ray nrays-1 is adjacent to ray 0. Bands without
// any area are omitted.
func Isobands(ctx context.Context, values []float32, nrays, ngates int, excluded []bool, levels []float64, wrap bool) ([]Band, error) {
	if err := checkInput(len(values), nrays, ngates, len(excluded), levels); err != nil {
		return nil, err
	}
	if len(levels) < 2 || nrays < 2 || ngates < 2 {
		return nil, ctx.Err()
	}
	g := &grid{nr: nrays, ng: ngates, wrap: wrap && nrays >= minWrapRays, levels: levels}
	g.vals = slices.Clone(values)
	for i, ex := range excluded {
		if ex {
			g.vals[i] = float32(math.NaN())
		}
	}
	g.rows = nrays - 1
	if g.wrap {
		g.rows = nrays
	}
	edges, err := g.traceCells(ctx)
	if err != nil {
		return nil, err
	}
	var bands []Band
	for j, es := range edges {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		polys, err := g.polygons(es, levels[j], levels[j+1])
		if err != nil {
			return nil, err
		}
		if len(polys) > 0 {
			bands = append(bands, Band{Lower: levels[j], Upper: levels[j+1], Polygons: polys})
		}
	}
	return bands, nil
}

func checkInput(nvalues, nrays, ngates, nexcluded int, levels []float64) error {
	if nrays < 0 || ngates < 0 || nvalues != nrays*ngates {
		return fmt.Errorf("isobands: %d values for %d rays x %d gates", nvalues, nrays, ngates)
	}
	if nexcluded != 0 && nexcluded != nvalues {
		return fmt.Errorf("isobands: %d excluded flags for %d values", nexcluded, nvalues)
	}
	for _, l := range levels {
		if math.IsNaN(l) || math.IsInf(l, 0) {
			return errors.New("isobands: levels must be finite")
		}
	}
	if !slices.IsSortedFunc(levels, func(a, b float64) int {
		if a >= b {
			return 1 // equal levels are out of order too
		}
		return -1
	}) {
		return errors.New("isobands: levels must be strictly ascending")
	}
	return nil
}

// kindAt is the kind of the cell (r, c): cellNone where it does not exist.
func (g *grid) kindAt(r, c int) int8 {
	if c < 0 || c >= g.ng-1 {
		return cellNone
	}
	if r < 0 || r >= g.rows {
		if !g.wrap {
			return cellNone
		}
		r = (r + g.rows) % g.rows
	}
	return g.cellKind[r*(g.ng-1)+c]
}

// covers reports whether the cell (r, c) takes part along its side: a quad
// along all four, a corner triangle along the two sides that do not touch its
// masked corner.
func (g *grid) covers(r, c, side int) bool {
	switch k := g.kindAt(r, c); k {
	case cellNone:
		return false
	case cellQuad:
		return true
	default:
		m := int(k - cellTri)
		return side == (m+1)%sides || side == (m+2)%sides
	}
}

// markCells classifies every cell: a quad when all four corners hold data, a
// triangle of the other three when exactly one does not (contourpy's
// corner_mask=True), nothing when two or more do not.
func (g *grid) markCells() {
	nc := g.ng - 1
	g.cellKind = make([]int8, g.rows*nc)
	for r := range g.rows {
		r1 := (r + 1) % g.nr
		for c := range nc {
			bad, which := 0, 0
			for i, idx := range [sides]int{r*g.ng + c, r*g.ng + c + 1, r1*g.ng + c + 1, r1*g.ng + c} {
				if isNaN(g.vals[idx]) {
					bad++
					which = i
				}
			}
			switch bad {
			case 0:
				g.cellKind[r*nc+c] = cellQuad
			case 1:
				g.cellKind[r*nc+c] = cellTri + int8(which)
			}
		}
	}
}

// bandRange returns the bands j in [first, last] that can have area in a cell
// whose corner values span vmin..vmax; first > last when none can.
func (g *grid) bandRange(vmin, vmax float64) (first, last int) {
	if vmax < g.levels[0] {
		return 1, 0
	}
	i, _ := slices.BinarySearch(g.levels, vmin)
	first = max(i-1, 0)
	i, _ = slices.BinarySearch(g.levels, vmax)
	// A value equal to the first level belongs to the lowest band.
	last = max(min(i-1, len(g.levels)-2), 0)
	return first, last
}

// traceCells walks every cell once and returns, per band, the directed
// boundary pieces inside that cell and along the edge of the covered area.
// Pieces along a side shared by two covering cells would appear twice in
// opposite directions, so they are never emitted.
func (g *grid) traceCells(ctx context.Context) ([][]edge, error) {
	g.markCells()
	nc := g.ng - 1
	edges := make([][]edge, len(g.levels)-1)
	for r := range g.rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for c := range nc {
			k := g.cellKind[r*nc+c]
			if k == cellNone {
				continue
			}
			cg := g.polygon(r, c, k)
			vmin, vmax := math.Inf(1), math.Inf(-1)
			for _, x := range cg.v[:cg.n] {
				vmin, vmax = min(vmin, x), max(vmax, x)
			}
			first, last := g.bandRange(vmin, vmax)
			for j := first; j <= last; j++ {
				edges[j] = cg.appendBand(edges[j], g.levels[j], g.levels[j+1], j == 0)
			}
		}
	}
	return edges, nil
}

func isNaN(v float32) bool { return math.IsNaN(float64(v)) }

// cellGeom is the part of a cell that takes part in contouring: a quad, or a
// triangle when a corner has no data. The vertices run counter-clockwise and
// side i joins vertex i to vertex i+1.
type cellGeom struct {
	n      int            // vertices: 4 or 3
	v      [sides]float64 // values
	corner [sides]int     // vertex keys of the corners
	cross  [sides]int     // key of the lower-level crossing on each side; +1 is the upper level
	bnd    [sides]bool    // the side borders no covering cell, so the band's run along it is boundary
	// Per band:
	level    [2]float64     // the band's lower and upper level
	in       [2][sides]bool // [level][vertex]: on the band's side of that level
	centreIn [2]bool        // the same for the mean of the corners (a quad's saddle)
}

// polygon builds the geometry of the cell (r, c) of kind k.
func (g *grid) polygon(r, c int, k int8) cellGeom {
	r1 := (r + 1) % g.nr
	ng := g.ng
	p00, p01 := (r*ng+c)<<kindBits, (r*ng+c+1)<<kindBits
	p11, p10 := (r1*ng+c+1)<<kindBits, (r1*ng+c)<<kindBits
	v := [sides]float64{
		float64(g.vals[r*ng+c]), float64(g.vals[r*ng+c+1]),
		float64(g.vals[r1*ng+c+1]), float64(g.vals[r1*ng+c]),
	}
	corner := [sides]int{p00 + kindPoint, p01 + kindPoint, p11 + kindPoint, p10 + kindPoint}
	// Each side is keyed by its start in the canonical direction (towards
	// higher gate or ray), so both cells sharing it name the same vertex.
	cross := [sides]int{p00 + kindGateEdge, p01 + kindRayEdge, p10 + kindGateEdge, p00 + kindRayEdge}
	bnd := [sides]bool{!g.covers(r-1, c, 2), !g.covers(r, c+1, 3), !g.covers(r+1, c, 0), !g.covers(r, c-1, 1)}
	if k == cellQuad {
		return cellGeom{n: sides, v: v, corner: corner, cross: cross, bnd: bnd}
	}
	// The triangle of the three corners after the masked one m. Its third
	// side, the diagonal, always borders the masked area.
	m := int(k - cellTri)
	a, b, d := (m+1)%sides, (m+2)%sides, (m+3)%sides
	return cellGeom{
		n:      3,
		v:      [sides]float64{v[a], v[b], v[d]},
		corner: [sides]int{corner[a], corner[b], corner[d]},
		cross:  [sides]int{cross[a], cross[b], p00 + kindDiagonal},
		bnd:    [sides]bool{bnd[a], bnd[b], true},
	}
}

// appendBand appends the boundary pieces of the band lo..hi inside the cell,
// directed with the band on the left. inclusive makes the band contain lo.
func (cg *cellGeom) appendBand(es []edge, lo, hi float64, inclusive bool) []edge {
	allIn := true
	cg.level = [2]float64{lo, hi}
	for i, x := range cg.v[:cg.n] {
		cg.in[lvlLo][i] = x > lo || inclusive && x == lo
		cg.in[lvlHi][i] = x <= hi
		allIn = allIn && cg.in[lvlLo][i] && cg.in[lvlHi][i]
	}
	if allIn && !slices.Contains(cg.bnd[:cg.n], true) {
		return es
	}
	centre := (cg.v[0] + cg.v[1] + cg.v[2] + cg.v[3]) / sides
	cg.centreIn = [2]bool{centre > lo || inclusive && centre == lo, centre <= hi}
	es = cg.appendContours(es)
	for i := range cg.n {
		if cg.bnd[i] {
			es = cg.appendRun(es, i)
		}
	}
	return es
}

// crossAt is the key of the crossing of level lvl on side i. A level equal to
// the value at an end of the side crosses at that corner, and takes the
// corner's key: two keys at one position would keep pieces that should
// cancel (a contour along a side or diagonal and the run back along it) from
// meeting, and leave a shell and a hole sharing an edge.
func (cg *cellGeom) crossAt(i, lvl int) int {
	next := (i + 1) % cg.n
	switch cg.level[lvl] {
	case cg.v[i]:
		return cg.corner[i]
	case cg.v[next]:
		return cg.corner[next]
	}
	return cg.cross[i] + lvl
}

// appendPiece appends the piece from -> to unless it has no length (both
// ends at the same corner).
func appendPiece(es []edge, from, to int) []edge {
	if from == to {
		return es
	}
	return append(es, edge{from, to})
}

// appendContours appends, for each level, the contour segments across the
// cell, directed with the band side on the left.
func (cg *cellGeom) appendContours(es []edge) []edge {
	type crossing struct {
		key     int
		leaving bool
	}
	for lvl := range 2 {
		var list [sides]crossing
		ncross := 0
		for i := range cg.n {
			if cg.in[lvl][i] != cg.in[lvl][(i+1)%cg.n] {
				list[ncross] = crossing{cg.crossAt(i, lvl), cg.in[lvl][i]}
				ncross++
			}
		}
		for p := range ncross {
			if !list[p].leaving {
				continue
			}
			// Four crossings is a saddle: the centre decides whether the band
			// side is joined through the middle (leave -> next enter) or
			// split into corner pieces (leave -> previous enter).
			partner := (p + 1) % ncross
			if ncross == sides && !cg.centreIn[lvl] {
				partner = (p + ncross - 1) % ncross
			}
			es = appendPiece(es, list[p].key, list[partner].key)
		}
	}
	return es
}

// appendRun appends the part of side i that is inside the band, walking
// counter-clockwise: the corner, the level crossings in the order the value
// passes them, the next corner; a stretch between two of those points is
// inside when both levels are on the band's side.
func (cg *cellGeom) appendRun(es []edge, i int) []edge {
	next := (i + 1) % cg.n
	pts := [sides]int{cg.corner[i]}
	var flips [sides]int
	np := 1
	first, second := lvlLo, lvlHi
	if cg.v[i] > cg.v[next] {
		first, second = lvlHi, lvlLo
	}
	for _, lvl := range [2]int{first, second} {
		if cg.in[lvl][i] != cg.in[lvl][next] {
			pts[np] = cg.crossAt(i, lvl)
			flips[np] = lvl
			np++
		}
	}
	pts[np] = cg.corner[next]
	state := [2]bool{cg.in[lvlLo][i], cg.in[lvlHi][i]}
	for k := range np {
		if state[lvlLo] && state[lvlHi] {
			es = appendPiece(es, pts[k], pts[k+1])
		}
		if k+1 < np {
			state[flips[k+1]] = !state[flips[k+1]]
		}
	}
	return es
}

// point returns the index-space position of a vertex key on the band between
// lo and hi. A crossing is linear between the two corners of its side.
func (g *grid) point(key int, lo, hi float64) (x, y float64) {
	idx, kind := key>>kindBits, key&kindMask
	r, c := idx/g.ng, idx%g.ng
	if kind == kindPoint {
		return float64(c), float64(r)
	}
	lvl := lo
	if kind&1 == 0 {
		lvl = hi
	}
	a := float64(g.vals[idx])
	switch {
	case kind <= kindGateEdge+1:
		t := min(max((lvl-a)/(float64(g.vals[idx+1])-a), 0), 1)
		return float64(c) + t, float64(r)
	case kind <= kindRayEdge+1:
		t := min(max((lvl-a)/(float64(g.vals[((r+1)%g.nr)*g.ng+c])-a), 0), 1)
		return float64(c), float64(r) + t
	}
	// The diagonal of a corner triangle joins the corners on either side of
	// the masked corner m.
	m := int(g.cellKind[r*(g.ng-1)+c] - cellTri)
	ax, ay := cornerPos(m+1, c, r)
	bx, by := cornerPos(m+3, c, r)
	r1 := (r + 1) % g.nr
	va := float64(g.vals[[sides]int{r*g.ng + c, r*g.ng + c + 1, r1*g.ng + c + 1, r1*g.ng + c}[(m+1)%sides]])
	vb := float64(g.vals[[sides]int{r*g.ng + c, r*g.ng + c + 1, r1*g.ng + c + 1, r1*g.ng + c}[(m+3)%sides]])
	t := min(max((lvl-va)/(vb-va), 0), 1)
	return ax + t*(bx-ax), ay + t*(by-ay)
}

// cornerPos is the index-space position of corner i (mod 4) of the cell at
// gate c, ray r.
func cornerPos(i, c, r int) (x, y float64) {
	x, y = float64(c), float64(r)
	switch i % sides {
	case 1:
		x++
	case 2:
		x, y = x+1, y+1
	case 3:
		y++
	}
	return x, y
}
