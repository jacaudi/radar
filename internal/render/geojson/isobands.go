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
	kindBits     = 3
	kindMask     = 1<<kindBits - 1
	lvlLo        = 0 // the band's lower level
	lvlHi        = 1 // the band's upper level
	minWrapRays  = 3
	sides        = 4 // sides of a cell
)

// edge is one directed piece of band boundary with the band on its left.
type edge struct{ from, to int }

// grid is the sweep being contoured.
type grid struct {
	vals   []float32 // NaN where there is no data
	nr, ng int
	wrap   bool
	levels []float64
	cellOK []bool // per cell (ray row, gate), ng-1 per row
	rows   int    // cell rows: nr, or nr-1 without a seam
}

// Isobands contours values (nrays x ngates, row per ray) into the bands
// between consecutive levels (ascending), in index space. NaN and excluded
// gates are no data: a cell with any such corner is skipped. When wrap, ray
// nrays-1 is adjacent to ray 0. Bands without any area are omitted.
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

// okAt reports whether the cell (r, c) exists and has four data corners.
func (g *grid) okAt(r, c int) bool {
	if c < 0 || c >= g.ng-1 {
		return false
	}
	if r < 0 || r >= g.rows {
		if !g.wrap {
			return false
		}
		r = (r + g.rows) % g.rows
	}
	return g.cellOK[r*(g.ng-1)+c]
}

