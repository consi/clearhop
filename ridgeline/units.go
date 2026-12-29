package ridgeline

import (
	"math"
	"slices"
	"sort"
	"strings"
)

// TileUnits tells which municipalities the blocks of a tile touch. A block at a boundary touches two or more. A block outside
// Poland belongs to the nearest municipality, so the margin at the border goes with its neighbour.
type TileUnits struct {
	Sets  []string // different combinations of municipalities: six-digit TERYT codes in order, with commas between them
	Block []uint16 // index into Sets for each block, in raster order
}

// Touch returns the blocks that touch a municipality whose code starts with the given TERYT code. Two digits select a
// voivodeship and four digits a county. An empty code selects all blocks.
func (u *TileUnits) Touch(code string) []bool {
	hit := make([]bool, len(u.Sets))
	for i, s := range u.Sets {
		hit[i] = setTouches(s, code)
	}
	o := make([]bool, len(u.Block))
	for k, i := range u.Block {
		o[k] = hit[i]
	}
	return o
}
func setTouches(set, code string) bool {
	return strings.HasPrefix(set, code) || strings.Contains(set, ","+code)
}

// TileUnits finds the municipalities of all blocks of a tile.
func (m *Borders) TileUnits(id TileID) *TileUnits {
	o := m.inside(id)
	if slices.Contains(o.Sets, "") {
		m.adopt(o, id)
	}
	return o
}

// inside does the same as TileUnits, but blocks outside Poland have the empty set.
func (m *Borders) inside(id TileID) *TileUnits {
	const n = tileBlocks
	west, north := float64(id.E*TileSize)-.5, float64((id.N+1)*TileSize)-.5 // edges of the tile
	square := func(x, y int) Bounds {
		e, t := west+float64(x*BlockSize), north-float64(y*BlockSize)
		return Bounds{e, t - BlockSize, e + BlockSize, t}
	}
	cross := map[int][]string{} // blocks with a boundary
	add := func(k int, u *Unit) {
		if u != nil {
			if c := u.Municipality(); !slices.Contains(cross[k], c) {
				cross[k] = append(cross[k], c)
			}
		} else if cross[k] == nil {
			cross[k] = []string{}
		}
	}
	at := func(v float64) int { return max(0, min(n-1, int(math.Floor(v/BlockSize)))) }
	all := Bounds{west, north - TileSize, west + TileSize, north}
	for a := range m.Arcs(all, Municipality, 22) {
		for i := 1; i < len(a.Points); i++ {
			p, q := a.Points[i-1], a.Points[i]
			if !all.crosses(p, q) {
				continue
			}
			for y := at(north - max(p.N, q.N)); y <= at(north-min(p.N, q.N)); y++ {
				for x := at(min(p.E, q.E) - west); x <= at(max(p.E, q.E)-west); x++ {
					if square(x, y).crosses(p, q) {
						add(y*n+x, a.Left)
						add(y*n+x, a.Right)
					}
				}
			}
		}
	}
	o := &TileUnits{Block: make([]uint16, n*n)}
	index := map[string]uint16{}
	set := func(s string) uint16 {
		i, ok := index[s]
		if !ok {
			i = uint16(len(o.Sets))
			index[s] = i
			o.Sets = append(o.Sets, s)
		}
		return i
	}
	const open = math.MaxUint16
	for k := range o.Block {
		o.Block[k] = open
	}
	order := make([]int, 0, len(cross))
	for k := range cross {
		order = append(order, k)
	}
	sort.Ints(order)
	for _, k := range order {
		slices.Sort(cross[k])
		o.Block[k] = set(strings.Join(cross[k], ","))
	}
	// Blocks that are connected and have no boundary between them have the same municipality, so one lookup is sufficient.
	var stack []int
	for k := range o.Block {
		if o.Block[k] != open {
			continue
		}
		b := square(k%n, k/n)
		code := ""
		if u := m.At(Point{(b.MinE + b.MaxE) / 2, (b.MinN + b.MaxN) / 2}); u != nil {
			code = u.Municipality()
		}
		i := set(code)
		o.Block[k] = i
		stack = append(stack[:0], k)
		for len(stack) > 0 {
			c := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, d := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
				x, y := c%n+d[0], c/n+d[1]
				if x >= 0 && y >= 0 && x < n && y < n && o.Block[y*n+x] == open {
					o.Block[y*n+x] = i
					stack = append(stack, y*n+x)
				}
			}
		}
	}
	return o
}

// adopt gives the blocks outside Poland to the nearest municipality, in squares of 8 x 8 blocks.
func (m *Borders) adopt(o *TileUnits, id TileID) {
	tile, abroad := id.Bounds(), uint16(slices.Index(o.Sets, ""))
	const n, side, reach = tileBlocks, 8, 20000.
	type point struct {
		p Point
		c string
	}
	var l []point
	for a := range m.Arcs(Bounds{tile.MinE - reach, tile.MinN - reach, tile.MaxE + reach, tile.MaxN + reach}, Country, 14) {
		u := a.Left
		if u == nil {
			u = a.Right
		}
		if u != nil {
			for _, p := range a.Points {
				l = append(l, point{p, u.Municipality()})
			}
		}
	}
	if len(l) == 0 {
		return
	}
	for y := 0; y < n; y += side {
		for x := 0; x < n; x += side {
			i := uint16(math.MaxUint16)
			for j := range side * side {
				k := (y+j/side)*n + x + j%side
				if o.Block[k] != abroad {
					continue
				}
				if i == math.MaxUint16 {
					c := Point{tile.MinE + float64((x+side/2)*BlockSize), tile.MaxN - float64((y+side/2)*BlockSize)}
					best, code := math.Inf(1), ""
					for _, p := range l {
						if d := (p.p.E-c.E)*(p.p.E-c.E) + (p.p.N-c.N)*(p.p.N-c.N); d < best {
							best, code = d, p.c
						}
					}
					j := slices.Index(o.Sets, code)
					if j < 0 {
						j = len(o.Sets)
						o.Sets = append(o.Sets, code)
					}
					i = uint16(j)
				}
				o.Block[k] = i
			}
		}
	}
}
