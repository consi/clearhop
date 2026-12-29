package ridgeline

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/consi/clearhop/ridgeline/internal/predict"
	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// Raster gives the source heights of a tile. Row 0 is the north row.
type Raster interface {
	// Rows writes the terrain heights and the obstacle heights above the terrain, in cm, for the rows from y0 to y1-1.
	// Several goroutines call Rows at the same time. It must always return the same data for the same rows.
	// The terrain must be -500 m or higher. The terrain plus the obstacle must be 3000 m or lower.
	Rows(ctx context.Context, y0, y1 int, ground, obstacle []int32) error
}

// Profile is the coding precision for one class of sources.
type Profile struct {
	Terrain      int // largest terrain error in cm where obstacles are lower than CoverFrom
	TerrainCover int // largest terrain error in cm under higher obstacles
	CoverFrom    int // cm
	Step2        int // obstacle rounding in cm for 2, 4 and 16 m cells
	Step4        int
	Step16       int
	Cells        CellMode
}

// CellMode selects the obstacle cell size.
type CellMode uint8

const (
	Cells2     CellMode = iota // always 2 m
	CellsMixed                 // 4 m in closed forest, 2 m elsewhere
	Cells4                     // always 4 m
	Cells16                    // always 16 m
)

// Profiles are the precisions that EncodeTile uses. The error of the worst source in a block selects one of them: less than
// 10 cm, up to 30 cm, up to 60 cm, and more.
var Profiles = [4]Profile{
	{20, 100, 100, 100, 50, 100, CellsMixed},
	{30, 100, 100, 100, 50, 100, CellsMixed},
	{50, 100, 100, 100, 100, 200, Cells4},
	{100, 100, 100, 100, 100, 200, Cells16},
}

func profileFor(sigma float64) uint8 {
	switch {
	case sigma < 10:
		return 0
	case sigma <= 30:
		return 1
	case sigma <= 60:
		return 2
	}
	return 3
}

const (
	// The pyramid stores i16 values in dm. Its limit is 32767 dm, and the slopes of a block can add 1626 dm.
	minGround, maxSurface = -50_000, 300_000 // cm
	maxObstacle           = 100_000          // cm

	obstacleMin = 40 // cm; lower obstacles are covered by the margin of Top
	sinkPasses  = 16 // sink filling passes on the 2 m grid, half as many on the 4 m grid
	sinkMargin  = 2 * sinkPasses
)

// TileSpec describes a tile to encode.
type TileSpec struct {
	ID         TileID
	Sources    []Source
	CellSource []uint8 // index into Sources for every 8 m cell, 2048 x 2048; at most two different ones per block
	Bands      []Section

	// Base and Keep splice an existing tile. A block with Keep set is copied from Base without a second loss, and its
	// CellSource entries are ignored. Use [KeepMask] to calculate Keep.
	Base []byte
	Keep []bool

	origin []*tile // used in place of Base and Keep: the tile that has the final code of each block, or nil

	w, h   int // blocks; default tileBlocks. Tests use smaller tiles.
	e0, n0 int
	prof   []Profile
	pick   []uint8
}

// KeepMask returns the blocks that a splice can copy when the blocks in changed get new data. A block shares terrain posts
// with its east, south and south-east neighbours. Thus it must be encoded again when one of them changes, and the raster must
// supply its source data. Blocks that lose all their data are an exception: they do not set posts. Put them in cleared.
func KeepMask(changed, cleared []bool) []bool { return keepMask(changed, cleared, tileBlocks) }

func keepMask(changed, cleared []bool, w int) []bool {
	keep := make([]bool, len(changed))
	hit := func(x, y int) bool { return x < w && y*w+x < len(changed) && changed[y*w+x] }
	for k := range keep {
		x, y := k%w, k/w
		keep[k] = !hit(x, y) && !hit(x+1, y) && !hit(x, y+1) && !hit(x+1, y+1) && (cleared == nil || !cleared[k])
	}
	return keep
}

// EncodeReport describes the result of EncodeTile.
type EncodeReport struct {
	Bytes, Blocks, Kept, Empty int
}

type encoder struct {
	TileSpec
	src     Raster
	W, H    int // cells
	nx      int
	ny      int
	ntx     int
	posts   []int32
	z       *sourceMap
	base    *tile
	pidx    []uint8
	mu      sync.Mutex
	mse     []float64
	pyramid []byte
	ord     *blockOrder
}

