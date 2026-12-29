package gugik

import (
	"context"
	"errors"

	"github.com/consi/clearhop/ridgeline"
)

const (
	treeN      = ridgeline.BlockSize / cellM // values on the side of a block
	treeLevels = 7
)

// trees makes the tree density band. A value is the part of the 64 cells of an 8 x 8 m square with an object of 2 m or
// more, in steps of 1/7. Blocks with 2 m obstacle cells get DensityFromObstacles. Kept blocks come from base. The slice tile is the
// encoded tile.
func (m *mosaic) trees(ctx context.Context, tile, base []byte, keep []bool) (ridgeline.Section, error) {
	var old func(k int, dst []int32) error
	if base != nil {
		var err error
		if old, _, err = ridgeline.ReadBand(base, ridgeline.TreeDensity); errors.Is(err, ridgeline.ErrNoData) {
			old = func(_ int, dst []int32) error { clear(dst); return nil }
		} else if err != nil {
			return ridgeline.Section{}, err
		}
	}
	cells, err := ridgeline.ObstacleCells(tile)
	if err != nil {
		return ridgeline.Section{}, err
	}
	count := make([]uint8, cellsW*cellsW)
	t, o := make([]int32, tileW*ridgeline.BlockSize), make([]int32, tileW*ridgeline.BlockSize)
	for by := range blkW {
		if err := m.Rows(ctx, by*ridgeline.BlockSize, (by+1)*ridgeline.BlockSize, t, o); err != nil {
			return ridgeline.Section{}, err
		}
		for y := range ridgeline.BlockSize {
			c := count[(by*treeN+y/cellM)*cellsW:][:cellsW]
			for x, v := range o[y*tileW:][:tileW] {
				if v >= ridgeline.TreeHeight {
					c[x/cellM]++
				}
			}
		}
	}
	var failed error
	s, err := ridgeline.EncodeBand(ridgeline.TreeDensity, "1/7", ridgeline.Levels, treeN, blkW*blkW, func(k int, d []int32) {
		if keep != nil && keep[k] {
			if err := old(k, d); err != nil {
				failed = err
				clear(d)
			}
			return
		}
		if cells[k] == 2 {
			for i := range d {
				d[i] = ridgeline.DensityFromObstacles
			}
			return
		}
		at := k/blkW*treeN*cellsW + k%blkW*treeN
		for i := range d {
			d[i] = (int32(count[at+i/treeN*cellsW+i%treeN])*treeLevels + 32) / 64
		}
	})
	if failed != nil {
		return s, failed
	}
	return s, err
}
