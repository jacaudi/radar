package main

// bbox is a coverage rectangle in degrees.
type bbox struct{ west, east, south, north float64 }

// coverage is the two boxes basemap.Covered describes.
func coverage() []bbox {
	return []bbox{
		{west: -180, east: -50, south: 5, north: 75},
		{west: 135, east: 155, south: 5, north: 25},
	}
}

func (b bbox) contains(p [2]float64) bool {
	return p[0] >= b.west && p[0] <= b.east && p[1] >= b.south && p[1] <= b.north
}

// intersects reports whether the bounding box of pts overlaps b.
func (b bbox) intersects(pts [][2]float64) bool {
	if len(pts) == 0 {
		return false
	}
	lo, hi := pts[0], pts[0]
	for _, p := range pts[1:] {
		lo[0], lo[1] = min(lo[0], p[0]), min(lo[1], p[1])
		hi[0], hi[1] = max(hi[0], p[0]), max(hi[1], p[1])
	}
	return hi[0] >= b.west && lo[0] <= b.east && hi[1] >= b.south && lo[1] <= b.north
}

// clipSegment clips a→b to the box (Liang–Barsky). Where an end moves it lands
// exactly on the box edge, not near it.
func clipSegment(a, b [2]float64, box bbox) (c, d [2]float64, ok bool) {
	dx, dy := b[0]-a[0], b[1]-a[1]
	t0, t1 := 0.0, 1.0
	// edge of the box that set t0/t1: 0 none, 1 west, 2 east, 3 south, 4 north
	e0, e1 := 0, 0
	for i, e := range [4]struct{ p, q float64 }{
		{-dx, a[0] - box.west}, {dx, box.east - a[0]},
		{-dy, a[1] - box.south}, {dy, box.north - a[1]},
	} {
		if e.p == 0 {
			if e.q < 0 {
				return c, d, false
			}
			continue
		}
		r := e.q / e.p
		if e.p < 0 {
			if r > t1 {
				return c, d, false
			}
			if r > t0 {
				t0, e0 = r, i+1
			}
		} else {
			if r < t0 {
				return c, d, false
			}
			if r < t1 {
				t1, e1 = r, i+1
			}
		}
	}
	c, d = a, b
	if e0 != 0 {
		c = [2]float64{a[0] + t0*dx, a[1] + t0*dy}
		c = snap(c, e0, box)
	}
	if e1 != 0 {
		d = [2]float64{a[0] + t1*dx, a[1] + t1*dy}
		d = snap(d, e1, box)
	}
	return c, d, true
}

// snap puts p exactly on the edge that produced it and keeps the other
// coordinate inside the box.
func snap(p [2]float64, edge int, box bbox) [2]float64 {
	p[0] = min(max(p[0], box.west), box.east)
	p[1] = min(max(p[1], box.south), box.north)
	switch edge {
	case 1:
		p[0] = box.west
	case 2:
		p[0] = box.east
	case 3:
		p[1] = box.south
	case 4:
		p[1] = box.north
	}
	return p
}

// clipLine geometrically clips an open polyline to box. A line that leaves and
// re-enters comes back as several pieces; a line wholly outside as none.
func clipLine(pts [][2]float64, box bbox) [][][2]float64 {
	var out [][][2]float64
	var cur [][2]float64
	flush := func() {
		if len(cur) > 2 || len(cur) == 2 && cur[0] != cur[1] {
			out = append(out, cur)
		}
		cur = nil
	}
	for i := 1; i < len(pts); i++ {
		c, d, ok := clipSegment(pts[i-1], pts[i], box)
		if !ok {
			flush()
			continue
		}
		if len(cur) > 0 && cur[len(cur)-1] != c {
			flush()
		}
		if len(cur) == 0 {
			cur = append(cur, c)
		}
		cur = append(cur, d)
	}
	flush()
	return out
}

// clipRing clips a closed ring to box (Sutherland–Hodgman against the four
// edges) and returns it closed, or nil when nothing with area is left. Where a
// concave ring leaves and re-enters, the pieces are joined along the box edge
// by zero-width bridges; they cover no area, so a fill is unaffected, but the
// outline of the result must not be stroked (lines are clipped separately).
func clipRing(ring [][2]float64, box bbox) [][2]float64 {
	if len(ring) < 4 {
		return nil
	}
	pts := ring[:len(ring)-1]
	for edge := 1; edge <= 4 && len(pts) > 0; edge++ {
		pts = clipEdge(pts, edge, box)
	}
	if len(pts) < 3 {
		return nil
	}
	out := make([][2]float64, 0, len(pts)+1)
	out = append(out, pts...)
	out = append(out, pts[0])
	if area2(out) == 0 {
		return nil
	}
	return out
}

func inEdge(p [2]float64, edge int, box bbox) bool {
	switch edge {
	case 1:
		return p[0] >= box.west
	case 2:
		return p[0] <= box.east
	case 3:
		return p[1] >= box.south
	default:
		return p[1] <= box.north
	}
}

func clipEdge(pts [][2]float64, edge int, box bbox) [][2]float64 {
	var out [][2]float64
	add := func(p [2]float64) {
		if len(out) == 0 || out[len(out)-1] != p {
			out = append(out, p)
		}
	}
	prev := pts[len(pts)-1]
	for _, cur := range pts {
		switch pi, ci := inEdge(prev, edge, box), inEdge(cur, edge, box); {
		case ci && !pi:
			add(cross(prev, cur, edge, box))
			add(cur)
		case ci:
			add(cur)
		case pi:
			add(cross(prev, cur, edge, box))
		}
		prev = cur
	}
	if len(out) > 1 && out[0] == out[len(out)-1] {
		out = out[:len(out)-1]
	}
	return out
}

// cross is where a→b crosses the line of box edge.
func cross(a, b [2]float64, edge int, box bbox) [2]float64 {
	switch edge {
	case 1, 2:
		x := box.west
		if edge == 2 {
			x = box.east
		}
		return [2]float64{x, a[1] + (x-a[0])*(b[1]-a[1])/(b[0]-a[0])}
	default:
		y := box.south
		if edge == 4 {
			y = box.north
		}
		return [2]float64{a[0] + (y-a[1])*(b[0]-a[0])/(b[1]-a[1]), y}
	}
}

// area2 is twice the absolute shoelace area of a closed ring.
func area2(r [][2]float64) float64 {
	var a float64
	for i := 1; i < len(r); i++ {
		a += r[i-1][0]*r[i][1] - r[i][0]*r[i-1][1]
	}
	if a < 0 {
		return -a
	}
	return a
}
