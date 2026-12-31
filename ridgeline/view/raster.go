// Package view makes rasters for a screen from a Ridgeline store. A screen has a fixed number of pixels, so a view tile always
// has 256 x 256 cells, and its level selects the size of a cell. The encoded tiles are small, because the error of the heights
// is just below the limit that a person can see at this level. FORMAT.md describes them.
package view

import (
	"context"
	"errors"
	"sync"

	"github.com/consi/clearhop/ridgeline"
)

const (
	// Size is the number of cells on the side of a tile.
	Size = 256
	// Apron is the number of extra cells of the heights on each side. The browser needs them for slopes.
	Apron = 2
	// MaxLevel is the coarsest level. A cell has a side of 2^level m.
	MaxLevel = 10

	overviewLevel = 5 // this level and all coarser levels come from the overviews
	blockShift    = 6
	noHeight      = -1 << 30
)

// Key is the number of a tile. The tile covers the cells with the centres from X*256*2^Level to the east, and from Y*256*2^Level
// to the north.
type Key struct {
	Level uint8
	X, Y  uint16
}

// Bounds returns the area of the cell centres of a tile.
func (k Key) Bounds() ridgeline.Bounds {
	s := float64(int(Size) << k.Level)
	e, n := float64(k.X)*s, float64(k.Y)*s
	return ridgeline.Bounds{MinE: e, MinN: n, MaxE: e + s - 1, MaxN: n + s - 1}
}

// source returns the area that gives the cells of a tile, with the margin.
func (k Key) source() ridgeline.Bounds {
	b, m := k.Bounds(), float64(int(Apron)<<max(k.Level, objectLevel))
	return ridgeline.Bounds{MinE: b.MinE - m, MinN: b.MinN - m, MaxE: b.MaxE + m, MaxN: b.MaxN + m}
}

// Each kind of data has the smallest useful cell. Below this level the raster has fewer cells.
const (
	objectLevel  = 1 // 2 m
	classLevel   = 2 // 4 m
	maskLevel    = 3 // 8 m
	qualityLevel = 6 // 64 m
)

// grid is a raster with a margin.
type grid struct {
	level, n, apron int
	v               []int32
}

// reset prepares a grid for a level. It uses the old memory again if it is large enough.
func (g *grid) reset(level, finest, apron int, empty int32) {
	l := max(level, finest)
	n := Size>>(l-level) + 2*apron
	v := g.v
	if cap(v) < n*n {
		v = make([]int32, n*n)
	}
	*g = grid{l, n, apron, v[:n*n]}
	for i := range g.v {
		g.v[i] = empty
	}
}

// raster is one tile before the encoding.
type raster struct {
	terrain, object grid // cm
	mask            grid // 1 = data
	class           grid
	quality         grid // error code of the store
	partial         bool // some data is not ready
}

// rasters keeps the memory of the rasters, 1.3 MB each. A caller that has the encoded tile can put its raster back.
var rasters = sync.Pool{New: func() any { return new(raster) }}

func newRaster(level int) *raster {
	r := rasters.Get().(*raster)
	r.terrain.reset(level, 0, Apron, noHeight)
	r.object.reset(level, objectLevel, Apron, 0)
	r.mask.reset(level, maskLevel, 0, 0)
	r.class.reset(level, classLevel, 1, 0)
	r.quality.reset(level, qualityLevel, 0, 255)
	r.partial = false
	return r
}

// paste copies w x w values to the raster. The north-west value is x0, y0 cells from the north-west corner of the tile.
func (g *grid) paste(src []int32, w, x0, y0 int) {
	x0, y0 = x0+g.apron, y0+g.apron
	a, b := max(0, -x0), min(w, g.n-x0)
	if a >= b {
		return
	}
	for y := max(0, -y0); y < min(w, g.n-y0); y++ {
		copy(g.v[(y0+y)*g.n+x0+a:], src[y*w+a:y*w+b])
	}
}

// cells has the values of one block for a level from 0 to 6.
type cells struct {
	level      int
	t, o, m, c [64 * 64]int32
	st, so     [64 * 64]int32 // sums of the heights, for coarser
	band       [64 * 64]int32
	bandSide   int // 0 = the tile has no classes
}