// markCells fills cellOK: a cell is valid when all four corners hold data.
func (g *grid) markCells() {
	nc := g.ng - 1
	g.cellOK = make([]bool, g.rows*nc)
	for r := range g.rows {
		r1 := (r + 1) % g.nr
		for c := range nc {
			g.cellOK[r*nc+c] = !isNaN(g.vals[r*g.ng+c]) && !isNaN(g.vals[r*g.ng+c+1]) &&
				!isNaN(g.vals[r1*g.ng+c]) && !isNaN(g.vals[r1*g.ng+c+1])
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

// traceCells walks every valid cell once and returns, per band, the directed
// boundary pieces inside that cell and along the edge of the valid area.
// Pieces along an edge shared by two valid cells would appear twice in
// opposite directions, so they are never emitted.
func (g *grid) traceCells(ctx context.Context) ([][]edge, error) {
	g.markCells()
	nc := g.ng - 1
	edges := make([][]edge, len(g.levels)-1)
	for r := range g.rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r1 := (r + 1) % g.nr
		for c := range nc {
			if !g.cellOK[r*nc+c] {
				continue
			}
			v := [sides]float64{
				float64(g.vals[r*g.ng+c]), float64(g.vals[r*g.ng+c+1]),
				float64(g.vals[r1*g.ng+c+1]), float64(g.vals[r1*g.ng+c]),
			}
			first, last := g.bandRange(min(v[0], v[1], v[2], v[3]), max(v[0], v[1], v[2], v[3]))
			if first > last {
				continue
			}
			bnd := [sides]bool{!g.okAt(r-1, c), !g.okAt(r, c+1), !g.okAt(r+1, c), !g.okAt(r, c-1)}
			for j := first; j <= last; j++ {
				edges[j] = g.cell(edges[j], j, r, r1, c, v, bnd)
			}
		}
	}
	return edges, nil
}

func isNaN(v float32) bool { return math.IsNaN(float64(v)) }

// cellGeom is one cell as seen by one band.
type cellGeom struct {
	v        [sides]float64 // corners, counter-clockwise from (r, c)
	in       [2][sides]bool // [level][corner]: on the band's side of that level
	centreIn [2]bool        // the same for the mean of the corners
	corner   [sides]int     // vertex keys of the corners
	cross    [sides]int     // key of the lower-level crossing on each side, in the canonical direction
}

// cell appends the boundary pieces of band j inside the cell with corners v
// to es. bnd marks the sides that border no valid cell; along those the band's
// run is part of the boundary too.
func (g *grid) cell(es []edge, j, r, r1, c int, v [sides]float64, bnd [sides]bool) []edge {
	lo, hi := g.levels[j], g.levels[j+1]
	inclusive := j == 0
	cg := cellGeom{v: v}
	allIn := true
	for i, x := range v {
		cg.in[lvlLo][i] = x > lo || inclusive && x == lo
		cg.in[lvlHi][i] = x <= hi
		allIn = allIn && cg.in[lvlLo][i] && cg.in[lvlHi][i]
	}
	if allIn && !slices.Contains(bnd[:], true) {
		return es
	}
	centre := (v[0] + v[1] + v[2] + v[3]) / sides
	cg.centreIn = [2]bool{centre > lo || inclusive && centre == lo, centre <= hi}
	ng := g.ng
	p00, p01 := (r*ng+c)<<kindBits, (r*ng+c+1)<<kindBits
	p11, p10 := (r1*ng+c+1)<<kindBits, (r1*ng+c)<<kindBits
	cg.corner = [sides]int{p00 + kindPoint, p01 + kindPoint, p11 + kindPoint, p10 + kindPoint}
	// Each side is keyed by its start in the canonical direction (towards
	// higher gate or ray), so both cells sharing it name the same vertex.
	cg.cross = [sides]int{p00 + kindGateEdge, p01 + kindRayEdge, p10 + kindGateEdge, p00 + kindRayEdge}
	es = cg.appendContours(es)
	for i, b := range bnd {
		if b {
			es = cg.appendRun(es, i)
		}
	}
	return es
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
		n := 0
		for i := range sides {
			if cg.in[lvl][i] != cg.in[lvl][(i+1)%sides] {
				list[n] = crossing{cg.cross[i] + lvl, cg.in[lvl][i]}
				n++
			}
		}
		for p := range n {
			if !list[p].leaving {
				continue
			}
			// Four crossings is a saddle: the centre decides whether the band
			// side is joined through the middle (leave -> next enter) or
			// split into corner pieces (leave -> previous enter).
			partner := (p + 1) % n
			if n == sides && !cg.centreIn[lvl] {
				partner = (p + n - 1) % n
			}
			es = append(es, edge{list[p].key, list[partner].key})
		}
	}
	return es
}

// appendRun appends the part of side i that is inside the band, walking
// counter-clockwise: the corner, the level crossings in the order the value
// passes them, the next corner; a stretch between two of those points is
// inside when both levels are on the band's side.
func (cg *cellGeom) appendRun(es []edge, i int) []edge {
	next := (i + 1) % sides
	pts := [sides]int{cg.corner[i]}
	var flips [sides]int
	np := 1
	first, second := lvlLo, lvlHi
	if cg.v[i] > cg.v[next] {
		first, second = lvlHi, lvlLo
	}
	for _, lvl := range [2]int{first, second} {
		if cg.in[lvl][i] != cg.in[lvl][next] {
			pts[np] = cg.cross[i] + lvl
			flips[np] = lvl
			np++
		}
	}
	pts[np] = cg.corner[next]
	state := [2]bool{cg.in[lvlLo][i], cg.in[lvlHi][i]}
	for k := range np {
		if state[lvlLo] && state[lvlHi] {
			es = append(es, edge{pts[k], pts[k+1]})
		}
		if k+1 < np {
			state[flips[k+1]] = !state[flips[k+1]]
		}
	}
	return es
}

// point returns the index-space position of a vertex key on the band between
// lo and hi. A crossing is linear between the two corners of its grid edge.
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
	if kind <= kindGateEdge+1 {
		t := min(max((lvl-a)/(float64(g.vals[idx+1])-a), 0), 1)
		return float64(c) + t, float64(r)
	}
	t := min(max((lvl-a)/(float64(g.vals[((r+1)%g.nr)*g.ng+c])-a), 0), 1)
	return float64(c), float64(r) + t
}
