package gugik

import (
	"context"
	"math"
	"sort"

	"github.com/consi/clearhop/ridgeline"
)

const (
	tileW  = ridgeline.TileSize
	cellM  = 8 // the source map has one entry for 8 x 8 m
	cellsW = tileW / cellM
	blkW   = tileW / ridgeline.BlockSize
)

// survey is all sheets of one flight. Sheets of one survey fit together without a seam.
type survey struct {
	src    ridgeline.Source
	best   *Sheet
	sheets []rowSource
}

// rowSource gives the part of the tile row with northing n that a raster covers: tile columns x0 to x1 and their cells. The
// west column of the tile is e0.
type rowSource interface {
	row(e0, n int) (x0, x1 int, terrain, surface []int32)
}

// mosaic joins the sheets of a tile. Each 8 m cell takes all its data from the best survey that fills it completely. Terrain
// and surface always come from the same survey.
type mosaic struct {
	e0, n0  int // centre of the north-west cell
	surveys []survey
	owner   []uint8 // per 8 m cell: survey number + 1, or 0 if it must be put together from different surveys
	label   []uint8 // per 8 m cell: index into sources
	fill    []int32 // per 8 m cell: height for places without data
}

// newMosaic joins the sheets. The margin has the lowest rank; it can be nil.
func newMosaic(id ridgeline.TileID, sheets []*Sheet, open func(*Sheet) (*sheetRaster, error), outer *marginRaster) (*mosaic, error) {
	m := &mosaic{e0: id.E * tileW, n0: (id.N+1)*tileW - 1, owner: make([]uint8, cellsW*cellsW), label: make([]uint8, cellsW*cellsW), fill: make([]int32, cellsW*cellsW)}
	at := map[ridgeline.Source]int{}
	for _, s := range sheets {
		r, err := open(s)
		if err != nil {
			return nil, err
		}
		i, ok := at[s.Source()]
		if !ok {
			i = len(m.surveys)
			at[s.Source()] = i
			m.surveys = append(m.surveys, survey{src: s.Source(), best: s})
		}
		m.surveys[i].sheets = append(m.surveys[i].sheets, r)
	}
	sort.SliceStable(m.surveys, func(i, j int) bool { return better(m.surveys[i].best, m.surveys[j].best) })
	if outer != nil {
		m.surveys = append(m.surveys, survey{src: marginSource, sheets: []rowSource{outer}})
	}
	m.assign()
	return m, nil
}

// sources returns the source list for the tile. Entry 0 is "no data".
func (m *mosaic) sources() []ridgeline.Source {
	o := []ridgeline.Source{{Kind: ridgeline.NoData}}
	for _, s := range m.surveys {
		o = append(o, s.src)
	}
	return o
}

func (r *sheetRaster) row(e0, n int) (x0, x1 int, terrain, surface []int32) {
	y := r.n0 - n
	if y < 0 || y >= r.h {
		return
	}
	x0, x1 = max(0, r.e0-e0), min(tileW, r.e0-e0+r.w)
	if x0 >= x1 {
		return 0, 0, nil, nil
	}
	o := y*r.w + e0 - r.e0
	return x0, x1, r.terrain[o+x0 : o+x1], r.surface[o+x0 : o+x1]
}

func (m *mosaic) assign() {
	sum, cnt := make([]float64, cellsW*cellsW), make([]int, cellsW*cellsW)
	full := make([][]uint64, len(m.surveys))
	for i := range full {
		full[i] = make([]uint64, cellsW)
	}
	for cy := range cellsW {
		for i := range full {
			clear(full[i])
			for y := range cellM {
				n := m.n0 - cy*cellM - y
				for _, r := range m.surveys[i].sheets {
					x0, x1, t, _ := r.row(m.e0, n)
					for x := x0; x < x1; x++ {
						if v := t[x-x0]; v != hole {
							c := x / cellM
							full[i][c] |= 1 << (y*cellM + x%cellM)
							sum[cy*cellsW+c] += float64(v)
							cnt[cy*cellsW+c]++
						}
					}
				}
			}
		}
		for cx := range cellsW {
			c := cy*cellsW + cx
			all, worst := uint64(0), 0
			for i := range full {
				b := full[i][cx]
				if b == math.MaxUint64 {
					m.owner[c], m.label[c] = uint8(i+1), uint8(i+1)
					break
				}
				if b&^all != 0 && (worst == 0 || m.surveys[i].src.Sigma() > m.surveys[worst-1].src.Sigma()) {
					worst = i + 1
				}
				all |= b
			}
			if m.owner[c] == 0 && all == math.MaxUint64 {
				m.label[c] = uint8(worst)
			}
		}
	}
	m.limit()
	m.spread(sum, cnt)
}