// reduce calculates the mean heights and the most frequent class for each cell of a level.
func (c *cells) reduce(b *ridgeline.Block, level int) (hasClass bool, err error) {
	c.level = level
	n := 64 >> level
	if level == 0 {
		for y := range 64 {
			copy(c.t[y*64:], b.TerrainRow(y))
		}
	} else {
		clear(c.st[:n*n])
		for y := range 64 {
			row, sums := b.TerrainRow(y), c.st[y>>level*n:][:n]
			for x := range sums {
				s := int32(0)
				for _, v := range row[x<<level : (x+1)<<level] {
					s += v
				}
				sums[x] += s
			}
		}
		c.roundTerrain()
	}
	ol := max(level, objectLevel)
	on := 64 >> ol
	clear(c.so[:on*on])
	if b.Obstacles() {
		for y := 0; y < 64; y += 2 { // an object cell has a side of 2 m or more
			sums := c.so[y>>ol*on:][:on]
			for x := 0; x < 64; x += 2 {
				sums[x>>ol] += b.Obstacle(x, y)
			}
		}
	}
	c.roundObjects()
	ml := max(level, maskLevel)
	mn := 64 >> ml
	partial := b.Partial()
	for i := range mn * mn {
		c.m[i] = 1
		if partial {
			c.m[i] = 0
			for q := range 1 << (2 * (ml - 3)) {
				if b.Source(i%mn<<ml+q%(1<<(ml-3))*8, i/mn<<ml+q>>(ml-3)*8).Kind != ridgeline.NoData {
					c.m[i] = 1
				}
			}
		}
	}
	if partial {
		for i := range n * n {
			if c.m[(i/n<<level>>ml)*mn+i%n<<level>>ml] == 0 {
				c.t[i] = noHeight
			}
		}
	}
	c.bandSide, err = b.Band(ridgeline.LandCover, c.band[:])
	if errors.Is(err, ridgeline.ErrNoData) {
		c.bandSide = 0
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c.vote()
	return true, nil
}

// coarser goes to the next level without the block. It gives the same values as reduce. The level must be maskLevel or more.
func (c *cells) coarser() {
	n := 64 >> c.level
	c.level++
	h := n / 2
	for i := range h * h { // this position is never behind the four cells that it needs
		j := i/h*2*n + i%h*2
		c.st[i] = c.st[j] + c.st[j+1] + c.st[j+n] + c.st[j+n+1]
		c.so[i] = c.so[j] + c.so[j+1] + c.so[j+n] + c.so[j+n+1]
		c.m[i] = c.m[j] | c.m[j+1] | c.m[j+n] | c.m[j+n+1]
	}
	c.roundTerrain()
	c.roundObjects()
	for i, m := range c.m[:h*h] {
		if m == 0 {
			c.t[i] = noHeight
		}
	}
	if c.bandSide > 0 {
		c.vote()
	}
}

func (c *cells) roundTerrain() {
	n := 64 >> c.level
	half := int32(1) << (2*c.level - 1)
	for i, s := range c.st[:n*n] {
		c.t[i] = (s + half) >> (2 * c.level)
	}
}
func (c *cells) roundObjects() {
	l := max(c.level, objectLevel)
	n := 64 >> l
	for i, s := range c.so[:n*n] {
		c.o[i] = s >> (2 * (l - 1))
	}
}

// vote finds the most frequent class of each cell.
func (c *cells) vote() {
	bn := c.bandSide
	n := 64 >> max(c.level, classLevel)
	k := max(1, bn/n)
	for i := range n * n {
		at := i/n*k*bn + i%n*k
		first, same := c.band[at], true
		for y := range k {
			for _, v := range c.band[at+y*bn:][:k] {
				same = same && v == first
			}
		}
		if same { // most cells
			c.c[i] = first & 255
			continue
		}
		var count [256]uint16
		best := int32(0)
		for q := range k * k {
			v := c.band[at+q/k*bn+q%k] & 255
			if count[v]++; count[v] > count[best] {
				best = v
			}
		}
		c.c[i] = best
	}
}

// read makes a raster of a fine level from the blocks of the store.
func read(ctx context.Context, cur *ridgeline.Cursor, k Key) (*raster, error) {
	r := newRaster(int(k.Level))
	if err := r.blocks(ctx, cur, k, k.source()); err != nil {
		return nil, err
	}
	return r, nil
}

// blocks writes the blocks in an area to the raster of tile k.
func (r *raster) blocks(ctx context.Context, cur *ridgeline.Cursor, k Key, all ridgeline.Bounds) error {
	level := int(k.Level)
	b := k.Bounds()
	west, north := int(b.MinE), int(b.MaxN)
	c := new(cells)
	use := func(q *ridgeline.Block) error {
		if q.Void() {
			return nil
		}
		classes, err := c.reduce(q, level)
		if err != nil {
			return err
		}
		x, y := int(q.E)-west, north-int(q.N)
		put := func(g *grid, v []int32) { g.paste(v, 64>>g.level, x>>g.level, y>>g.level) }
		put(&r.terrain, c.t[:])
		put(&r.object, c.o[:])
		put(&r.mask, c.m[:])
		if classes {
			put(&r.class, c.c[:])
		}
		if i, j := x>>blockShift, y>>blockShift; i >= 0 && j >= 0 && i < r.quality.n && j < r.quality.n {
			r.quality.v[j*r.quality.n+i] = int32(q.ErrorCode())
		}
		return nil
	}
	if level <= 2 { // few blocks, and the next tile needs some of them again
		for n := int(all.MinN) >> blockShift; n <= int(all.MaxN)>>blockShift; n++ {
			for e := int(all.MinE) >> blockShift; e <= int(all.MaxE)>>blockShift; e++ {
				q, err := cur.BlockAt(e<<blockShift, n<<blockShift)
				if errors.Is(err, ridgeline.ErrNoData) {
					continue
				}
				if err == nil {
					err = use(q)
				}
				if err != nil {
					return err
				}
			}
		}
		return ctx.Err()
	}
	for q, err := range cur.Blocks(ctx, all) {
		if err == nil {
			err = use(q)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
