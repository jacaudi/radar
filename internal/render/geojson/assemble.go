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
	es = cancelOpposites(es)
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

// cancelOpposites sorts the pieces by (from, to) and drops each pair a -> b,
// b -> a. Such a pair bounds a part of the band with no width (a cell side or
// diagonal where both corners sit on a level); left in, the tracer could put
// its two halves in different rings, a shell and a hole sharing an edge.
// Dropping both keeps as many pieces entering as leaving every vertex.
func cancelOpposites(es []edge) []edge {
	byKey := func(a, b edge) int { return cmp.Or(cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to)) }
	slices.SortFunc(es, byKey)
	gone := make([]bool, len(es))
	for i, e := range es {
		if gone[i] || e.to < e.from {
			continue // each pair is cancelled from its piece with from < to
		}
		j, ok := slices.BinarySearchFunc(es, edge{e.to, e.from}, byKey)
		for ok && j < len(es) && es[j] == (edge{e.to, e.from}) && gone[j] {
			j++
		}
		if ok && j < len(es) && es[j] == (edge{e.to, e.from}) {
			gone[i], gone[j] = true, true
		}
	}
	out := es[:0]
	for i, e := range es {
		if !gone[i] {
			out = append(out, e)
		}
	}
	return out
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

// ringPoints places a loop in index space and closes it: the last point is
// the first, or on a ring winding the radar the first one turn later; nil
// when fewer than three distinct points remain. On a full-circle sweep y is
// unrolled so consecutive vertices are at most a ray apart.
//
// On a full-circle sweep two keys a turn apart share a position (a crossing
// towards ray 0 at a level equal to its value, at y = nrays, and the grid
// point at y = 0), so repeats are dropped after unrolling: a zero-length edge
// would put the hole test point on a vertex that a shell may share.
func (g *grid) ringPoints(l loop, lo, hi float64) (pts Ring, turns int) {
	period := float64(g.nr)
	pts = make(Ring, 0, len(l)+1)
	for _, k := range l {
		x, y := g.point(k, lo, hi)
		if g.wrap && len(pts) > 0 {
			y -= period * math.Round((y-pts[len(pts)-1][1])/period)
		}
		if p := [2]float64{x, y}; len(pts) == 0 || pts[len(pts)-1] != p {
			pts = append(pts, p)
		}
	}
	if len(pts) < 3 {
		return nil, 0
	}
	if g.wrap {
		turns = int(math.Round((pts[len(pts)-1][1] - pts[0][1]) / period))
	}
	closing := [2]float64{pts[0][0], pts[0][1] + float64(turns)*period}
	for len(pts) > 1 && pts[len(pts)-1] == closing {
		pts = pts[:len(pts)-1]
	}
	if len(pts) < 3 {
		return nil, 0
	}
	return append(pts, closing), turns
}

// makeRing places a loop in index space (ringPoints); nil for a ring with no
// area.
func (g *grid) makeRing(l loop, lo, hi float64) *ring {
	pts, turns := g.ringPoints(l, lo, hi)
	if pts == nil {
		return nil
	}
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
// contains everything nearer the radar than itself.
//
// On a full-circle sweep the map is a cylinder: the point stands for every
// py + k*nrays, and an unrolled ring may span more than nrays in y (a ring
// that spirals and comes back at other gates, common with few rays), so the
// crossings are summed over every copy of the point inside the ring's span
// (one more each side, so a copy lost to rounding at the ends still counts).
func (g *grid) contains(s *ring, px, py float64) bool {
	if px >= s.maxX || s.turns == 0 && px < s.minX {
		return false
	}
	k0, k1 := 0, 0
	if g.wrap {
		period := float64(g.nr)
		k0, k1 = int(math.Ceil((s.minY-py)/period))-1, int(math.Floor((s.maxY-py)/period))+1
	}
	if s.rowStart == nil && len(s.pts) > indexMinEdges {
		s.buildRows()
	}
	n := 0
	for k := k0; k <= k1; k++ {
		n += s.crossings(px, py+float64(k*g.nr), py+float64((k-s.turns)*g.nr))
	}
	return n%2 == 1
}

// crossings counts the edges of the ring that a ray from (px, qy) towards
// higher x crosses; a vertex at qy counts as below. qyClose is qy one turn
// back (forward) for a ring winding the radar: its closing vertex is its first
// vertex a turn later, and is placed against the line by comparing the first
// vertex with qyClose, exactly as the first edge does in that copy. Comparing
// the closing vertex's own y, rounded by the added turn, with qy can put the
// same vertex on both sides of the line and flip the parity.
func (rg *ring) crossings(px, qy, qyClose float64) int {
	last := len(rg.pts) - 2
	n := 0
	cross := func(i int) {
		a, b := rg.pts[i], rg.pts[i+1]
		bAbove := b[1] > qy
		if i == last && rg.turns != 0 {
			bAbove = rg.pts[0][1] > qyClose
		}
		if (a[1] > qy) == bAbove {
			return
		}
		x := (a[0] + b[0]) / 2 // a level closing edge, straddling only by the rule above
		if dy := b[1] - a[1]; dy != 0 {
			x = a[0] + (qy-a[1])*(b[0]-a[0])/dy
		}
		if x > px {
			n++
		}
	}
	if rg.turns != 0 {
		cross(last) // outside the row index: its rounding-free test may disagree with its stored span
	}
	if rg.rowStart == nil {
		for i := range last {
			cross(i)
		}
		if rg.turns == 0 {
			cross(last)
		}
		return n
	}
	row := int(math.Floor(qy - rg.rowBase))
	if row < 0 || row+1 >= len(rg.rowStart) {
		return n
	}
	for _, i := range rg.rowEdges[rg.rowStart[row]:rg.rowStart[row+1]] {
		if int(i) != last || rg.turns == 0 {
			cross(int(i))
		}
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
