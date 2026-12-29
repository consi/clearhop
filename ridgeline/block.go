package ridgeline

import "github.com/consi/clearhop/ridgeline/internal/rans"

// Block is a decoded square of 64 x 64 cells. Cell (0,0) is the north-west one, x grows east, y grows south.
type Block struct {
	// E and N are the centre of cell (0,0).
	E, N   float64
	ground [gridN * gridN]int32
	obj    [1024]int32
	oshift uint8
	mode   uint8
	oq     int32
	floor  int32 // what an empty obstacle cell adds: codec error + obstacle threshold
	e      int32
	r      *tile
	k      int
}

// Terrain returns the terrain height of a cell in cm.
func (b *Block) Terrain(x, y int) int32 { return b.ground[y*gridN+x] }

// Surface returns the upper limit of the terrain plus the obstacles in cm. It is never lower than the source data.
func (b *Block) Surface(x, y int) int32 {
	t := b.ground[y*gridN+x]
	if b.mode > 0 {
		if h := b.obj[(y>>b.oshift)*(BlockSize>>b.oshift)+x>>b.oshift]; h > 0 {
			return t + h*b.oq
		}
	}
	return t + b.floor
}

// Obstacle returns the height of the obstacle above the terrain in cm. A cell without an obstacle gives 0.
func (b *Block) Obstacle(x, y int) int32 {
	if b.mode == 0 {
		return 0
	}
	return b.obj[(y>>b.oshift)*(BlockSize>>b.oshift)+x>>b.oshift] * b.oq
}

// slack returns the largest possible difference between Surface and the source surface, in cm.
func (b *Block) slack(x, y int) int32 {
	if b.Obstacle(x, y) > 0 {
		return b.oq + b.e
	}
	return b.floor + b.e
}

// Source returns the survey of a cell. The caller must not change it.
func (b *Block) Source(x, y int) *Source { return &b.r.src.src[b.r.src.id(b.k, x, y)] }

// Sigma returns one sigma of the terrain error of the block in cm. It includes the coding error. If a part of the block has no
// data, the result is +Inf.
func (b *Block) Sigma() float64 { return decodeSigma(b.r.src.errCode[b.k]) }

// decode fills b with block k (raster order).
func (r *tile) decode(k int, b *Block, rec *[]rans.Token, scratch *[gridN * gridN]int32) (err error) {
	defer guard(&err, "block")
	bx, by := k%r.w, k/r.w
	b.r, b.k = r, k
	b.E, b.N = float64(r.e0)+float64(bx*BlockSize), float64(r.n0)-float64(by*BlockSize)
	p := r.ord.pos[k]
	d := r.blkD[r.blkO[p]:r.blkO[p+1]]
	fl := d[0]
	pr := &r.prof[fl>>6]
	g := b.ground[:]
	r.edges(g, bx, by)
	var br rans.Reader
	br.Record = rec
	br.Reset(d[1:], r.terrT)
	if fl&15 != 0 {
		clear(scratch[:])
	}
	for st, lv := postStep/2, 3; st >= 1; st, lv = st>>1, lv-1 {
		if fl>>lv&1 == 0 {
			level(g, scratch[:], st, 0, 0, nil)
		} else {
			level(g, scratch[:], st, lv*4, 2*pr.e+1, &br)
		}
	}
	m := fl >> 4 & 3
	b.mode, b.oshift, b.oq, b.floor, b.e = m, uint8(objShift[m]), pr.oq[m], pr.e+r.om, pr.e
	if m == 0 {
		return complete(&br, "block")
	}
	br.Use(r.objT, rans.Contexts)
	n := BlockSize >> objShift[m]
	o := b.obj[:n*n]
	for y := range n {
		for x := range n {
			q, c := objPred(o, n, x, y)
			o[y*n+x] = q + br.Next(c)
		}
	}
	return complete(&br, "block")
}

