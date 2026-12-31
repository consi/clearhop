package ridgeline

import (
	"github.com/consi/clearhop/ridgeline/internal/predict"
	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// objPred is the obstacle predictor: the mean of MED and four neighbours.
func objPred(g []int32, n, x, y int) (int32, int) {
	p, c := predict.Median(g, n, x, y)
	c = objContext(p, c)
	if x == 0 && y == 0 {
		return p, c
	}
	i := y*n + x
	var a int32
	if x > 0 {
		a = g[i-1]
	} else {
		a = g[i-n]
	}
	b := a
	if y > 0 {
		b = g[i-n]
	}
	d, e := b, b
	if x > 0 && y > 0 {
		d = g[i-n-1]
	}
	if y > 0 && x+1 < n {
		e = g[i-n+1]
	}
	return ((a+b+d+e+2)>>2 + p + 1) >> 1, c
}

// objContext separates the contexts of places without obstacles, with low ones and with high ones.
func objContext(p int32, c int) int {
	set := 0
	if p > 0 {
		set = 10
	}
	if p > 12 {
		set = 20
	}
	return min(c, 9) + set
}

// decodeObj decodes n x n obstacle cells. It does the same as objPred for each cell, but it is faster for the cells that are not
// at an edge, and for places without obstacles.
func decodeObj(o []int32, n int, r *rans.Reader) {
	one := func(x, y int) int32 {
		p, c := objPred(o, n, x, y)
		p += r.Next(c)
		o[y*n+x] = p
		return p
	}
	for x := range n {
		one(x, 0)
	}
	for y := 1; y < n; y++ {
		north, row := o[(y-1)*n:y*n], o[y*n:(y+1)*n]
		a, d := int32(0), int32(0) // the cells to the west and to the north-west
		for x := 0; x < n; x++ {
			if a|d|north[x] == 0 {
				// The prediction and the context are 0 up to the first obstacle here, or in the row to the north.
				m := x + 1
				for m < n && north[m] == 0 {
					m++
				}
				if m < n {
					m-- // this cell has an obstacle to the north-east
				}
				k := r.Zeros(0, m-x)
				clear(row[x : x+k])
				if x += k; x == n {
					break
				}
			}
			b := north[x]
			if x == 0 || x == n-1 {
				a = one(x, y)
			} else {
				e := north[x+1]
				p, c := predict.Inner(a, b, d, e)
				a = ((a+b+d+e+2)>>2+p+1)>>1 + r.Next(objContext(p, c))
				row[x] = a
			}
			d = b
		}
	}
}
