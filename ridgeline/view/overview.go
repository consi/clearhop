package view

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"

	"github.com/consi/clearhop/ridgeline"
)

const (
	overviewMagic = "LPOV\x04"
	overviewSize  = ridgeline.TileSize >> overviewLevel // cells on the side of the finest level
	coarseLevel   = 8                                   // the levels from here stay in memory
)

// layer is one level of an overview.
type layer struct {
	n       int
	terrain []int16  // dm, or noData
	object  []uint16 // cm
	class   []uint8
	quality []uint8           // same n, or half of it at the finest level, because it has no smaller cells than 64 m
	relief  *ridgeline.Relief // only after buildOverview, without Terrain
	homes   []uint8           // only after buildOverview: the number of buildings in each cell
}

// size returns the memory of a layer in bytes.
func (l *layer) size() int { return 5*l.n*l.n + len(l.quality) }

const noData = -1 << 15

// overview has the levels 5 to 10 of one store tile.
type overview [MaxLevel - overviewLevel + 1]*layer

// stamp identifies the version of a store tile.
type stamp struct{ size, time int64 }

func overviewPath(dir string, id ridgeline.TileID) string {
	return filepath.Join(dir, strconv.Itoa(id.E), strconv.Itoa(id.N)+".lpo")
}

// buildOverview reads a complete store tile with all processors. It also fills the cells for the pack.
func buildOverview(ctx context.Context, st *ridgeline.Store, id ridgeline.TileID, fine *packCells) (*layer, error) {
	const n = overviewSize
	l := &layer{n, make([]int16, n*n), make([]uint16, n*n), make([]uint8, n*n), make([]uint8, n*n/4), &ridgeline.Relief{Solid: make([]uint8, n*n), Crown: make([]uint8, n*n), Trees: make([]uint8, n*n)}, nil}
	buildings := make([]uint64, n*n)
	for i := range l.terrain {
		l.terrain[i] = noData
	}
	for i := range l.quality {
		l.quality[i] = 255
	}
	b := id.Bounds()
	workers := min(16, max(1, runtime.GOMAXPROCS(0)-1))
	const parts = 32
	next := make(chan int, parts)
	for i := range parts {
		next <- i
	}
	close(next)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cur := st.Cursor()
			defer cur.Close()
			c := new(cells)
			for p := range next {
				const h = ridgeline.TileSize / parts
				strip := ridgeline.Bounds{MinE: b.MinE, MaxE: b.MaxE, MinN: b.MinN + float64(p*h), MaxN: b.MinN + float64(p*h+h-1)}
				for q, err := range cur.Blocks(ctx, strip) {
					if err != nil {
						errs[w] = err
						return
					}
					if q.Void() {
						continue
					}
					if err := fine.add(q, c, int(q.E-b.MinE)>>blockShift, int(b.MaxN-q.N)>>blockShift); err != nil {
						errs[w] = err
						return
					}
					c.coarser() // overviewLevel is the next level
					relief, err := cur.Relief(q)
					if err != nil {
						errs[w] = err
						return
					}
					x, y := int(q.E-b.MinE)>>overviewLevel, int(b.MaxN-q.N)>>overviewLevel
					for i := range 4 {
						k := (y+i/2)*n + x + i%2
						if c.t[i] == noHeight {
							continue
						}
						l.terrain[k], l.object[k], l.class[k] = int16((c.t[i]+5)/10), uint16(c.o[i]), uint8(c.c[i])
						buildings[k] = relief[i].Buildings
						top := func(v int32) uint8 { return uint8(min(255, (v+ridgeline.ReliefTopUnit/2)/ridgeline.ReliefTopUnit)) }
						l.relief.Solid[k], l.relief.Crown[k], l.relief.Trees[k] = top(relief[i].Solid), top(relief[i].Crown), uint8(relief[i].Trees*100+.5)
					}
					l.quality[y/2*n/2+x/2] = q.ErrorCode()
				}
			}
		}()
	}
	wg.Wait()
	l.homes = ridgeline.CountBuildings(buildings)
	return l, errors.Join(append(errs, ctx.Err())...)
}

// half makes the next level.
func (l *layer) half() *layer {
	n := l.n / 2
	o := &layer{n, make([]int16, n*n), make([]uint16, n*n), make([]uint8, n*n), l.quality, nil, nil}
	for i := range n * n {
		var t, h, k int32
		var class [4]uint8
		j := i/n*2*l.n + i%n*2
		near := [4]int{j, j + 1, j + l.n, j + l.n + 1}
		for _, j := range near {
			if l.terrain[j] == noData {
				continue
			}
			t += int32(l.terrain[j])
			h += int32(l.object[j])
			class[k] = l.class[j]
			k++
		}
		if k == 4 && class[0] == class[1] && class[0] == class[2] { // the usual case, without a vote
			o.terrain[i], o.object[i], o.class[i] = int16(t/4), uint16(h/4), class[0]
			continue
		}
		if k == 0 {
			o.terrain[i] = noData
			continue
		}
		o.terrain[i], o.object[i] = int16(t/k), uint16(h/k)
		best := 0
		for _, c := range class[:k] {
			m := 0
			for _, d := range class[:k] {
				if c == d {
					m++
				}
			}
			if m > best {
				best, o.class[i] = m, c
			}
		}
	}
	if len(l.quality) == l.n*l.n {
		o.quality = make([]uint8, n*n)
		for i := range o.quality {
			for q := range 4 {
				o.quality[i] = max(o.quality[i], l.quality[(i/n*2+q/2)*l.n+i%n*2+q%2])
			}
		}
	}
	return o
}

