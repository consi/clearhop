package view

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"

	"github.com/consi/clearhop/ridgeline"
)

const (
	overviewMagic = "LPOV\x03"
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
}

const noData = -1 << 15

// overview has the levels 5 to 10 of one store tile.
type overview [MaxLevel - overviewLevel + 1]*layer

// stamp identifies the version of a store tile.
type stamp struct{ size, time int64 }

func overviewPath(dir string, id ridgeline.TileID) string {
	return filepath.Join(dir, strconv.Itoa(id.E), strconv.Itoa(id.N)+".lpo")
}

// buildOverview reads a complete store tile with all processors.
func buildOverview(ctx context.Context, st *ridgeline.Store, id ridgeline.TileID) (*layer, error) {
	const n = overviewSize
	l := &layer{n, make([]int16, n*n), make([]uint16, n*n), make([]uint8, n*n), make([]uint8, n*n/4), &ridgeline.Relief{Solid: make([]uint8, n*n), Crown: make([]uint8, n*n), Trees: make([]uint8, n*n)}}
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
					if _, err := c.reduce(q, overviewLevel); err != nil {
						errs[w] = err
						return
					}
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
						top := func(v int32) uint8 { return uint8(min(255, (v+ridgeline.ReliefTopUnit/2)/ridgeline.ReliefTopUnit)) }
						l.relief.Solid[k], l.relief.Crown[k], l.relief.Trees[k] = top(relief[i].Solid), top(relief[i].Crown), uint8(relief[i].Trees*100+.5)
					}
					l.quality[y/2*n/2+x/2] = q.ErrorCode()
				}
			}
		}()
	}
	wg.Wait()
	return l, errors.Join(append(errs, ctx.Err())...)
}

// half makes the next level.
func (l *layer) half() *layer {
	n := l.n / 2
	o := &layer{n, make([]int16, n*n), make([]uint16, n*n), make([]uint8, n*n), l.quality, nil}
	for i := range n * n {
		var t, h, k int32
		var class [4]uint8
		for q := range 4 {
			j := (i/n*2+q/2)*l.n + i%n*2 + q%2
			if l.terrain[j] == noData {
				continue
			}
			t += int32(l.terrain[j])
			h += int32(l.object[j])
			class[k] = l.class[j]
			k++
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
func narrow[T int16 | uint16 | uint8](v []int32) []T {
	o := make([]T, len(v))
	for i, x := range v {
		o[i] = T(x)
	}
	return o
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
	if len(o) != 7 {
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
	t, e1 := parseTerrain(parts[0])
	o, e2 := decodeSmooth(parts[1], n, 0)
	c, e3 := decodeClasses(parts[2], n)
	q, e4 := decodeClasses(parts[3], n/2)
	if err := errors.Join(e1, e2, e3, e4); err != nil {
		return nil, err
	}
	for i := range o {
		o[i] = max(0, o[i])
	}
	l.terrain, l.object, l.class, l.quality = t, narrow[uint16](o), narrow[uint8](c), narrow[uint8](q)
	return l, nil
}

// parseTerrain decodes the first part of an overview.
func parseTerrain(b []byte) (o []int16, err error) {
	defer guard(&err)
	k, m := binary.Uvarint(b)
	mask, b := b[m:m+int(k)], b[m+int(k):]
	t, err := decodeSmooth(b, overviewSize, 0)
	if err != nil {
		return nil, err
	}
	if o = narrow[int16](t); len(mask) > 0 {
		v, err := decodeClasses(mask, overviewSize)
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
	var solid, trees, part []int32
	var errs [4]error
	var wg sync.WaitGroup
	wg.Go(func() { o.Terrain, errs[0] = parseTerrain(p[0]) })
	wg.Go(func() { solid, errs[1] = decodeSmooth(p[4], overviewSize, 0) })
	wg.Go(func() { trees, errs[2] = decodeSmooth(p[5], overviewSize, 0) })
	wg.Go(func() { part, errs[3] = decodeSmooth(p[6], overviewSize, 0) })
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		return nil, err
	}
	for i, v := range trees {
		trees[i], part[i] = max(0, min(255, v+solid[i])), max(0, min(100, part[i]))
	}
	o.Solid, o.Crown, o.Trees = narrow[uint8](solid), narrow[uint8](trees), narrow[uint8](part)
	return &o, nil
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
func lay[T int16 | uint16 | uint8](g *grid, src []T, w, x0, y0 int, change func(T) int32) {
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