// edges writes the posts of a block, and the column and the row that it shares with its neighbours.
func (r *tile) edges(g []int32, bx, by int) {
	const n = BlockSize / postStep
	for j := 0; j <= n; j++ {
		for i := 0; i <= n; i++ {
			g[j*postStep*gridN+i*postStep] = r.post(bx*n+i, by*n+j)
		}
	}
	interpolateEdges(g)
}
func interpolateEdges(g []int32) {
	for s := postStep / 2; s >= 1; s >>= 1 {
		for c := s; c < BlockSize; c += 2 * s {
			g[c*gridN+BlockSize] = interp(g, c*gridN+BlockSize, c, s, gridN)
			g[BlockSize*gridN+c] = interp(g, BlockSize*gridN+c, c, s, 1)
		}
	}
}
func interp(g []int32, i, c, s, stride int) int32 {
	d := s * stride
	v := g[i-d] + g[i+d]
	if c >= 3*s && c+3*s < gridN {
		return (9*v - g[i-3*d] - g[i+3*d] + 8) >> 4
	}
	return v >> 1
}

// level decodes one step of the terrain grid. If b is nil, the step has only interpolation.
func level(rec, r []int32, st, c int, q int32, b *rans.Reader) {
	for y := 0; y < BlockSize; y += 2 * st {
		t, u := rec[y*gridN:y*gridN+gridN], r[y*gridN:y*gridN+gridN]
		for x := st; x < BlockSize; x += 2 * st {
			p := t[x-st] + t[x+st]
			if x >= 3*st && x+3*st < gridN {
				p = (9*p - t[x-3*st] - t[x+3*st] + 8) >> 4
			} else {
				p >>= 1
			}
			if b != nil {
				z := b.Next(c + min(3, int(rans.Abs(u[x-st])+rans.Abs(u[x+st]))))
				u[x] = z
				p += z * q
			}
			t[x] = p
		}
	}
	for y := st; y < BlockSize; y += 2 * st {
		t, u := rec[y*gridN:y*gridN+gridN], r[y*gridN:y*gridN+gridN]
		A, B := rec[(y-st)*gridN:(y-st)*gridN+gridN], rec[(y+st)*gridN:(y+st)*gridN+gridN]
		ra, rb := r[(y-st)*gridN:(y-st)*gridN+gridN], r[(y+st)*gridN:(y+st)*gridN+gridN]
		cub := y >= 3*st && y+3*st < gridN
		var C, D []int32
		if cub {
			C, D = rec[(y-3*st)*gridN:(y-3*st)*gridN+gridN], rec[(y+3*st)*gridN:(y+3*st)*gridN+gridN]
		}
		for x := 0; x < BlockSize; x += 2 * st {
			p := A[x] + B[x]
			if cub {
				p = (9*p - C[x] - D[x] + 8) >> 4
			} else {
				p >>= 1
			}
			if b != nil {
				z := b.Next(c + min(3, int(rans.Abs(ra[x])+rans.Abs(rb[x]))))
				u[x] = z
				p += z * q
			}
			t[x] = p
		}
		for x := st; x < BlockSize; x += 2 * st {
			p := A[x] + B[x]
			if cub {
				p = (9*p - C[x] - D[x] + 8) >> 4
			} else {
				p >>= 1
			}
			p2 := p
			if x+st < BlockSize {
				p2 = t[x-st] + t[x+st]
				if x >= 3*st && x+3*st < gridN {
					p2 = (9*p2 - t[x-3*st] - t[x+3*st] + 8) >> 4
				} else {
					p2 >>= 1
				}
			}
			p = (p + p2) >> 1
			if b != nil {
				z := b.Next(c + min(3, int(max(rans.Abs(ra[x])+rans.Abs(rb[x]), rans.Abs(u[x-st])+rans.Abs(u[x+st])))))
				u[x] = z
				p += z * q
			}
			t[x] = p
		}
	}
}