func (l *layer) levels() *overview {
	o := &overview{l}
	for i := 1; i < len(o); i++ {
		o[i] = o[i-1].half()
	}
	return o
}

func widen[T int16 | uint16 | uint8](v []T) []int32 {
	o := make([]int32, len(v))
	for i, x := range v {
		o[i] = int32(x)
	}
	return o
}

// buffers has the memory for one plane of an overview while it is decoded.
var buffers = sync.Pool{New: func() any { return new([overviewSize * overviewSize]int32) }}

// narrow decodes a plane with n x n values and limits them to the range from low to high.
func narrow[T int16 | uint16 | uint8](n int, low, high int32, read func(v []int32) error) ([]T, error) {
	b := buffers.Get().(*[overviewSize * overviewSize]int32)
	defer buffers.Put(b)
	v := b[:n*n]
	if err := read(v); err != nil {
		return nil, err
	}
	o := make([]T, len(v))
	for i, x := range v {
		o[i] = T(max(low, min(high, x)))
	}
	return o, nil
}
func narrowSmooth[T int16 | uint16 | uint8](d []byte, low, high int32) ([]T, error) {
	return narrow[T](overviewSize, low, high, func(v []int32) error { return readSmooth(d, v, overviewSize, 0) })
}
func narrowClasses(d []byte, n int) ([]uint8, error) {
	return narrow[uint8](n, 0, math.MaxUint8, func(v []int32) error { return readClasses(d, v, n) })
}

func (l *layer) bytes(s stamp) []byte {
	le := binary.LittleEndian
	o := le.AppendUint64(le.AppendUint64([]byte(overviewMagic), uint64(s.size)), uint64(s.time))
	put := func(b []byte) { o = append(binary.AppendUvarint(o, uint64(len(b))), b...) }
	t, m := grid{n: l.n, v: widen(l.terrain)}, grid{n: l.n, v: make([]int32, l.n*l.n)}
	for i, h := range t.v {
		if m.v[i] = 1; h == noData {
			t.v[i], m.v[i] = noHeight, 0
		}
	}
	put(appendMasked(nil, &m, &t, 1))
	put(appendSmooth(nil, widen(l.object), l.n, 0, 40))
	put(appendClasses(nil, widen(l.class), l.n))
	put(appendClasses(nil, widen(l.quality), l.n/2))
	// The relief has the crowns above the solid tops, because most places have no trees.
	trees := widen(l.relief.Crown)
	for i, v := range l.relief.Solid {
		trees[i] = max(0, trees[i]-int32(v))
	}
	put(appendSmooth(nil, widen(l.relief.Solid), l.n, 0, 0))
	put(appendSmooth(nil, trees, l.n, 0, 1))
	put(appendSmooth(nil, widen(l.relief.Trees), l.n, 0, 4))
	put(appendClasses(nil, widen(l.homes), l.n))
	return le.AppendUint32(o, crc32.ChecksumIEEE(o))
}

// overviewParts examines the file of an overview and returns its parts.
func overviewParts(d []byte, s stamp) (o [][]byte, err error) {
	defer guard(&err)
	le := binary.LittleEndian
	h := len(overviewMagic)
	if len(d) < h+20 || string(d[:h]) != overviewMagic || crc32.ChecksumIEEE(d[:len(d)-4]) != le.Uint32(d[len(d)-4:]) {
		return nil, ErrCorrupt
	}
	if (stamp{int64(le.Uint64(d[h:])), int64(le.Uint64(d[h+8:]))}) != s {
		return nil, fmt.Errorf("view: old overview")
	}
	for d = d[h+16 : len(d)-4]; len(d) > 0; {
		n, k := binary.Uvarint(d)
		o, d = append(o, d[k:k+int(n)]), d[k+int(n):]
	}
	if len(o) != 8 {
		return nil, ErrCorrupt
	}
	return o, nil
}

func parseLayer(d []byte, s stamp) (l *layer, err error) {
	parts, err := overviewParts(d, s)
	if err != nil {
		return nil, err
	}
	defer guard(&err)
	const n = overviewSize
	l = &layer{n: n}
	var errs [4]error
	l.terrain, errs[0] = parseTerrain(parts[0])
	l.object, errs[1] = narrowSmooth[uint16](parts[1], 0, math.MaxUint16)
	l.class, errs[2] = narrowClasses(parts[2], n)
	l.quality, errs[3] = narrowClasses(parts[3], n/2)
	if err := errors.Join(errs[:]...); err != nil {
		return nil, err
	}
	return l, nil
}

