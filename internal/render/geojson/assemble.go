package geojson

import (
	"cmp"
	"errors"
	"math"
	"slices"
)

// indexMinEdges is the ring size from which a containment query uses a row
// index instead of scanning every edge.
const indexMinEdges = 48

// loop is a closed walk of vertex keys (the first is not repeated).
type loop []int

// ring is a materialised boundary ring with what polygon assembly needs.
type ring struct {
	pts                    Ring
	area                   float64 // signed: ∮ x dy over the ring
	turns                  int     // +1/-1 for a ring winding the radar, else 0
	shell                  bool
	minX, maxX, minY, maxY float64
	rowStart               []int32 // CSR row index over the edges, by floor(y-rowBase)
	rowEdges               []int32
	rowBase                float64
}

// polygons turns the directed boundary pieces of one band into polygons.
func (g *grid) polygons(es []edge, lo, hi float64) ([]Polygon, error) {
	if len(es) == 0 {
		return nil, nil
	}
	loops, err := traceLoops(es)
	if err != nil {
		return nil, err
	}
	var shells, holes []*ring
	for _, l := range loops {
		r := g.makeRing(l, lo, hi)
		switch {
		case r == nil:
		case r.shell:
			shells = append(shells, r)
		default:
			holes = append(holes, r)
		}
	}
	byPos := func(a, b *ring) int {
		return cmp.Or(cmp.Compare(a.minY, b.minY), cmp.Compare(a.minX, b.minX), cmp.Compare(math.Abs(a.area), math.Abs(b.area)))
	}
	slices.SortFunc(shells, byPos)
	slices.SortFunc(holes, byPos)
	owned := make([][]Ring, len(shells))
	rows := g.shellRows(shells)
	for _, h := range holes {
		px, py := midpoint(h.pts)
		best := -1
		for _, i := range rows[g.rowOf(py)] {
			s := shells[i]
			if best >= 0 && math.Abs(s.area) >= math.Abs(shells[best].area) {
				continue
			}
			if g.contains(s, px, py) {
				best = int(i)
			}
		}
		if best < 0 {
			return nil, errors.New("isobands: a hole lies inside no shell")
		}
		owned[best] = append(owned[best], h.pts)
	}
	polys := make([]Polygon, len(shells))
	for i, s := range shells {
		polys[i] = Polygon{Outer: s.pts, Holes: owned[i]}
	}
	return polys, nil
}

// rowOf is the bucket of a y coordinate: its unit row, modulo the ray count on
// a full-circle sweep, else clamped to the grid.
func (g *grid) rowOf(y float64) int {
	row := int(math.Floor(y))
	if g.wrap {
		return ((row % g.nr) + g.nr) % g.nr
	}
	return min(max(row, 0), g.nr-1)
}

// shellRows lists, per unit row of rays, the shells whose y extent reaches
// it, so a hole is tested against the few shells at its own height rather
// than all of them.
func (g *grid) shellRows(shells []*ring) [][]int32 {
	rows := make([][]int32, g.nr)
	for i, s := range shells {
		r0, r1 := int(math.Floor(s.minY)), int(math.Floor(s.maxY))
		if g.wrap && r1-r0+1 >= g.nr {
			r0, r1 = 0, g.nr-1
		}
		for r := r0; r <= r1; r++ {
			b := g.rowOf(float64(r))
			rows[b] = append(rows[b], int32(i))
		}
	}
	return rows
}

// tracer links directed pieces into closed walks.
type tracer struct {
	es    []edge
	used  []bool
	pinch map[int]int // vertices with several pieces leaving -> position in the current path, -1 when off it
}

// traceLoops links the directed pieces into closed walks. Every vertex has as
// many pieces entering as leaving, so a walk from any piece returns to its
// start. A vertex with several ways out (two parts of the band touching at a
// point) ends a sub-loop the second time a walk reaches it, so each loop
// visits a vertex once.
func traceLoops(es []edge) ([]loop, error) {
	slices.SortFunc(es, func(a, b edge) int {
		return cmp.Or(cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to))
	})
	t := &tracer{es: es, used: make([]bool, len(es)), pinch: map[int]int{}}
	for i := 1; i < len(es); i++ {
		if es[i].from == es[i-1].from {
			t.pinch[es[i].from] = -1
		}
	}
	var loops []loop
	for s := range es {
		if t.used[s] {
			continue
		}
		found, err := t.walk(s)
		if err != nil {
			return nil, err
		}
		loops = append(loops, found...)
	}
	return loops, nil
}

// next is the first unused piece leaving v, or -1.
func (t *tracer) next(v int) int {
	i, _ := slices.BinarySearchFunc(t.es, v, func(e edge, k int) int { return cmp.Compare(e.from, k) })
	for ; i < len(t.es) && t.es[i].from == v; i++ {
		if !t.used[i] {
			return i
		}
	}
	return -1
}

// walk follows pieces from piece s until it is back at its start.
func (t *tracer) walk(s int) ([]loop, error) {
	start := t.es[s].from
	path := loop{start}
	t.mark(start, 0)
	var out []loop
	cur := s
	for {
		t.used[cur] = true
		v := t.es[cur].to
		if v == start {
			out = append(out, path)
			break
		}
		if p, ok := t.pinch[v]; ok {
			if p >= 0 { // back at a vertex already on the path: that stretch is a loop
				out = append(out, slices.Clone(path[p:]))
				t.release(path[p+1:])
				path = path[:p]
			}
			t.pinch[v] = len(path)
		}
		path = append(path, v)
		if cur = t.next(v); cur < 0 {
			return nil, errors.New("isobands: open contour")
		}
	}
	t.release(path)
	return out, nil
}