// strip is the work memory of one goroutine. It has one row of blocks and the margin that sink filling needs.
type strip struct {
	y0, y1  int // rows held
	t, o    []int32
	f       [2][]int32 // filled surfaces on the 2 m and 4 m grids
	tmp     []int32
	cov     []bool
	rec, r  [gridN * gridN]int32
	g       [1024]int32
	toks    []rans.Token
	blk     Block
	scratch [gridN * gridN]int32
}

// EncodeTile makes a tile file. It needs memory for the file and for a few rows of blocks on each processor.
func EncodeTile(ctx context.Context, spec TileSpec, src Raster) ([]byte, EncodeReport, error) {
	var rep EncodeReport
	e := &encoder{TileSpec: spec, src: src}
	if e.w == 0 {
		e.w, e.h = tileBlocks, tileBlocks
		e.e0, e.n0 = spec.ID.E*TileSize, (spec.ID.N+1)*TileSize-1
	}
	if e.prof == nil {
		e.prof = Profiles[:]
	}
	e.W, e.H = e.w*BlockSize, e.h*BlockSize
	nb := e.w * e.h
	if len(spec.CellSource) != nb*64 {
		return nil, rep, fmt.Errorf("ridgeline: CellSource has %d entries, want %d", len(spec.CellSource), nb*64)
	}
	if len(spec.Sources) == 0 || len(spec.Sources) > 254 {
		return nil, rep, errors.New("ridgeline: a tile needs 1 to 254 sources")
	}
	if spec.Base != nil {
		b, err := parseTile(spec.Base, true)
		if err != nil {
			return nil, rep, fmt.Errorf("base tile: %w", err)
		}
		if b.w != e.w || b.h != e.h || int(b.e0) != e.e0 || int(b.n0) != e.n0 || len(b.prof) != len(e.prof) || b.om != obstacleMin {
			return nil, rep, errors.New("ridgeline: base tile has a different layout")
		}
		for i, p := range e.prof {
			if b.prof[i] != p.coded() {
				return nil, rep, errors.New("ridgeline: base tile uses different precision profiles")
			}
		}
		if len(spec.Keep) != nb {
			return nil, rep, errors.New("ridgeline: Keep must cover every block")
		}
		e.base = b
	}
	e.ord = orderFor(e.w, e.h)
	e.mse = make([]float64, nb)
	e.pyramid = make([]byte, nb*pyramidEntry)
	if err := e.sources(); err != nil {
		return nil, rep, err
	}
	if err := e.makePosts(ctx); err != nil {
		return nil, rep, err
	}
	// The first pass counts the symbols, and the second pass writes them. This needs less memory than to keep all symbols.
	var ht, ho rans.Histogram
	err := e.rows(ctx, func(s *strip, by int) error {
		var a, b rans.Histogram
		for bx := range e.w {
			if _, err := e.block(s, bx, by, false); err != nil {
				return err
			}
			a.Add(s.toks, 0)
			b.Add(s.toks, rans.Contexts)
		}
		e.mu.Lock()
		ht.Merge(&a)
		ho.Merge(&b)
		e.mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, rep, err
	}
	tt, to := ht.Tables(), ho.Tables()
	bl := make([][]byte, nb)
	err = e.rows(ctx, func(s *strip, by int) error {
		var arena []byte
		for bx := range e.w {
			fl, err := e.block(s, bx, by, true)
			if err != nil {
				return err
			}
			a := len(arena)
			arena = rans.Append(append(arena, fl), s.toks, tt, to)
			if len(arena)-a > math.MaxUint16 {
				return fmt.Errorf("ridgeline: block %d,%d does not fit 64 kB", bx, by)
			}
			bl[by*e.w+bx] = arena[a:len(arena):len(arena)]
		}
		return nil
	})
	if err != nil {
		return nil, rep, err
	}
	for k := range nb {
		if e.kept(k) {
			rep.Kept++
			e.z.errCode[k] = e.from(k).src.errCode[k]
			continue
		}
		if len(bl[k]) == 1 {
			rep.Empty++
		}
		if s := e.blockSigma(k); math.IsInf(s, 1) {
			e.z.errCode[k] = 255
		} else {
			e.z.errCode[k] = encodeSigma(math.Sqrt(s*s + e.mse[k]))
		}
	}
	postSec, postTab := e.postSection()
	sec := []Section{{"PROF", e.profSection()}, {"TABS", append(append(postTab, tt.AppendTo(nil)...), to.AppendTo(nil)...)}, {"SRCE", e.z.bytes(e.w)}, {"INDX", e.pyramid}, {"NODE", postSec}}
	var dir, dat []byte
	for _, k := range e.ord.raster {
		dir = binary.LittleEndian.AppendUint16(dir, uint16(len(bl[k])))
		dat = append(dat, bl[k]...)
	}
	sec = append(append(sec, Section{"BLKS", append(dir, dat...)}), spec.Bands...)
	o := buildContainer(header{e.w, e.h, obstacleMin, e.e0, e.n0, 1000}, sec)
	rep.Bytes, rep.Blocks = len(o), nb
	return o, rep, nil
}

func (p Profile) coded() profile {
	return profile{int32(p.Terrain), int32(p.TerrainCover), int32(p.CoverFrom), [4]int32{0, int32(p.Step2), int32(p.Step4), int32(p.Step16)}}
}
func (e *encoder) profSection() []byte {
	o := binary.AppendUvarint(nil, uint64(len(e.prof)))
	for _, p := range e.prof {
		c := p.coded()
		for _, x := range []int32{c.e, c.eo, c.ot, c.oq[1], c.oq[2], c.oq[3]} {
			o = binary.AppendUvarint(o, uint64(x))
		}
	}
	return o
}
func (e *encoder) kept(k int) bool { return e.from(k) != nil }

// from returns the tile that block k comes from without a new encoding, or nil.
func (e *encoder) from(k int) *tile {
	if e.origin != nil {
		return e.origin[k]
	}
	if e.base != nil && e.Keep[k] {
		return e.base
	}
	return nil
}
func (e *encoder) splice() bool { return e.base != nil || e.origin != nil }

// sources makes the source map and selects a precision profile for each block.
func (e *encoder) sources() error {
	nb := e.w * e.h
	z := &sourceMap{src: append([]Source{}, e.Sources...), a: make([]uint8, nb), b: make([]uint8, nb), mask: map[int]uint64{}, errCode: make([]uint8, nb)}
	type key struct {
		t *tile
		i uint8
	}
	remap := map[key]uint8{}
	id := func(t *tile, i uint8) (uint8, error) {
		if j, ok := remap[key{t, i}]; ok {
			return j, nil
		}
		s := t.src.src[i]
		for j, q := range z.src {
			if q == s {
				remap[key{t, i}] = uint8(j)
				return uint8(j), nil
			}
		}
		if len(z.src) == 254 {
			return 0, errors.New("ridgeline: more than 254 sources in one tile")
		}
		z.src = append(z.src, s)
		remap[key{t, i}] = uint8(len(z.src) - 1)
		return remap[key{t, i}], nil
	}
	e.pidx = make([]uint8, nb)
	for k := range nb {
		if t := e.from(k); t != nil {
			var err error
			if z.a[k], err = id(t, t.src.a[k]); err != nil {
				return err
			}
			if z.b[k] = noSecond; t.src.b[k] != noSecond {
				if z.b[k], err = id(t, t.src.b[k]); err != nil {
					return err
				}
				z.mask[k] = t.src.mask[k]
			}
			continue
		}
		var n [256]int
		cell := func(i int) uint8 { return e.CellSource[(k/e.w*8+i/8)*e.w*8+k%e.w*8+i%8] }
		for i := range 64 {
			n[cell(i)]++
		}
		a, b := 0, noSecond
		for i := range n {
			if n[i] > n[a] {
				a = i
			}
		}
		for i := range n {
			if i != a && n[i] > 0 {
				if b != noSecond {
					return fmt.Errorf("ridgeline: block %d has more than two sources", k)
				}
				b = i
			}
		}
		if a >= len(e.Sources) || b != noSecond && b >= len(e.Sources) {
			return fmt.Errorf("ridgeline: block %d uses an undeclared source", k)
		}
		z.a[k], z.b[k] = uint8(a), uint8(b)
		s := 0.0
		for i := range 64 {
			c := cell(i)
			if int(c) == b {
				z.mask[k] |= 1 << i
			}
		}
		for _, i := range []int{a, b} {
			if i != noSecond && e.Sources[i].Kind != NoData {
				s = math.Max(s, e.Sources[i].Sigma())
			}
		}
		if s == 0 && e.Sources[a].Kind == NoData {
			s = 100
		}
		e.pidx[k] = profileFor(s)
	}
	if e.pick != nil {
		e.pidx = e.pick
	}
	e.z = z
	return nil
}

// empty reports whether block k has no data at all.
func (e *encoder) empty(k int) bool {
	return e.z.src[e.z.a[k]].Kind == NoData && e.z.b[k] == noSecond
}
func (e *encoder) blockSigma(k int) float64 {
	s := e.z.src[e.z.a[k]].Sigma()
	if b := e.z.b[k]; b != noSecond {
		s = math.Max(s, e.z.src[b].Sigma())
	}
	return s
}

// rows calls f for each row of blocks, on several goroutines.
func (e *encoder) rows(ctx context.Context, f func(s *strip, by int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	ch := make(chan int)
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), 8, e.h) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := (BlockSize + 2*sinkMargin) * e.W
			s := &strip{t: make([]int32, n), o: make([]int32, n), tmp: make([]int32, n/4), cov: make([]bool, n/4)}
			s.f[0], s.f[1] = make([]int32, n/4), make([]int32, n/16)
			for by := range ch {
				if err := e.load(ctx, s, by); err != nil {
					cancel(err)
					return
				}
				if err := f(s, by); err != nil {
					cancel(err)
					return
				}
			}
		}()
	}