// parseTerrain decodes the first part of an overview.
func parseTerrain(b []byte) (o []int16, err error) {
	defer guard(&err)
	k, m := binary.Uvarint(b)
	mask, b := b[m:m+int(k)], b[m+int(k):]
	if o, err = narrowSmooth[int16](b, math.MinInt16, math.MaxInt16); err != nil {
		return nil, err
	}
	if len(mask) > 0 {
		v, err := narrowClasses(mask, overviewSize)
		if err != nil {
			return nil, err
		}
		for i, x := range v {
			if x == 0 {
				o[i] = noData
			}
		}
	}
	return o, nil
}

// loadRelief reads the relief from the file of an overview.
func loadRelief(dir string, id ridgeline.TileID, s stamp) (*ridgeline.Relief, error) {
	d, err := os.ReadFile(overviewPath(dir, id))
	if err != nil {
		return nil, err
	}
	p, err := overviewParts(d, s)
	if err != nil {
		return nil, err
	}
	var o ridgeline.Relief
	var trees []int16
	var errs [4]error
	var wg sync.WaitGroup
	wg.Go(func() { o.Terrain, errs[0] = parseTerrain(p[0]) })
	wg.Go(func() { o.Solid, errs[1] = narrowSmooth[uint8](p[4], 0, math.MaxUint8) })
	wg.Go(func() { trees, errs[2] = narrowSmooth[int16](p[5], math.MinInt16, math.MaxInt16) })
	wg.Go(func() { o.Trees, errs[3] = narrowSmooth[uint8](p[6], 0, 100) })
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		return nil, err
	}
	o.Crown = make([]uint8, len(trees))
	for i, v := range trees {
		o.Crown[i] = uint8(max(0, min(math.MaxUint8, int32(v)+int32(o.Solid[i]))))
	}
	return &o, nil
}

// Homes is the number of buildings in a cell of ridgeline.ReliefStep. X and Y are the numbers of the cell from the origin to the east
// and to the north.
type Homes struct {
	X, Y  int32
	Count uint8
}

// loadHomes reads the cells with buildings from the file of an overview.
func loadHomes(dir string, id ridgeline.TileID, s stamp) ([]Homes, error) {
	d, err := os.ReadFile(overviewPath(dir, id))
	if err != nil {
		return nil, err
	}
	p, err := overviewParts(d, s)
	if err != nil {
		return nil, err
	}
	const n = overviewSize
	v, err := decodeClasses(p[7], n)
	if err != nil {
		return nil, err
	}
	o := []Homes{}
	for i, c := range v {
		if c > 0 {
			o = append(o, Homes{int32(id.E*n + i%n), int32(id.N*n + n - 1 - i/n), uint8(min(c, 255))})
		}
	}
	return o, nil
}

// loadOverview reads the file of an overview. It gives an error if the file is old or damaged.
func loadOverview(dir string, id ridgeline.TileID, s stamp) (*layer, error) {
	d, err := os.ReadFile(overviewPath(dir, id))
	if err != nil {
		return nil, err
	}
	return parseLayer(d, s)
}

// put copies a level of an overview to a tile.
func (r *raster) put(l *layer, id ridgeline.TileID, k Key) {
	level := int(k.Level)
	b, t := k.Bounds(), id.Bounds()
	x, y := int(t.MinE-b.MinE)>>level, int(b.MaxN-t.MaxN)>>level
	n := l.n
	lay(&r.terrain, l.terrain, n, x, y, func(h int16) int32 {
		if h == noData {
			return noHeight
		}
		return int32(h) * 10
	})
	lay(&r.mask, l.terrain, n, x, y, func(h int16) int32 {
		if h == noData {
			return 0
		}
		return 1
	})
	lay(&r.object, l.object, n, x, y, func(v uint16) int32 { return int32(v) })
	same := func(v uint8) int32 { return int32(v) }
	lay(&r.class, l.class, n, x, y, same)
	if len(l.quality) == n*n {
		lay(&r.quality, l.quality, n, x, y, same)
	} else {
		lay(&r.quality, l.quality, n/2, x/2, y/2, same)
	}
}

// lay is paste for values of another type. It changes only the values that the raster needs, because a tile often shows a small
// part of an overview.
func lay[T int32 | int16 | uint16 | uint8](g *grid, src []T, w, x0, y0 int, change func(T) int32) {
	x0, y0 = x0+g.apron, y0+g.apron
	a, b := max(0, -x0), min(w, g.n-x0)
	if a >= b {
		return
	}
	for y := max(0, -y0); y < min(w, g.n-y0); y++ {
		o := g.v[(y0+y)*g.n+x0+a:]
		for i, v := range src[y*w+a : y*w+b] {
			o[i] = change(v)
		}
	}
}
