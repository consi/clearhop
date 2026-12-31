package ridgeline

import "testing"

func TestCountBuildings(t *testing.T) {
	const n, side = ReliefSize, ReliefSize * reliefPart
	cells := make([]uint64, n*n)
	put := func(x0, y0, w, h int) {
		for y := y0; y < y0+h; y++ {
			for x := x0; x < x0+w; x++ {
				cells[y/reliefPart*n+x/reliefPart] |= 1 << (y%reliefPart*reliefPart + x%reliefPart)
			}
		}
	}
	put(1, 1, 3, 2)           // in the first cell
	put(5, 1, 2, 2)           // a second one there
	put(14, 20, 6, 3)         // over the edge of two cells, with its centre in the cell 2, 2
	put(40, 40, 1, 2)         // too small
	put(side-3, side-3, 3, 3) // in the last corner
	put(side/2, 0, 1, side)   // a very long one is still one
	put(side-1, 100, 1, 4)    // the right edge must not touch the left one
	put(0, 101, 1, 4)         //
	o := CountBuildings(cells)
	total := 0
	for _, v := range o {
		total += int(v)
	}
	if o[0] != 2 || o[2*n+2] != 1 || o[n*n-1] != 1 || o[5*n+5] != 0 || total != 7 {
		t.Error(o[0], o[2*n+2], o[n*n-1], o[5*n+5], total)
	}
}