loop:
	for by := range e.h {
		select {
		case ch <- by:
		case <-ctx.Done():
			break loop
		}
	}
	close(ch)
	wg.Wait()
	return context.Cause(ctx)
}

func (e *encoder) load(ctx context.Context, s *strip, by int) error {
	if e.splice() { // rows of nothing but kept blocks need no source data
		all := true
		for bx := range e.w {
			all = all && e.kept(by*e.w+bx)
		}
		if all {
			return ctx.Err()
		}
	}
	s.y0, s.y1 = max(0, by*BlockSize-sinkMargin), min(e.H, (by+1)*BlockSize+sinkMargin)
	n := (s.y1 - s.y0) * e.W
	if err := e.src.Rows(ctx, s.y0, s.y1, s.t[:n], s.o[:n]); err != nil {
		return err
	}
	for i, t := range s.t[:n] {
		if o := s.o[i]; t < minGround || o < 0 || o > maxObstacle || t > maxSurface-o {
			return fmt.Errorf("ridgeline: row %d column %d: ground %d cm with a %d cm obstacle is out of range", s.y0+i/e.W, i%e.W, t, o)
		}
	}
	if e.origin != nil { // a post from a neighbour can be too low for this block, so an obstacle must fill the difference
		for y := (s.y0 + postStep - 1) / postStep * postStep; y < s.y1; y += postStep {
			for x := 0; x < e.W; x += postStep {
				if i := (y-s.y0)*e.W + x; e.posts[y/postStep*e.nx+x/postStep]*postUnit < s.t[i]-int32(e.prof[0].Terrain) {
					s.o[i] = max(s.o[i], obstacleMin)
				}
			}
		}
	}
	e.fillSinks(s, 0, 2, sinkPasses)
	e.fillSinks(s, 1, 4, sinkPasses/2)
	return ctx.Err()
}

