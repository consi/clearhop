package ridgeline

import (
	"encoding/binary"
	"sync"
	"sync/atomic"

	"github.com/consi/clearhop/ridgeline/internal/predict"
	"github.com/consi/clearhop/ridgeline/internal/rans"
)

const (
	// BlockSize is the side of a block in cells. A block is the unit of decoding.
	BlockSize = 64
	// TileSize is the side of a tile file in metres.
	TileSize = 16384

	tileBlocks   = TileSize / BlockSize
	gridN        = BlockSize + 1
	postStep     = 8
	postUnit     = 10 // cm
	postChunk    = 16
	pyramidEntry = 13
)

type profile struct {
	e, eo, ot int32
	oq        [4]int32
}

var objShift = [4]int{0, 1, 2, 4} // obstacle mode -> log2 of the cell side

// blockOrder maps blocks between raster order and their Hilbert position in the file.
type blockOrder struct{ pos, raster []int32 }

var orders sync.Map // [2]int -> *blockOrder

func hilbert(x, y, n int) int {
	d := 0
	for s := n / 2; s > 0; s /= 2 {
		rx, ry := 0, 0
		if x&s > 0 {
			rx = 1
		}
		if y&s > 0 {
			ry = 1
		}
		d += s * s * ((3 * rx) ^ ry)
		if ry == 0 {
			if rx == 1 {
				x, y = n-1-x, n-1-y
			}
			x, y = y, x
		}
	}
	return d
}
func orderFor(w, h int) *blockOrder {
	if o, ok := orders.Load([2]int{w, h}); ok {
		return o.(*blockOrder)
	}
	n := 1
	for n < max(w, h) {
		n *= 2
	}
	at := make([]int32, n*n)
	for k := range w * h {
		at[hilbert(k%w, k/w, n)] = int32(k) + 1
	}
	o := &blockOrder{pos: make([]int32, w*h)}
	for _, k := range at {
		if k > 0 {
			o.pos[k-1] = int32(len(o.raster))
			o.raster = append(o.raster, k-1)
		}
	}
	v, _ := orders.LoadOrStore([2]int{w, h}, o)
	return v.(*blockOrder)
}

// Section is a named part of a tile file. A tag that starts with a lower-case letter shows an optional band.
type Section struct {
	Tag  string
	Data []byte
}

type tile struct {
	w, h    int // blocks
	om      int32
	e0, n0  int32 // centre of cell (0,0), the north-west corner
	cellMM  int
	prof    []profile
	postT   *rans.DecodeTables
	terrT   *rans.DecodeTables
	objT    *rans.DecodeTables
	src     *sourceMap
	ord     *blockOrder
	pyramid []byte
	max256  []int32 // cm, conservative maxima
	max1024 []int32
	w256    int
	w1024   int
	nx, ny  int
	ntx     int
	postD   []byte
	postO   []uint32
	posts   []atomic.Pointer[[postChunk * postChunk]int16]
	blkD    []byte
	blkO    []uint32
	opt     []Section
	crcs    []checkedSection
	bandMu  sync.Mutex              // for changes of bands
	bands   atomic.Pointer[[]*band] // the bands that are parsed
	size    int
}

var tileSections = []string{"PROF", "TABS", "SRCE", "INDX", "NODE", "BLKS"}

