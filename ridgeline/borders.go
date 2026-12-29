package ridgeline

import (
	"encoding/binary"
	"iter"
	"math"
	"sort"
	"strings"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// BordersFile is the name of the boundary file in a store.
const BordersFile = "borders.lpb"

// Vector sections of an LPB1 file. A boundary file has no blocks. A reader that knows only tiles refuses it correctly.
var borderSections = []string{"UNIT", "NAME", "ARC0", "ARC1", "ARC2", "ARC3", "ARC4"}

const (
	outside   = 0xffff
	unitCM    = 50 // coordinate unit
	boxCells  = 1600 / unitCM
	numLevels = 5
)

var levelGrid = [numLevels]int32{100, 20, 6, 2, 1}

// Rank tells which boundary an arc is.
type Rank uint8

const (
	Country Rank = iota
	Voivodeship
	County
	Municipality
	City     // between the town and the rural part of one municipality
	District // between districts of a city
)

// Unit is a cadastral unit, the smallest area in the file.
type Unit struct {
	Code string // e.g. 140401_1
	Name string
}

// Municipality returns the six-digit TERYT code of the municipality.
func (u Unit) Municipality() string {
	if k := u.Code[7]; k == '8' || k == '9' { // districts of large cities
		return u.Code[:4] + "01"
	}
	return u.Code[:6]
}

type arcBox struct {
	x0, y0, x1, y1, left, right uint16
	off                         uint32
}
type borderLevel struct {
	rank [7]int
	box  []arcBox
	dat  []byte
	t    *rans.DecodeTables
	grid int32
}

// Name is the name of a voivodeship (two-digit TERYT code) or a county (four digits).
type Name struct{ Code, Name string }

// Borders is a set of administrative boundaries. Each arc is stored one time, with the unit on its left side and on its right
// side. Thus a point lookup does not need polygons: the nearest arc to the east of the point gives the answer.
//
// Borders does not change after [ParseBorders], so all goroutines can use it.
type Borders struct {
	units  []Unit
	names  []Name
	levels [numLevels]borderLevel
}

// ParseBorders reads a boundary file. The result keeps a reference to d.
func ParseBorders(d []byte) (m *Borders, err error) {
	defer guard(&err, "borders")
	_, sec, _, err := parseContainer(d, borderSections, true)
	if err != nil {
		return nil, err
	}
	m = &Borders{}
	err = eachLine(sec["UNIT"], func(code, name string) error {
		if len(code) != 8 {
			return corrupt("unit code %q", code)
		}
		m.units = append(m.units, Unit{code, name})
		return nil
	})
	if err == nil {
		err = eachLine(sec["NAME"], func(code, name string) error {
			m.names = append(m.names, Name{code, name})
			return nil
		})
	}
	for z := range m.levels {
		if err == nil {
			err = m.levels[z].parse(sec[borderSections[2+z]], levelGrid[z], len(m.units))
		}
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

func eachLine(b []byte, f func(a, b string) error) error {
	t, err := inflate(b)
	if err != nil {
		return err
	}
	for _, s := range strings.Split(strings.TrimSpace(string(t)), "\n") {
		x, y, _ := strings.Cut(s, "\t")
		if err := f(x, y); err != nil {
			return err
		}
	}
	return nil
}

func (l *borderLevel) parse(d []byte, grid int32, units int) error {
	le := binary.LittleEndian
	l.grid = grid
	for k := range l.rank {
		l.rank[k] = int(le.Uint32(d[4*k:]))
		if k > 0 && l.rank[k] < l.rank[k-1] {
			return corrupt("boundary ranks are not in order")
		}
	}
	var err error
	if l.t, d, err = rans.ReadTables(d[28:]); err != nil {
		return corrupt("%v", err)
	}
	cn := int(le.Uint32(d))
	cols, err := inflate(d[4 : 4+cn])
	if err != nil {
		return err
	}
	l.dat = d[4+cn:]
	num := l.rank[6]
	if num > len(cols) {
		return corrupt("%d boundary boxes", num)
	}
	var col [7][]uint16
	for c := range col {
		col[c] = make([]uint16, num)
		prev := uint16(0)
		for i := range col[c] {
			x, q := binary.Uvarint(cols)
			cols = cols[q:]
			v := uint16(rans.Unzigzag(uint32(x)))
			switch c {
			case 0, 1, 5:
				v += prev
			case 2, 3:
				v += col[c-2][i]
			case 6:
				v += col[5][i]
			}
			col[c][i], prev = v, v
		}
	}
	l.box = make([]arcBox, num, num+1)
	off := uint32(0)
	for i := range l.box {
		l.box[i] = arcBox{col[0][i], col[1][i], col[2][i], col[3][i], col[5][i], col[6][i], off}
		for _, u := range []uint16{col[5][i], col[6][i]} {
			if u != outside && int(u) >= units {
				return corrupt("boundary refers to unit %d", u)
			}
		}
		off += uint32(col[4][i])
	}
	if int(off) != len(l.dat) {
		return corrupt("boundary directory covers %d of %d bytes", off, len(l.dat))
	}
	l.box = append(l.box, arcBox{off: off})
	return nil
}

// Units returns all cadastral units. The caller must not change them.
func (m *Borders) Units() []Unit { return m.units }

// Names returns the names of voivodeships and counties. The caller must not change them.
func (m *Borders) Names() []Name { return m.names }

func arcContext(d int32, axis int) int {
	b := 0
	for v := rans.Abs(d); v > 0 && b < 13; v >>= 1 {
		b++
	}
	return axis*16 + b
}

type arcPoint struct{ x, y int32 }

func (l *borderLevel) decode(i int, o []arcPoint) []arcPoint {
	c := &l.box[i]
	var b rans.Reader
	b.Reset(l.dat[c.off:l.box[i+1].off], l.t)
	n := b.Next(15)
	x := int32(c.x0)*boxCells/l.grid + b.Next(31)
	y := int32(c.y0)*boxCells/l.grid + b.Next(31)
	o = append(o[:0], arcPoint{x * l.grid, y * l.grid})
	var dx, dy int32
	for ; n > 1; n-- {
		m := max(rans.Abs(dx), rans.Abs(dy))
		dx = dx/2 + b.Next(arcContext(m, 0))
		dy = dy/2 + b.Next(arcContext(max(m, rans.Abs(dx)), 1))
		x += dx
		y += dy
		o = append(o, arcPoint{x * l.grid, y * l.grid})
	}
	return o
}

// Arc is a part of a boundary.
type Arc struct {
	Rank        Rank
	Left, Right *Unit // nil outside Poland
	Points      []Point
}

// Arcs gives all arcs that touch b, up to rank max. Zoom is a web map zoom level that selects the detail. The next step of
// the loop writes to the same Points slice again.
func (m *Borders) Arcs(b Bounds, max Rank, zoom int) iter.Seq[Arc] {
	return func(yield func(Arc) bool) {
		z := sort.SearchInts([]int{7, 9, 11, 13}, zoom)
		l := &m.levels[z]
		c := func(v float64) uint16 { return uint16(math.Max(0, math.Min(65535, v/16))) }
		x0, y0, x1, y1 := c(b.MinE), c(b.MinN), c(b.MaxE), c(b.MaxN)
		var buf []arcPoint
		var a Arc
		for r := Country; r <= min(max, District); r++ {
			for i := l.rank[r]; i < l.rank[r+1]; i++ {
				h := &l.box[i]
				if h.x0 > x1 || h.x1 < x0 || h.y0 > y1 || h.y1 < y0 {
					continue
				}
				buf = l.decode(i, buf)
				a.Rank, a.Left, a.Right, a.Points = r, m.unit(h.left), m.unit(h.right), a.Points[:0]
				for _, p := range buf {
					a.Points = append(a.Points, Point{E: float64(p.x) * unitCM / 100, N: float64(p.y) * unitCM / 100})
				}
				if !yield(a) {
					return
				}
			}
		}
	}
}
func (m *Borders) unit(i uint16) *Unit {
	if i == outside {
		return nil
	}
	return &m.units[i]
}

// At returns the unit at p, or nil outside Poland.
func (m *Borders) At(p Point) *Unit {
	l := &m.levels[numLevels-1]
	if p.E < 0 || p.N < 0 || p.E >= 65535*16 || p.N >= 65535*16 {
		return nil
	}
	X, Y := p.E*100/unitCM, p.N*100/unitCM
	cx, cy := uint16(p.E/16), uint16(p.N/16)
	var cand []int
	for i := range l.box[:len(l.box)-1] {
		if h := &l.box[i]; h.y0 <= cy && h.y1 >= cy && h.x1 >= cx {
			cand = append(cand, i)
		}
	}
	sort.Slice(cand, func(i, j int) bool { return l.box[cand[i]].x0 < l.box[cand[j]].x0 })
	best, unit := math.Inf(1), uint16(outside)
	var buf []arcPoint
	for _, i := range cand {
		h := &l.box[i]
		if float64(h.x0)*boxCells > best {
			break
		}
		buf = l.decode(i, buf)
		for j := 1; j < len(buf); j++ {
			y0, y1 := float64(buf[j-1].y), float64(buf[j].y)
			if (y0 > Y) == (y1 > Y) {
				continue
			}
			x := float64(buf[j-1].x) + (Y-y0)/(y1-y0)*float64(buf[j].x-buf[j-1].x)
			if x >= X && x < best {
				if best, unit = x, h.right; y1 > y0 { // the arc goes north, so west is on its left side
					unit = h.left
				}
			}
		}
	}
	return m.unit(unit)
}

// UnitsIn returns the units that touch b, in the sequence of their numbers.
func (m *Borders) UnitsIn(b Bounds) []*Unit {
	seen := map[*Unit]bool{}
	for a := range m.Arcs(b, District, 14) {
		if seen[a.Left] && seen[a.Right] {
			continue
		}
		for i := 1; i < len(a.Points); i++ {
			if b.crosses(a.Points[i-1], a.Points[i]) {
				seen[a.Left], seen[a.Right] = true, true
				break
			}
		}
	}
	seen[m.At(Point{(b.MinE + b.MaxE) / 2, (b.MinN + b.MaxN) / 2})] = true
	var o []*Unit
	for i := range m.units {
		if seen[&m.units[i]] {
			o = append(o, &m.units[i])
		}
	}
	return o
}

// crosses reports whether some part of the line from p to q is in b.
func (b Bounds) crosses(p, q Point) bool {
	t0, t1 := 0., 1.
	clip := func(d, room float64) bool { // the part of the line with t * d <= room
		switch {
		case d == 0:
			return room >= 0
		case d > 0:
			t1 = math.Min(t1, room/d)
		default:
			t0 = math.Max(t0, room/d)
		}
		return t0 <= t1
	}
	return clip(q.E-p.E, b.MaxE-p.E) && clip(p.E-q.E, p.E-b.MinE) && clip(q.N-p.N, b.MaxN-p.N) && clip(p.N-q.N, p.N-b.MinN)
}