// fillSinks calculates a surface without the sinks between tree crowns. It raises a cell to the lowest mean of two opposite
// neighbours. A straight ray above the neighbours is always above that level. Thus the encoder can use each height up to it.
func (e *encoder) fillSinks(s *strip, i, sz, steps int) {
	W, H := e.W/sz, (s.y1-s.y0)/sz
	f, g, cov := s.f[i][:W*H], s.tmp[:W*H], s.cov[:W*H]
	for j := range f {
		f[j], cov[j] = math.MinInt32, false
	}
	for y := range s.y1 - s.y0 {
		t, o := s.t[y*e.W:(y+1)*e.W], s.o[y*e.W:(y+1)*e.W]
		q := y / sz * W
		for x := range t {
			c := q + x/sz
			f[c] = max(f[c], t[x]+o[x])
			cov[c] = cov[c] || o[x] >= obstacleMin
		}
	}
	for range steps {
		copy(g, f)
		for y := 1; y < H-1; y++ {
			for x := 1; x < W-1; x++ {
				if c := y*W + x; cov[c] {
					f[c] = max(g[c], min(g[c-1]+g[c+1], g[c-W]+g[c+W], g[c-W-1]+g[c+W+1], g[c-W+1]+g[c+W-1])/2)
				}
			}
		}
	}
}

