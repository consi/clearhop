// Package view makes rasters for a screen from a Ridgeline store. A screen has a fixed number of pixels, so a view tile always
// has 256 x 256 cells, and its level selects the size of a cell. The encoded tiles are small, because the error of the heights
// is just below the limit that a person can see at this level. FORMAT.md describes them.
package view

import (
	"context"
	"errors"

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

func newGrid(level, finest, apron int) grid {
	l := max(level, finest)
	n := Size>>(l-level) + 2*apron
	return grid{l, n, apron, make([]int32, n*n)}
}

// raster is one tile before the encoding.
type raster struct {
	terrain, object grid // cm
	mask            grid // 1 = data
	class           grid
	quality         grid // error code of the store
	partial         bool // some data is not ready
}

func newRaster(level int) *raster {
	r := &raster{newGrid(level, 0, Apron), newGrid(level, objectLevel, Apron), newGrid(level, maskLevel, 0), newGrid(level, classLevel, 1), newGrid(level, qualityLevel, 0), false}
	for i := range r.terrain.v {
		r.terrain.v[i] = noHeight
	}
	for i := range r.quality.v {
		r.quality.v[i] = 255
	}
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
	t, o, m, c [64 * 64]int32
	band       [64 * 64]int32
}

// reduce calculates the mean heights and the most frequent class for each cell of a level.
func (c *cells) reduce(b *ridgeline.Block, level int) (hasClass bool, err error) {
	n := 64 >> level
	partial := b.Partial()
	if level == 0 {
		for i := range c.t {
			c.t[i] = b.Terrain(i&63, i>>6)
		}
	} else {
		half := int32(1) << (2*level - 1)
		for y := range n {
			for x := range n {
				s := int32(0)
				for j := y << level; j < (y+1)<<level; j++ {
					for i := x << level; i < (x+1)<<level; i++ {
						s += b.Terrain(i, j)
					}
				}
				c.t[y*n+x] = (s + half) >> (2 * level)
			}
		}
	}
	ol := max(level, objectLevel)
	on := 64 >> ol
	for y := range on {
		for x := range on {
			s := int32(0)
			for j := y << ol; j < (y+1)<<ol; j += 2 { // an object cell has a side of 2 m or more
				for i := x << ol; i < (x+1)<<ol; i += 2 {
					s += b.Obstacle(i, j)
				}
			}
			c.o[y*on+x] = s >> (2 * (ol - 1))
		}
	}
	ml := max(level, maskLevel)
	mn := 64 >> ml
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
	bn, err := b.Band(ridgeline.LandCover, c.band[:])
	if errors.Is(err, ridgeline.ErrNoData) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	cl := max(level, classLevel)
	cn := 64 >> cl
	k := max(1, bn/cn)
	for i := range cn * cn {
		var count [256]uint16
		best := int32(0)
		for q := range k * k {
			v := c.band[(i/cn*k+q/k)*bn+i%cn*k+q%k] & 255
			if count[v]++; count[v] > count[best] {
				best = v
			}
		}
		c.c[i] = best
	}
	return true, nil
}

// read makes a raster of a fine level from the blocks of the store.
func read(ctx context.Context, cur *ridgeline.Cursor, k Key) (*raster, error) {
	level := int(k.Level)
	r := newRaster(level)
	b := k.Bounds()
	margin := float64(int(Apron) << max(level, objectLevel))
	all := ridgeline.Bounds{MinE: b.MinE - margin, MinN: b.MinN - margin, MaxE: b.MaxE + margin, MaxN: b.MaxN + margin}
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
					return nil, err
				}
			}
		}
		return r, ctx.Err()
	}
	for q, err := range cur.Blocks(ctx, all) {
		if err == nil {
			err = use(q)
		}
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}