// parseTile reads all metadata of a tile. d must stay valid and unchanged while the tile is in use. It examines
// the checksums of large sections only with full set. The decoder finds damage in them later, because each stream must end in
// a known state.
func parseTile(d []byte, full bool) (r *tile, err error) {
	defer guard(&err, "tile")
	f, sec, all, err := parseContainer(d, tileSections, full)
	if err != nil {
		return nil, err
	}
	r = &tile{w: f.w, h: f.h, om: int32(f.om), e0: int32(f.e0), n0: int32(f.n0), cellMM: f.cellMM, size: len(d), crcs: all}
	for _, s := range all {
		if sec[s.Tag] == nil {
			r.opt = append(r.opt, s.Section)
		}
	}
	nb := r.w * r.h
	if nb == 0 || r.w > 4096 || r.h > 4096 {
		return nil, corrupt("tile of %d x %d blocks", r.w, r.h)
	}
	p := sec["PROF"]
	uv := func() int32 { x, n := binary.Uvarint(p); p = p[n:]; return int32(x) }
	for range uv() {
		r.prof = append(r.prof, profile{uv(), uv(), uv(), [4]int32{0, uv(), uv(), uv()}})
	}
	t := sec["TABS"]
	for _, q := range []**rans.DecodeTables{&r.postT, &r.terrT, &r.objT} {
		if *q, t, err = rans.ReadTables(t); err != nil {
			return nil, corrupt("%v", err)
		}
	}
	if r.src, err = parseSources(sec["SRCE"], nb, r.w); err != nil {
		return nil, err
	}
	r.ord = orderFor(r.w, r.h)
	if r.pyramid = sec["INDX"]; len(r.pyramid) != nb*pyramidEntry {
		return nil, corrupt("pyramid is %d bytes", len(r.pyramid))
	}
	r.w256, r.w1024 = (r.w+3)/4, (r.w+15)/16
	r.max256, r.max1024 = make([]int32, r.w256*((r.h+3)/4)), make([]int32, r.w1024*((r.h+15)/16))
	for _, l := range [][]int32{r.max256, r.max1024} {
		for i := range l {
			l[i] = -1 << 30
		}
	}
	for k := range nb {
		e := r.maxCell(k)
		m := e.mx + max(0, 64*e.gx) + max(0, 64*e.gy)
		a, b := &r.max256[k/r.w/4*r.w256+k%r.w/4], &r.max1024[k/r.w/16*r.w1024+k%r.w/16]
		*a, *b = max(*a, m), max(*b, m)
	}
	r.nx, r.ny = r.w*8+1, r.h*8+1
	r.ntx = (r.nx + postChunk - 1) / postChunk
	nt := r.ntx * ((r.ny + postChunk - 1) / postChunk)
	if r.postO, r.postD, err = directory(sec["NODE"], nt); err != nil {
		return nil, err
	}
	if r.blkO, r.blkD, err = directory(sec["BLKS"], nb); err != nil {
		return nil, err
	}
	r.posts = make([]atomic.Pointer[[postChunk * postChunk]int16], nt)
	return r, nil
}

// directory turns the u16 lengths in front of a section into offsets.
func directory(b []byte, n int) ([]uint32, []byte, error) {
	if len(b) < 2*n {
		return nil, nil, corrupt("directory truncated")
	}
	o := make([]uint32, n+1)
	for i := range n {
		o[i+1] = o[i] + uint32(binary.LittleEndian.Uint16(b[2*i:]))
	}
	b = b[2*n:]
	if int(o[n]) != len(b) {
		return nil, nil, corrupt("directory covers %d of %d bytes", o[n], len(b))
	}
	return o, b, nil
}

type maxCell struct {
	mx, gx, gy, st int32 // cm above the trend surface, cm per cell, cm per cell, cm
	q              uint64
}

func (r *tile) maxCell(k int) maxCell {
	p := r.pyramid[int(r.ord.pos[k])*pyramidEntry:]
	p = p[:pyramidEntry]
	return maxCell{int32(int16(binary.LittleEndian.Uint16(p))) * 10, int32(int8(p[2])), int32(int8(p[3])), int32(p[4]) * 10, binary.LittleEndian.Uint64(p[5:])}
}

// postChunkAt decodes a chunk of 16 x 16 posts one time and keeps it as long as the tile is open. A tile needs 8.5 MB if all its
// chunks are in memory. It panics if the chunk is damaged. The callers change the panic into an error.
func (r *tile) postChunkAt(i int) *[postChunk * postChunk]int16 {
	if t := r.posts[i].Load(); t != nil {
		return t
	}
	var g [postChunk * postChunk]int32
	t := new([postChunk * postChunk]int16)
	var b rans.Reader
	b.Reset(r.postD[r.postO[i]:r.postO[i+1]], r.postT)
	for y := range postChunk {
		for x := range postChunk {
			p, c := predict.Median(g[:], postChunk, x, y)
			v := p + b.Next(c)
			g[y*postChunk+x], t[y*postChunk+x] = v, int16(v)
		}
	}
	if err := complete(&b, "terrain overview"); err != nil {
		panic(err)
	}
	r.posts[i].Store(t)
	return t
}

// post returns the terrain height of post (i, j) in cm. The posts are 8 m apart.
func (r *tile) post(i, j int) int32 {
	return int32(r.postChunkAt(j/postChunk*r.ntx + i/postChunk)[j%postChunk*postChunk+i%postChunk]) * postUnit
}