// makePosts samples the terrain at the 8 m posts. Posts that a kept block uses keep their old values.
// Blocks between kept and changed blocks have the same source data as before, so the old values are correct for them.
func (e *encoder) makePosts(ctx context.Context) error {
	e.nx, e.ny = e.w*8+1, e.h*8+1
	e.ntx = (e.nx + postChunk - 1) / postChunk
	e.posts = make([]int32, e.nx*e.ny)
	lim := int32(e.prof[0].Terrain)
	var raw []int32 // source height at each node
	if e.splice() {
		raw = make([]int32, len(e.posts))
	}
	err := e.rowsPlain(ctx, func(t []int32, y0, y1, j0, j1 int) {
		for j := j0; j < j1; j++ {
			y := min(j*postStep, e.H-1)
			for i := range e.nx {
				x := min(i*postStep, e.W-1)
				at := func(x, y int) int32 { return t[(y-y0)*e.W+x] }
				v := at(x, y)
				m := v
				if x >= 1 && y >= 1 && x < e.W-1 && y < e.H-1 {
					m = 0
					for b := -1; b <= 1; b++ {
						for a := -1; a <= 1; a++ {
							m += at(x+a, y+b)
						}
					}
					m /= 9
				}
				q := int32(math.Round(float64(m) / postUnit))
				if rans.Abs(q*postUnit-v) > lim {
					q = int32(math.Round(float64(v) / postUnit))
				}
				e.posts[j*e.nx+i] = q
				if raw != nil {
					raw[j*e.nx+i] = v
				}
			}
		}
	})
	if err != nil || !e.splice() {
		return err
	}
	for k := range e.w * e.h {
		if t := e.from(k); t != nil {
			for j := k / e.w * 8; j <= k/e.w*8+8; j++ {
				for i := k % e.w * 8; i <= k%e.w*8+8; i++ {
					h, err := t.safePost(i, j)
					if err != nil {
						return err
					}
					own := min(j/8, e.h-1)*e.w + min(i/8, e.w-1) // nodes have no residual, so the owner must accept the old value
					if e.origin == nil && !e.kept(own) && !e.empty(own) && rans.Abs(h-raw[j*e.nx+i]) > lim {
						return fmt.Errorf("ridgeline: block %d changes, but Keep is set for block %d that uses its terrain nodes", own, k)
					}
					e.posts[j*e.nx+i] = h / postUnit
				}
			}
		}
	}
	return nil
}

