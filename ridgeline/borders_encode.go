package ridgeline

import (
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// levelDetail has, for each level, the tolerance of the simplification in m and the lowest rank that the level keeps.
var levelDetail = [numLevels]struct {
	tolerance float64
	lowest    Rank
}{{400, County}, {100, Municipality}, {25, District}, {6, District}, {1, District}}

// arcPart is the largest number of points in one stored arc.
const arcPart = 128

type edge struct{ a, b arcPoint }
type sides struct{ left, right uint16 }

type fullArc struct {
	sides
	points []arcPoint
	weight []float64 // largest tolerance in m that keeps the point
}

func byPoint(a, b arcPoint) int { return cmp.Or(cmp.Compare(a.x, b.x), cmp.Compare(a.y, b.y)) }

// EncodeBorders builds a boundary file from the polygons of the units. A polygon has one or more closed rings, with its interior
// on the right side of the line, as in shapefiles. Neighbours must have the same points on their common boundary.
func EncodeBorders(units []Unit, names []Name, polygons [][][]Point) ([]byte, error) {
	if len(units) != len(polygons) || len(units) >= outside {
		return nil, errors.New("ridgeline: the units do not agree with the polygons")
	}
	for _, u := range units {
		if len(u.Code) != 8 {
			return nil, errors.New("ridgeline: bad unit code " + u.Code)
		}
	}
	arcs := joinEdges(polygons)
	for i := range arcs {
		arcs[i].weigh()
	}
	list := func(f func(w *strings.Builder)) []byte {
		var t strings.Builder
		f(&t)
		return deflated([]byte(t.String()))
	}
	sec := []Section{{"UNIT", list(func(w *strings.Builder) {
		for _, u := range units {
			w.WriteString(u.Code + "\t" + u.Name + "\n")
		}
	})}, {"NAME", list(func(w *strings.Builder) {
		for _, n := range names {
			w.WriteString(n.Code + "\t" + n.Name + "\n")
		}
	})}}
	for z := range numLevels {
		sec = append(sec, Section{borderSections[2+z], encodeLevel(z, units, arcs)})
	}
	return buildContainer(header{}, sec), nil
}

// joinEdges finds the unit on each side of all edges and joins the edges between two nodes to arcs.
func joinEdges(polygons [][][]Point) []fullArc {
	m := map[edge]sides{}
	snap := func(p Point) arcPoint {
		return arcPoint{int32(math.Round(p.E * 100 / unitCM)), int32(math.Round(p.N * 100 / unitCM))}
	}
	for u, rings := range polygons {
		for _, r := range rings {
			for i := 1; i < len(r); i++ {
				a, b := snap(r[i-1]), snap(r[i])
				if a == b {
					continue
				}
				forward := byPoint(a, b) < 0
				if !forward {
					a, b = b, a
				}
				v, ok := m[edge{a, b}]
				if !ok {
					v = sides{outside, outside}
				}
				if forward {
					v.right = uint16(u)
				} else {
					v.left = uint16(u)
				}
				m[edge{a, b}] = v
			}
		}
	}
	next := map[arcPoint][]arcPoint{}
	for k, v := range m {
		if v.left == v.right { // a spike
			delete(m, k)
			continue
		}
		next[k.a] = append(next[k.a], k.b)
		next[k.b] = append(next[k.b], k.a)
	}
	start := make([]arcPoint, 0, len(next))
	for p, l := range next {
		slices.SortFunc(l, byPoint)
		start = append(start, p)
	}
	slices.SortFunc(start, byPoint)
	// take removes an edge and returns the units on its sides, in the direction from a to b.
	take := func(a, b arcPoint, want *sides) (v sides, ok bool) {
		k, back := edge{a, b}, byPoint(a, b) > 0
		if back {
			k = edge{b, a}
		}
		if v, ok = m[k]; back {
			v.left, v.right = v.right, v.left
		}
		if ok = ok && (want == nil || v == *want); ok {
			delete(m, k)
		}
		return
	}
	var arcs []fullArc
	for _, nodes := range []bool{true, false} { // rings without a node come last
		for _, s := range start {
			if nodes != (len(next[s]) != 2) {
				continue
			}
			for _, q := range next[s] {
				v, ok := take(s, q, nil)
				if !ok {
					continue
				}
				a := fullArc{sides: v, points: []arcPoint{s, q}}
			walk:
				for c := q; len(next[c]) == 2 && c != s; {
					for _, x := range next[c] {
						if _, ok := take(c, x, &v); ok {
							a.points = append(a.points, x)
							c = x
							continue walk
						}
					}
					break
				}
				arcs = append(arcs, a)
			}
		}
	}
	return arcs
}

// weigh calculates the Douglas-Peucker distance of each point. A point never has a larger weight than the point that split its
// part, so a coarse level has only points of the finer levels.
func (a *fullArc) weigh() {
	n := len(a.points)
	a.weight = make([]float64, n)
	a.weight[0], a.weight[n-1] = math.Inf(1), math.Inf(1)
	type part struct {
		i, j  int
		limit float64
	}
	for todo := []part{{0, n - 1, math.Inf(1)}}; len(todo) > 0; {
		s := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if s.j-s.i < 2 {
			continue
		}
		p, q := a.points[s.i], a.points[s.j]
		dx, dy := float64(q.x-p.x), float64(q.y-p.y)
		l := dx*dx + dy*dy
		far, at := -1., 0
		for k := s.i + 1; k < s.j; k++ {
			x, y := float64(a.points[k].x-p.x), float64(a.points[k].y-p.y)
			if l > 0 {
				t := math.Max(0, math.Min(1, (x*dx+y*dy)/l))
				x -= t * dx
				y -= t * dy
			}
			if d := x*x + y*y; d > far {
				far, at = d, k
			}
		}
		w := math.Min(s.limit, math.Sqrt(far)*unitCM/100)
		a.weight[at] = w
		todo = append(todo, part{s.i, at, w}, part{at, s.j, w})
	}
}

func rankOf(units []Unit, s sides) Rank {
	if s.left == outside || s.right == outside {
		return Country
	}
	p, q := units[s.left], units[s.right]
	town := func(u Unit) bool { return strings.IndexByte("1489", u.Code[7]) >= 0 }
	switch {
	case p.Code[:2] != q.Code[:2]:
		return Voivodeship
	case p.Code[:4] != q.Code[:4]:
		return County
	case p.Municipality() != q.Municipality():
		return Municipality
	case town(p) != town(q):
		return City
	}
	return District
}

func encodeLevel(z int, units []Unit, arcs []fullArc) []byte {
	type piece struct {
		points []arcPoint
		rank   Rank
		order  int
		box    arcBox
		tokens []rans.Token
	}
	var l []piece
	grid := levelGrid[z]
	for i := range arcs {
		a := &arcs[i]
		rank := rankOf(units, a.sides)
		if rank > levelDetail[z].lowest {
			continue
		}
		var p []arcPoint
		for k, w := range a.weight {
			if w >= levelDetail[z].tolerance {
				q := arcPoint{(a.points[k].x + grid/2) / grid * grid, (a.points[k].y + grid/2) / grid * grid}
				if len(p) == 0 || p[len(p)-1] != q {
					p = append(p, q)
				}
			}
		}
		if len(p) < 2 || p[0] == p[len(p)-1] && len(p) < 4 { // too small for this level
			continue
		}
		for len(p) > 1 {
			n := min(arcPart, len(p))
			if len(p) > arcPart && len(p) < arcPart*3/2 {
				n = len(p)/2 + 1
			}
			q := p[:n]
			lo, hi := q[0], q[0]
			for _, t := range q {
				lo, hi = arcPoint{min(lo.x, t.x), min(lo.y, t.y)}, arcPoint{max(hi.x, t.x), max(hi.y, t.y)}
			}
			b := arcBox{uint16(lo.x / boxCells), uint16(lo.y / boxCells), uint16(hi.x/boxCells + 1), uint16(hi.y/boxCells + 1), a.left, a.right, 0}
			l = append(l, piece{q, rank, hilbert(int(b.x0/2+b.x1/2), int(b.y0/2+b.y1/2), 1<<16), b, arcTokens(q, b, grid)})
			p = p[n-1:]
		}
	}
	slices.SortStableFunc(l, func(a, b piece) int { return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.order, b.order)) })
	var h rans.Histogram
	var first [7]uint32
	for i := range l {
		h.Add(l[i].tokens, 0)
		for k := int(l[i].rank) + 1; k < len(first); k++ {
			first[k]++
		}
	}
	t := h.Tables()
	var data []byte
	size := make([]uint16, len(l))
	for i := range l {
		n := len(data)
		data = rans.Append(data, l[i].tokens, t, t)
		size[i] = uint16(len(data) - n)
	}
	var cols []byte
	for c := range 7 {
		last := uint16(0)
		for i := range l {
			b := &l[i].box
			v := [...]uint16{b.x0, b.y0, b.x1 - b.x0, b.y1 - b.y0, size[i], b.left, b.right}[c]
			d := v
			switch c {
			case 0, 1, 5:
				d -= last
			case 6:
				d -= b.left
			}
			last = v
			cols = binary.AppendUvarint(cols, uint64(rans.Zigzag(int32(int16(d)))))
		}
	}
	var o []byte
	for _, v := range first {
		o = binary.LittleEndian.AppendUint32(o, v)
	}
	o = t.AppendTo(o)
	cols = deflated(cols)
	o = append(binary.LittleEndian.AppendUint32(o, uint32(len(cols))), cols...)
	return append(o, data...)
}

// arcTokens is the inverse of decode.
func arcTokens(p []arcPoint, b arcBox, grid int32) []rans.Token {
	t := []rans.Token{{Value: int32(len(p)), Ctx: 15}, {Value: p[0].x/grid - int32(b.x0)*boxCells/grid, Ctx: 31}, {Value: p[0].y/grid - int32(b.y0)*boxCells/grid, Ctx: 31}}
	var dx, dy int32
	for i := 1; i < len(p); i++ {
		x, y := (p[i].x-p[i-1].x)/grid, (p[i].y-p[i-1].y)/grid
		m := max(rans.Abs(dx), rans.Abs(dy))
		t = append(t, rans.Token{Value: x - dx/2, Ctx: uint8(arcContext(m, 0))}, rans.Token{Value: y - dy/2, Ctx: uint8(arcContext(max(m, rans.Abs(x)), 1))})
		dx, dy = x, y
	}
	return t
}