func (t *tracer) mark(v, pos int) {
	if _, ok := t.pinch[v]; ok {
		t.pinch[v] = pos
	}
}

func (t *tracer) release(vs []int) {
	for _, v := range vs {
		t.mark(v, -1)
	}
}

// makeRing places a loop in index space; nil for a ring with no area. On a
// full-circle sweep it unrolls y so consecutive vertices are at most a ray
// apart, and closes a ring that winds the radar one turn later.
func (g *grid) makeRing(l loop, lo, hi float64) *ring {
	pts := make(Ring, 0, len(l)+1)
	for _, k := range l {
		x, y := g.point(k, lo, hi)
		p := [2]float64{x, y}
		if len(pts) == 0 || pts[len(pts)-1] != p {
			pts = append(pts, p)
		}
	}
	for len(pts) > 1 && pts[0] == pts[len(pts)-1] {
		pts = pts[:len(pts)-1]
	}
	if len(pts) < 3 {
		return nil
	}
	turns := 0
	period := float64(g.nr)
	if g.wrap {
		for i := 1; i < len(pts); i++ {
			pts[i][1] -= period * math.Round((pts[i][1]-pts[i-1][1])/period)
		}
		turns = int(math.Round((pts[len(pts)-1][1] - pts[0][1]) / period))
	}
	first := pts[0]
	pts = append(pts, [2]float64{first[0], first[1] + float64(turns)*period})
	r := &ring{pts: pts, turns: turns, minX: math.Inf(1), minY: math.Inf(1), maxX: math.Inf(-1), maxY: math.Inf(-1)}
	for i, p := range pts {
		r.minX, r.maxX = min(r.minX, p[0]), max(r.maxX, p[0])
		r.minY, r.maxY = min(r.minY, p[1]), max(r.maxY, p[1])
		if i > 0 {
			r.area += (pts[i-1][0] + p[0]) / 2 * (p[1] - pts[i-1][1])
		}
	}
	switch {
	case turns > 1 || turns < -1:
		return nil
	case turns != 0:
		r.shell = turns > 0
	case math.Abs(r.area) < 1e-12:
		return nil
	default:
		r.shell = r.area > 0
	}
	return r
}

// midpoint is the middle of the first edge of ring r.
func midpoint(r Ring) (x, y float64) {
	return (r[0][0] + r[1][0]) / 2, (r[0][1] + r[1][1]) / 2
}

// contains reports whether the point is inside shell s: the number of times a
// ray towards higher gates crosses the ring is odd. A ring winding the radar
// contains everything nearer the radar than itself. On a full-circle sweep
// the ring repeats every nrays in y.
func (g *grid) contains(s *ring, px, py float64) bool {
	if px >= s.maxX || s.turns == 0 && px < s.minX {
		return false
	}
	shifts := [3]float64{0, -float64(g.nr), float64(g.nr)}
	nshifts := 1
	if g.wrap {
		nshifts = 3
	}
	if s.rowStart == nil && len(s.pts) > indexMinEdges {
		s.buildRows()
	}
	odd := false
	for _, sh := range shifts[:nshifts] {
		if qy := py + sh; qy >= s.minY && qy <= s.maxY {
			odd = odd != (s.crossings(px, qy)%2 == 1)
		}
	}
	return odd
}

// crossings counts the edges of the ring that a ray from (px, qy) towards
// higher x crosses.
func (rg *ring) crossings(px, qy float64) int {
	n := 0
	cross := func(i int32) {
		a, b := rg.pts[i], rg.pts[i+1]
		if (a[1] > qy) != (b[1] > qy) && a[0]+(qy-a[1])*(b[0]-a[0])/(b[1]-a[1]) > px {
			n++
		}
	}
	if rg.rowStart == nil {
		for i := range len(rg.pts) - 1 {
			cross(int32(i))
		}
		return n
	}
	row := int(math.Floor(qy - rg.rowBase))
	if row < 0 || row+1 >= len(rg.rowStart) {
		return 0
	}
	for _, i := range rg.rowEdges[rg.rowStart[row]:rg.rowStart[row+1]] {
		cross(i)
	}
	return n
}

// buildRows indexes the ring's edges by the unit rows of y they span, so a
// containment query looks at the few edges near its row. Edges span at most a
// ray, so the index holds about two entries per edge.
func (rg *ring) buildRows() {
	rg.rowBase = math.Floor(rg.minY)
	nrows := int(math.Floor(rg.maxY-rg.rowBase)) + 1
	start := make([]int32, nrows+2)
	span := func(i int) (int, int) {
		a, b := rg.pts[i][1], rg.pts[i+1][1]
		return int(math.Floor(min(a, b) - rg.rowBase)), int(math.Floor(max(a, b) - rg.rowBase))
	}
	for i := range len(rg.pts) - 1 {
		r0, r1 := span(i)
		for r := r0; r <= r1; r++ {
			start[r+1]++
		}
	}
	for r := 1; r < len(start); r++ {
		start[r] += start[r-1]
	}
	fill := slices.Clone(start)
	edges := make([]int32, start[len(start)-1])
	for i := range len(rg.pts) - 1 {
		r0, r1 := span(i)
		for r := r0; r <= r1; r++ {
			edges[fill[r]] = int32(i)
			fill[r]++
		}
	}
	rg.rowStart, rg.rowEdges = start[:nrows+1], edges
}
