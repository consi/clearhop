package ridgeline

import "github.com/consi/clearhop/ridgeline/internal/predict"

// objPred is the obstacle predictor: the mean of MED and four neighbours.
func objPred(g []int32, n, x, y int) (int32, int) {
	p, c := predict.Median(g, n, x, y)
	c = min(c, 9)
	if p > 12 {
		c += 20
	} else if p > 0 {
		c += 10
	}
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