// rowsPlain reads the terrain for the rows of posts from j0 to j1-1 of each row of blocks.
func (e *encoder) rowsPlain(ctx context.Context, f func(t []int32, y0, y1, j0, j1 int)) error {
	var wg sync.WaitGroup
	errs := make([]error, min(runtime.GOMAXPROCS(0), 8, e.h))
	for g := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t, o := make([]int32, (BlockSize+2)*e.W), make([]int32, (BlockSize+2)*e.W)
			for by := g; by < e.h && errs[g] == nil; by += len(errs) {
				y0, y1 := max(0, by*BlockSize-1), min(e.H, (by+1)*BlockSize+1)
				n := (y1 - y0) * e.W
				if errs[g] = e.src.Rows(ctx, y0, y1, t[:n], o[:n]); errs[g] != nil {
					return
				}
				j1 := by*8 + 8
				if by == e.h-1 {
					j1++
				}
				f(t[:n], y0, y1, by*8, j1)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (e *encoder) postSection() (sec, tab []byte) {
	nt := e.ntx * ((e.ny + postChunk - 1) / postChunk)
	toks := make([][]rans.Token, nt)
	var h rans.Histogram
	g := make([]int32, postChunk*postChunk)
	for i := range toks {
		for y := range postChunk {
			for x := range postChunk {
				g[y*postChunk+x] = e.posts[min(i/e.ntx*postChunk+y, e.ny-1)*e.nx+min(i%e.ntx*postChunk+x, e.nx-1)]
				p, c := predict.Median(g, postChunk, x, y)
				toks[i] = append(toks[i], rans.Token{Value: g[y*postChunk+x] - p, Ctx: uint8(c)})
			}
		}
		h.Add(toks[i], 0)
	}
	t := h.Tables()
	var d []byte
	for _, q := range toks {
		b := rans.Append(nil, q, t, nil)
		sec = binary.LittleEndian.AppendUint16(sec, uint16(len(b)))
		d = append(d, b...)
	}
	return append(sec, d...), t.AppendTo(nil)
}

// block writes the values of one block to s.toks and returns the block header.
func (e *encoder) block(s *strip, bx, by int, final bool) (byte, error) {
	k := by*e.w + bx
	s.toks = s.toks[:0]
	if t := e.from(k); t != nil {
		if err := t.decode(k, &s.blk, &s.toks, &s.scratch); err != nil {
			return 0, fmt.Errorf("base block %d: %w", k, err)
		}
		copy(e.pyramid[int(e.ord.pos[k])*pyramidEntry:][:pyramidEntry], t.pyramid[int(t.ord.pos[k])*pyramidEntry:])
		return t.blkD[t.blkO[t.ord.pos[k]]], nil
	}
	pi := e.pidx[k]
	pr, mode := e.prof[pi].coded(), e.prof[pi].Cells
	rec, r := s.rec[:], s.r[:]
	const n = BlockSize / postStep
	for j := 0; j <= n; j++ {
		for i := 0; i <= n; i++ {
			rec[j*postStep*gridN+i*postStep] = e.posts[(by*n+j)*e.nx+bx*n+i] * postUnit
		}
	}
	interpolateEdges(rec)
	clear(r)
	org := (by*BlockSize-s.y0)*e.W + bx*BlockSize
	q := 2*pr.e + 1
	fl := pi << 6
	for st, lv := postStep/2, 3; st >= 1; st, lv = st>>1, lv-1 {
		a := len(s.toks)
		nz := false
		put := func(x, y int, p, ctx int32) {
			i, j := y*gridN+x, org+y*e.W+x
			d := s.t[j] - p
			tol := pr.e
			if e.origin != nil && e.empty(k) { // the heights are only filler, so the posts are sufficient
				tol = math.MaxInt32
			}
			if s.o[j] >= pr.ot {
				tol = max(pr.eo, pr.e)
			}
			z := int32(0)
			if d > tol {
				z = (d + pr.e) / q
			} else if -d > tol {
				z = -((-d + pr.e) / q)
			}
			rec[i], r[i] = p+z*q, z
			nz = nz || z != 0
			s.toks = append(s.toks, rans.Token{Value: z, Ctx: uint8(lv*4) + uint8(min(3, ctx))})
		}
		for y := 0; y < BlockSize; y += 2 * st {
			for x := st; x < BlockSize; x += 2 * st {
				i := y*gridN + x
				put(x, y, interp(rec, i, x, st, 1), rans.Abs(r[i-st])+rans.Abs(r[i+st]))
			}
		}
		for y := st; y < BlockSize; y += 2 * st {
			for x := 0; x < BlockSize; x += 2 * st {
				i := y*gridN + x
				put(x, y, interp(rec, i, y, st, gridN), rans.Abs(r[i-st*gridN])+rans.Abs(r[i+st*gridN]))
			}
			for x := st; x < BlockSize; x += 2 * st {
				i := y*gridN + x
				p := interp(rec, i, y, st, gridN)
				p2 := p
				if x+st < BlockSize {
					p2 = interp(rec, i, x, st, 1)
				}
				put(x, y, (p+p2)>>1, max(rans.Abs(r[i-st*gridN])+rans.Abs(r[i+st*gridN]), rans.Abs(r[i-st])+rans.Abs(r[i+st])))
			}
		}
		if nz {
			fl |= 1 << lv
		} else {
			s.toks = s.toks[:a]
		}
	}
	m := e.obstacles(s, org, bx, by, &pr, mode)
	fl |= byte(m) << 4
	if final {
		e.finish(s, org, k, m, &pr)
	}
	return fl, nil
}

// pool takes the highest obstacle of each cell above the coded terrain, rounded up. Cells with an obstacle also cover the low
// growth inside them, otherwise the guarantee of Block.Surface would break.
func (e *encoder) pool(s *strip, org, m int, oq int32) bool {
	h := objShift[m]
	n := BlockSize >> h
	g := s.g[:n*n]
	clear(g)
	any := false
	for ps := range 2 {
		for y := range BlockSize {
			for x := range BlockSize {
				j, c := org+y*e.W+x, (y>>h)*n+x>>h
				if (ps == 0) != (s.o[j] >= obstacleMin) || ps == 1 && g[c] == 0 {
					continue
				}
				g[c] = max(g[c], (s.t[j]+s.o[j]-s.rec[y*gridN+x]+oq-1)/oq)
				any = any || g[c] > 0
			}
		}
	}
	return any
}
func (e *encoder) obstacles(s *strip, org, bx, by int, pr *profile, mode CellMode) int {
	m := 1
	if !e.pool(s, org, 1, pr.oq[1]) {
		return 0
	}
	switch mode {
	case Cells4:
		m = 2
	case Cells16:
		m = 3
	case CellsMixed:
		low := 0
		for _, h := range s.g {
			if h*pr.oq[1] < 400 {
				low++
			}
		}
		if low*6 < len(s.g) {
			m = 2
		}
	}
	if m > 1 {
		e.pool(s, org, m, pr.oq[m])
	}
	sh, oq := objShift[m], pr.oq[m]
	n := BlockSize >> sh
	g := s.g[:n*n]
	for y := range n {
		for x := range n {
			i := y*n + x
			p, c := objPred(g, n, x, y)
			if m < 3 && g[i] > 0 && p > g[i] {
				mx := int32(math.MinInt32)
				for b := y << sh; b < (y+1)<<sh; b++ {
					for a := x << sh; a < (x+1)<<sh; a++ {
						mx = max(mx, s.rec[b*gridN+a])
					}
				}
				top := s.f[m-1][((by*BlockSize-s.y0)>>sh+y)*(e.W>>sh)+bx*n+x]
				g[i] = max(g[i], min(p, (top-mx+oq-1)/oq))
			}
			s.toks = append(s.toks, rans.Token{Value: g[i] - p, Ctx: uint8(rans.Contexts + c)})
		}
	}
	return m
}

func ceilDiv(a, b int32) int32 { return int32(math.Ceil(float64(a) / float64(b))) }

// finish stores the coding error and the pyramid entry of a block.
func (e *encoder) finish(s *strip, org, k, m int, pr *profile) {
	var tops [BlockSize * BlockSize]int32
	sh := objShift[m]
	var mse float64
	for y := range BlockSize {
		for x := range BlockSize {
			t := s.rec[y*gridN+x]
			d := float64(t - s.t[org+y*e.W+x])
			mse += d * d / (BlockSize * BlockSize)
			u := t + pr.e + obstacleMin
			if m > 0 {
				if h := s.g[(y>>sh)*(BlockSize>>sh)+x>>sh]; h > 0 {
					u = t + h*pr.oq[m]
				}
			}
			tops[y*BlockSize+x] = u
		}
	}
	e.mse[k] = mse
	putPyramid(e.pyramid[int(e.ord.pos[k])*pyramidEntry:], &tops)
}

// putPyramid writes the pyramid entry for the surface of a block, in cm.
func putPyramid(dst []byte, tops *[BlockSize * BlockSize]int32) {
	var sx, sy, nn float64
	for i, u := range tops {
		fx, fy := float64(i%BlockSize)-31.5, float64(i/BlockSize)-31.5
		sx += float64(u) * fx
		sy += float64(u) * fy
		nn += fx * fx
	}
	slope := func(v float64) int32 { return int32(math.Max(-127, math.Min(127, math.Round(v/nn)))) }
	gx, gy := slope(sx), slope(sy)
	var c [16]int32
	for i := range c {
		c[i] = math.MinInt32
	}
	for y := range int32(BlockSize) {
		for x := range int32(BlockSize) {
			h := tops[y*BlockSize+x] - min(gx*x, gx*(x+1)) - min(gy*y, gy*(y+1))
			i := y/16*4 + x/16
			c[i] = max(c[i], ceilDiv(h, 10))
		}
	}
	mx, mn := c[0], c[0]
	for _, h := range c {
		mx, mn = max(mx, h), min(mn, h)
	}
	st := max(1, min(255, (mx-mn+14)/15))
	p := dst[:0]
	p = binary.LittleEndian.AppendUint16(p, uint16(int16(mx)))
	p = append(p, byte(int8(gx)), byte(int8(gy)), byte(st))
	bits := uint64(0)
	for i, h := range c {
		bits |= uint64(min(15, (mx-h)/st)) << (4 * i)
	}
	binary.LittleEndian.AppendUint64(p, bits)
}

// WriteTile writes a tile file to a store directory. A reader sees the old file or the new file, but never a part.
func WriteTile(dir string, id TileID, data []byte) error {
	return WriteFileAtomic(id.Path(dir), data)
}

// WriteFileAtomic writes a temporary file and then gives it the final name.
func WriteFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = bytes.NewReader(data).WriteTo(f)
	err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
