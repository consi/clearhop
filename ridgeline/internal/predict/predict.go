// Package predict guesses a sample of a raster from its neighbours. The store and the view tiles use it.
package predict

import "github.com/consi/clearhop/ridgeline/internal/rans"

// context changes a local gradient into a context from 0 to 9.
var contexts = func() (l [256]uint8) {
	for i := range l {
		for _, t := range []int{0, 1, 2, 4, 7, 12, 24, 60, 160} {
			if i > t {
				l[i]++
			}
		}
	}
	return
}()

func context(a int32) int { return int(contexts[min(a, 255)]) }

// Median returns the median-edge prediction and context of sample (x, y) in a grid of width w.
func Median(g []int32, w, x, y int) (int32, int) {
	i := y*w + x
	if y == 0 {
		switch x {
		case 0:
			return 0, 9
		case 1:
			return g[0], 4
		}
		return g[i-1], context(2 * rans.Abs(g[i-1]-g[i-2]))
	}
	if x == 0 {
		n := g[i-w]
		if w == 1 {
			return n, 0
		}
		return n, context(2 * rans.Abs(g[i-w+1]-n))
	}
	e := g[i-w]
	if x+1 < w {
		e = g[i-w+1]
	}
	return Inner(g[i-1], g[i-w], g[i-w-1], e)
}

// Inner is Median for a sample that has all neighbours: a to the west, b to the north, d to the north-west, e to the north-east.
func Inner(a, b, d, e int32) (int32, int) {
	return max(min(a, b), min(max(a, b), a+b-d)), context(rans.Abs(a-d) + rans.Abs(b-d) + rans.Abs(e-b))
}

// Class returns the most probable class, the second candidate and the context, from the cells to the west and north.
func Class(g []int32, n, x, y int) (first, second int32, ctx int) {
	i := y*n + x
	switch {
	case x == 0 && y == 0:
		return 0, 0, 0
	case y == 0:
		return g[i-1], g[i-1], 1
	case x == 0:
		if n > 1 && g[i-n] != g[i-n+1] {
			return g[i-n], g[i-n+1], 3
		}
		return g[i-n], g[i-n], 2
	}
	w, a, nw := g[i-1], g[i-n], g[i-n-1]
	ne := a
	if x+1 < n {
		ne = g[i-n+1]
	}
	ctx = 4
	if a != ne {
		ctx++
	}
	if w == a {
		if nw != w {
			ctx += 2
		}
		return w, ne, ctx
	}
	if nw == w { // a vertical edge continues
		return a, w, ctx + 4
	}
	if nw == a { // a horizontal edge continues
		return w, a, ctx + 6
	}
	return w, a, ctx + 8
}