// limit reduces each block to two sources, which is the most that the format can store. A cell can only change to a label
// with a larger error, so the file never claims more accuracy than the data has.
func (m *mosaic) limit() {
	for by := range blkW {
		for bx := range blkW {
			var n [256]int
			cell := func(i int) *uint8 { return &m.label[(by*8+i/8)*cellsW+bx*8+i%8] }
			for i := range 64 {
				n[*cell(i)]++
			}
			var used []int
			for l := range n[1:] {
				if n[l+1] > 0 {
					used = append(used, l+1)
				}
			}
			room := 2 - b2i(n[0] > 0)
			if len(used) <= room {
				continue
			}
			sort.Slice(used, func(i, j int) bool { return m.surveys[used[i]-1].src.Sigma() > m.surveys[used[j]-1].src.Sigma() })
			worst, other := used[0], used[1]
			for _, l := range used[1:] {
				if n[l] > n[other] {
					other = l
				}
			}
			for i := range 64 {
				if l := cell(i); *l != 0 && int(*l) != worst && (room == 1 || int(*l) != other) {
					*l = uint8(worst)
				}
			}
		}
	}
}

// spread calculates smooth heights for places without data. They only have to compress well; readers never use them.
func (m *mosaic) spread(sum []float64, cnt []int) {
	type level struct {
		w int
		v []float64
		n []int
	}
	l := []level{{cellsW, sum, cnt}}
	for l[len(l)-1].w > 1 {
		a := l[len(l)-1]
		b := level{a.w / 2, make([]float64, a.w*a.w/4), make([]int, a.w*a.w/4)}
		for i := range a.v {
			if a.n[i] > 0 {
				j := i/a.w/2*b.w + i%a.w/2
				b.v[j] += a.v[i] / float64(a.n[i])
				b.n[j]++
			}
		}
		l = append(l, b)
	}
	for i := len(l) - 1; i >= 0; i-- {
		a := l[i]
		for j := range a.v {
			switch {
			case a.n[j] > 0:
				a.v[j] /= float64(a.n[j])
			case i+1 < len(l):
				a.v[j] = l[i+1].v[j/a.w/2*l[i+1].w+j%a.w/2]
			}
		}
	}
	for i, v := range l[0].v {
		m.fill[i] = int32(math.Round(v))
	}
}

// Rows implements ridgeline.Raster.
func (m *mosaic) Rows(ctx context.Context, y0, y1 int, terrain, obstacle []int32) error {
	for y := y0; y < y1; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		t, o := terrain[(y-y0)*tileW:][:tileW], obstacle[(y-y0)*tileW:][:tileW]
		row := y / cellM * cellsW
		for c := range cellsW {
			v := m.fill[row+c]
			for x := c * cellM; x < (c+1)*cellM; x++ {
				t[x], o[x] = v, 0
			}
		}
		for i := len(m.surveys) - 1; i >= 0; i-- { // the best survey writes last
			for _, r := range m.surveys[i].sheets {
				x0, x1, rt, rs := r.row(m.e0, m.n0-y)
				for x := x0; x < x1; x++ {
					if v := rt[x-x0]; v != hole {
						if w := m.owner[row+x/cellM]; w == 0 || int(w) == i+1 {
							t[x], o[x] = v, max(0, rs[x-x0]-v)
						}
					}
				}
			}
		}
	}
	return nil
}
