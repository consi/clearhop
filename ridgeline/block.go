package ridgeline

import (
	"encoding/binary"
	"sync/atomic"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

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
	users  atomic.Int32 // the shared cache and the cursors that keep the block, see Store.blocks
}

// Terrain returns the terrain height of a cell in cm.
func (b *Block) Terrain(x, y int) int32 { return b.ground[y*gridN+x] }

// TerrainRow returns the terrain heights of a row in cm. The caller must not change them.
func (b *Block) TerrainRow(y int) []int32 { return b.ground[y*gridN:][:BlockSize] }

// Obstacles reports whether a cell of the block can have an obstacle.
func (b *Block) Obstacles() bool { return b.mode > 0 }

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
func (r *tile) decode(k int, b *Block, rec *[]rans.Token) error { return r.decodeCells(k, b, rec, 1) }

// decodeCells is decode for a caller that needs only the terrain of the cells whose x and y are multiples of step, which is 1 or 2.
func (r *tile) decodeCells(k int, b *Block, rec *[]rans.Token, step int) (err error) {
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
	var m marks
	for st, lv := postStep/2, 3; st >= 1; st, lv = st>>1, lv-1 {
		if fl>>lv&1 == 0 {
			if st >= step {
				level(g, &m, st, 0, 0, nil)
			}
		} else if st < step {
			m.skip(g, st, lv*4, &br)
		} else {
			level(g, &m, st, lv*4, 2*pr.e+1, &br)
		}
	}
	mode := fl >> 4 & 3
	b.mode, b.oshift, b.oq, b.floor, b.e = mode, uint8(objShift[mode]), pr.oq[mode], pr.e+r.om, pr.e
	if mode == 0 {
		return complete(&br, "block")
	}
	br.Use(r.objT, rans.Contexts)
	n := BlockSize >> objShift[mode]
	decodeObj(b.obj[:n*n], n, &br)
	return complete(&br, "block")
}

// edges writes the posts of a block, and the column and the row that it shares with its neighbours.
func (r *tile) edges(g []int32, bx, by int) {
	const n = BlockSize / postStep
	for j := 0; j <= n; j++ {
		// All posts of a row but the last one are in the same chunk.
		x, y, row := bx*n, by*n+j, g[j*postStep*gridN:]
		for i, h := range r.postChunkAt(y/postChunk*r.ntx + x/postChunk)[y%postChunk*postChunk+x%postChunk:][:n] {
			row[i*postStep] = int32(h) * postUnit
		}
		row[BlockSize] = r.post(x+n, y)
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

// level decodes one step of the terrain grid. If b is nil, the step has only interpolation. The contexts of a row need only the
// residuals of the steps and rows before it. So a row gets its predictions first, and then add decodes all its residuals.
func level(g []int32, m *marks, st, c int, q int32, b *rans.Reader) {
	n := BlockSize / 2 / st // new cells in a row
	row := func(y int) *[gridN]int32 { return (*[gridN]int32)(g[y*gridN:]) }
	for y := 0; y < BlockSize; y += 2 * st {
		t := row(y)
		// These are known cells of the row: st to the west of the new cell, and st and 3 st to the east. In the loop, w3 is 3 st to the west.
		w, e, e3 := t[0], t[2*st], t[4*st]
		t[st] = (w + e) >> 1
		for i := 1; i < n-1; i++ {
			x := 2*i*st + st
			w3 := w
			w, e, e3 = e, e3, t[x+3*st]
			t[x] = (9*(w+e) - w3 - e3 + 8) >> 4
		}
		t[BlockSize-st] = (e + e3) >> 1
		if b != nil {
			m.add(t, y, st, st, c, q, b)
		}
	}
	for y := st; y < BlockSize; y += 2 * st {
		t, A, B := row(y), row(y-st), row(y+st)
		C, D, cubic := A, B, y >= 3*st && y+3*st < gridN
		if cubic {
			C, D = row(y-3*st), row(y+3*st)
		}
		across := func(x int) int32 {
			p := A[x] + B[x]
			if cubic {
				return (9*p - C[x] - D[x] + 8) >> 4
			}
			return p >> 1
		}
		for x := 0; x < BlockSize; x += 2 * st {
			t[x] = across(x)
		}
		if b != nil {
			m.add(t, y, 0, st, c, q, b)
		}
		w, e, e3 := t[0], t[2*st], t[4*st]
		t[st] = (across(st) + (w+e)>>1) >> 1
		for i := 1; i < n-1; i++ {
			x := 2*i*st + st
			w3 := w
			w, e, e3 = e, e3, t[x+3*st]
			t[x] = (across(x) + (9*(w+e)-w3-e3+8)>>4) >> 1
		}
		t[BlockSize-st] = across(BlockSize - st) // the cell to the east is not known yet
		if b != nil {
			m.add(t, y, st, st, c, q, b)
		}
	}
}

// skip decodes the residuals of one step without the heights. The obstacles come after them in the stream.
func (m *marks) skip(g []int32, st, c int, b *rans.Reader) {
	for y := 0; y < BlockSize; y += 2 * st {
		m.add((*[gridN]int32)(g[y*gridN:]), y, st, st, c, 0, b)
	}
	for y := st; y < BlockSize; y += 2 * st {
		m.add((*[gridN]int32)(g[y*gridN:]), y, 0, st, c, 0, b)
		m.add((*[gridN]int32)(g[y*gridN:]), y, st, st, c, 0, b)
	}
}

// marks has the magnitudes of the residuals of a block, but not more than 3, because the contexts need no more. The rows have a
// margin, so it is possible to read 8 cells at each place.
type marks [gridN][BlockSize + 8]uint8

// add decodes the residuals of the new cells x, x + 2 st, x + 4 st ... of row y, and adds them to the predictions. The context of a
// cell is the larger sum of the marks on its two sides, in the row if x is not 0, and in the column if the row is new.
func (m *marks) add(t *[gridN]int32, y, x, st, c int, q int32, b *rans.Reader) {
	le := binary.LittleEndian
	const ones = 0x0101010101010101
	clip := func(s uint64) uint64 { return (s | s>>2&ones*3) & (3 * ones) } // 8 sums from 0 to 6, more than 3 gives 3
	var ctx [BlockSize]uint8
	var some uint64
	u := &m[y]
	for j := 0; j < BlockSize; j += 8 {
		var s uint64
		if x > 0 {
			s = clip(le.Uint64(u[j:]) + le.Uint64(u[j+2*st:]))
		}
		if y/st&1 == 1 {
			a, b := s, clip(le.Uint64(m[y-st][j+x:])+le.Uint64(m[y+st][j+x:]))
			// the larger one of two numbers with 2 bits
			ah, bh := a>>1&ones, b>>1&ones
			s = (ah|bh)<<1 | a&(ah|^bh)&ones | b&(bh|^ah)&ones
		}
		le.PutUint64(ctx[j:], s)
		some |= s
	}
	var res [BlockSize / 2]int32
	n, k := BlockSize/2/st, 0
	if some == 0 { // nearly always
		if k = b.Zeros(c, n); k == n {
			return
		}
	}
	z := res[:n-k]
	b.Row(c, ctx[2*k*st:], 2*st, z)
	for i, v := range z {
		if v != 0 {
			i = x + 2*(k+i)*st
			t[i] += v * q
			u[i] = uint8(min(3, rans.Abs(v)))
		}
	}
}
