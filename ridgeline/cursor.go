package ridgeline

import (
	"context"
	"errors"
	"iter"
	"math"
	"runtime"
)

// Cursor reads from a Store. It has its own work memory, so most reads do not allocate memory. Only one goroutine can use a
// cursor at a time. Close the cursor after use. If you do not, the garbage collector releases it later.
type Cursor struct {
	st      *Store
	held    *heldTiles
	cur     *Block
	own     [2]Block // used when the shared cache is off
	turn    int
	absent  [4]TileID // tiles that do not exist, so a path outside the data does not lock the store for each sample
	absents int       // number of them since the last Refresh
	version uint64    // see Store.version
	scratch [gridN * gridN]int32
	decoded int
	bandBuf [2048]*bandBuffer // decoded band blocks, see BandAt
	last    [2]lastBand       // of the land cover and of the tree density

	// The density of the last 8 x 8 m square that came from the obstacles.
	dense     float64
	denseOf   cacheKey
	denseCell int

	lastSketch *sketch
	sketchOf   cacheKey
	relief     sketch // work memory of Relief
}
type heldTiles struct {
	st   *Store
	h    [4]*handle
	used [4]uint64
	last int // index of the tile of the last call
	tick uint64
	done bool
}

func (q *heldTiles) release() {
	if q.done {
		return
	}
	q.done = true
	for i, h := range q.h {
		if h != nil {
			q.st.release(h)
			q.h[i] = nil
		}
	}
}

// Cursor returns a new cursor.
func (s *Store) Cursor() *Cursor {
	c := &Cursor{st: s, held: &heldTiles{st: s}}
	runtime.AddCleanup(c, (*heldTiles).release, c.held)
	return c
}

// Close releases the tiles held by the cursor. A second call does no harm.
func (c *Cursor) Close() error {
	c.use(nil)
	c.held.release()
	c.cur, c.lastSketch, c.denseOf, c.last = nil, nil, cacheKey{}, [2]lastBand{}
	return nil
}

// Decoded returns the number of blocks that this cursor decoded.
func (c *Cursor) Decoded() int { return c.decoded }

func (c *Cursor) tile(id TileID) (*tile, error) {
	q := c.held
	if q.done {
		return nil, ErrClosed
	}
	// Almost all calls want the tile of the call before. It is the newest one, so its age stays correct.
	if h := q.h[q.last]; h != nil && h.id == id {
		return h.tile, nil
	}
	q.tick++
	v := 0
	for i, h := range q.h {
		if h != nil && h.id == id {
			q.used[i], q.last = q.tick, i
			return h.tile, nil
		}
		if q.used[i] < q.used[v] {
			v = i
		}
	}
	if n := c.st.version.Load(); n != c.version {
		c.version, c.absents = n, 0
	}
	for i := range min(c.absents, len(c.absent)) {
		if c.absent[i] == id {
			return nil, ErrNoData
		}
	}
	h, err := c.st.acquire(id)
	if err != nil {
		if errors.Is(err, ErrNoData) {
			c.absent[c.absents%len(c.absent)] = id
			c.absents++
		}
		return nil, err
	}
	if q.h[v] != nil {
		c.st.release(q.h[v])
	}
	q.h[v], q.used[v], q.last = h, q.tick, v
	return h.tile, nil
}

// use replaces the block of the cursor. The cursor must be a user of the new one.
func (c *Cursor) use(b *Block) {
	if c.cur != nil && c.st.cache != nil {
		c.st.letGo(c.cur)
	}
	c.cur = b
}

func (c *Cursor) load(r *tile, k int) (*Block, error) {
	if b := c.cur; b != nil && b.r == r && b.k == k {
		return b, nil
	}
	if c.st.cache != nil {
		b := c.st.cache.get(r, k)
		if b == nil {
			b = c.st.blocks.Get().(*Block)
			b.users.Store(1)
			if err := r.decode(k, b, nil); err != nil {
				c.st.letGo(b)
				return nil, err
			}
			c.decoded++
			c.st.cache.put(r, k, b)
		}
		c.use(b)
		return b, nil
	}
	for i := range c.own {
		if b := &c.own[i]; b.r == r && b.k == k {
			c.cur, c.turn = b, i
			return b, nil
		}
	}
	c.turn ^= 1
	b := &c.own[c.turn]
	c.cur = nil
	if err := r.decode(k, b, nil); err != nil {
		b.r = nil
		return nil, err
	}
	c.decoded++
	c.cur = b
	return b, nil
}

// locate returns the tile, block and cell of a point.
func (c *Cursor) locate(p Point) (r *tile, k, x, y int, err error) {
	e, n := int(math.Floor(p.E+.5)), int(math.Floor(p.N+.5))
	r, err = c.tile(TileID{e >> 14, n >> 14})
	if err != nil {
		return
	}
	x, y = e-int(r.e0), int(r.n0)-n
	if x < 0 || y < 0 || x >= r.w*BlockSize || y >= r.h*BlockSize {
		return nil, 0, 0, 0, ErrNoData
	}
	return r, y/BlockSize*r.w + x/BlockSize, x % BlockSize, y % BlockSize, nil
}

// Sample is the state of one point.
type Sample struct {
	Point
	Dist    float64 // metres from the start of the path
	Terrain float64 // metres above sea level
	Surface float64 // guaranteed upper bound of ground plus obstacles, metres above sea level
	Object  float64 // height of the obstacle above the ground, metres
	Sigma   float64 // one sigma of the ground height, metres; +Inf without data
	Kind    SourceKind
}

// HasData reports whether there is a survey for the sample.
func (s Sample) HasData() bool { return s.Kind != NoData }

// At returns the sample at p. Places without data give a Sample with Kind NoData and no error.
func (c *Cursor) At(p Point) (Sample, error) {
	s := Sample{Point: p, Sigma: math.Inf(1)}
	err := c.read(&s)
	return s, err
}

// read fills a sample that has only its point and the sigma of a place without data.
func (c *Cursor) read(s *Sample) error {
	r, k, x, y, err := c.locate(s.Point)
	if err != nil {
		if errors.Is(err, ErrNoData) {
			err = nil
		}
		return err
	}
	b, err := c.load(r, k)
	if err != nil {
		return err
	}
	b.sample(s, x, y)
	return nil
}
func (b *Block) sample(s *Sample, x, y int) {
	src := b.Source(x, y)
	if s.Kind = src.Kind; src.Kind == NoData {
		return
	}
	s.Terrain, s.Surface = float64(b.Terrain(x, y))/100, float64(b.Surface(x, y))/100
	s.Object = float64(b.Obstacle(x, y)) / 100
	if s.Sigma = b.Sigma() / 100; math.IsInf(s.Sigma, 1) {
		s.Sigma = src.Sigma() / 100
	}
}

// SourceAt returns the survey that gave the heights at p.
func (c *Cursor) SourceAt(p Point) (Source, error) {
	r, k, x, y, err := c.locate(p)
	if err != nil {
		return Source{}, err
	}
	return r.src.src[r.src.id(k, x, y)], nil
}

// Profile gives the samples from a to b. The distance between them is step metres, and the last sample is always at b.
func (c *Cursor) Profile(ctx context.Context, a, b Point, step float64) iter.Seq2[Sample, error] {
	return func(yield func(Sample, error) bool) {
		if !(step > 0) {
			yield(Sample{}, errStep)
			return
		}
		d := a.Dist(b)
		n := int(math.Ceil(d/step - 1e-9))
		for i := 0; i <= n; i++ {
			if i&1023 == 0 && ctx.Err() != nil {
				yield(Sample{}, ctx.Err())
				return
			}
			s := profileSample(a, b, d, step, i)
			if err := c.read(&s); !yield(s, err) || err != nil {
				return
			}
		}
	}
}

// AppendProfile adds the samples of a profile to dst. Use the same slice again to prevent new allocations.
func (c *Cursor) AppendProfile(ctx context.Context, dst []Sample, a, b Point, step float64) ([]Sample, error) {
	if !(step > 0) {
		return dst, errStep
	}
	d := a.Dist(b)
	n := int(math.Ceil(d/step - 1e-9))
	// The samples are written in their place, because coverage reads many million of them.
	for i := 0; i <= n; i++ {
		if i&1023 == 0 && ctx.Err() != nil {
			return dst, ctx.Err()
		}
		dst = append(dst, profileSample(a, b, d, step, i))
		if err := c.read(&dst[len(dst)-1]); err != nil {
			return dst[:len(dst)-1], err
		}
	}
	return dst, nil
}

var errStep = errors.New("ridgeline: profile step must be positive")

// profileSample returns sample i of a profile of d metres without its heights.
func profileSample(a, b Point, d, step float64, i int) Sample {
	at := min(d, float64(i)*step)
	t := 0.0
	if d > 0 {
		t = at / d
	}
	return Sample{Point: a.Lerp(b, t), Dist: at, Sigma: math.Inf(1)}
}

// Blocks gives all blocks that touch bounds, in the sequence of the file. The next step of the loop writes to the same Block
// again, so copy the data that you need later. Places without a tile give no blocks.
func (c *Cursor) Blocks(ctx context.Context, bounds Bounds) iter.Seq2[*Block, error] {
	return func(yield func(*Block, error) bool) {
		b := new(Block)
		for _, id := range TilesIn(bounds) {
			r, err := c.tile(id)
			if errors.Is(err, ErrNoData) {
				continue
			}
			if err != nil {
				if !yield(nil, err) {
					return
				}
				continue
			}
			x0, x1 := int(math.Floor(bounds.MinE+.5))-int(r.e0), int(math.Floor(bounds.MaxE+.5))-int(r.e0)
			y0, y1 := int(r.n0)-int(math.Floor(bounds.MaxN+.5)), int(r.n0)-int(math.Floor(bounds.MinN+.5))
			order := r.ord.raster
			for _, k := range order {
				x, y := int(k)%r.w*BlockSize, int(k)/r.w*BlockSize
				if x > x1 || x+BlockSize <= x0 || y > y1 || y+BlockSize <= y0 {
					continue
				}
				if err := ctx.Err(); err != nil {
					yield(nil, err)
					return
				}
				// The loop body can use this cursor for other tiles, which can release this one.
				if r, err = c.tile(id); err != nil {
					yield(nil, err)
					return
				}
				if err := r.decode(int(k), b, nil); err != nil {
					if !yield(nil, err) {
						return
					}
					continue
				}
				c.decoded++
				if !yield(b, nil) {
					return
				}
			}
		}
	}
}

// Overview gives the terrain posts in bounds, one for each 8 m. It does not decode blocks, so it is a fast source for maps.
func (c *Cursor) Overview(ctx context.Context, bounds Bounds) iter.Seq2[Sample, error] {
	return func(yield func(Sample, error) bool) {
		for _, id := range TilesIn(bounds) {
			r, err := c.tile(id)
			if errors.Is(err, ErrNoData) {
				continue
			}
			if err != nil {
				yield(Sample{}, err)
				return
			}
			i0, i1 := max(0, int(math.Ceil((bounds.MinE-float64(r.e0))/postStep))), min(r.nx-2, int(math.Floor((bounds.MaxE-float64(r.e0))/postStep)))
			j0, j1 := max(0, int(math.Ceil((float64(r.n0)-bounds.MaxN)/postStep))), min(r.ny-2, int(math.Floor((float64(r.n0)-bounds.MinN)/postStep)))
			for j := j0; j <= j1; j++ {
				if err := ctx.Err(); err != nil {
					yield(Sample{}, err)
					return
				}
				for i := i0; i <= i1; i++ {
					k := j/8*r.w + i/8
					s := Sample{Point: Point{float64(r.e0) + float64(i*postStep), float64(r.n0) - float64(j*postStep)}, Sigma: math.Inf(1)}
					if s.Kind = r.src.src[r.src.id(k, i%8*8, j%8*8)].Kind; s.Kind != NoData {
						if r, err = c.tile(id); err != nil { // see Blocks
							yield(s, err)
							return
						}
						h, err := r.safePost(i, j)
						if err != nil {
							yield(s, err)
							return
						}
						s.Terrain = float64(h) / 100
						s.Surface, s.Sigma = math.NaN(), decodeSigma(r.src.errCode[k])/100
					}
					if !yield(s, nil) {
						return
					}
				}
			}
		}
	}
}
func (r *tile) safePost(i, j int) (h int32, err error) {
	defer guard(&err, "terrain node")
	return r.post(i, j), nil
}

// BlockAt returns the block that has the cell with the centre (e, n), from the shared cache if possible. It gives ErrNoData if
// the tile does not exist. The block does not change, but it stays valid only until the next call.
func (c *Cursor) BlockAt(e, n int) (*Block, error) {
	r, k, _, _, err := c.locate(Point{float64(e), float64(n)})
	if err != nil {
		return nil, err
	}
	return c.load(r, k)
}

// Void reports whether the block has no data at all.
func (b *Block) Void() bool { return b.r.void(b.k) }

// Partial reports whether some cells of the block have no data.
func (b *Block) Partial() bool { return b.r.src.errCode[b.k] == 255 }

// Band decodes the values of a band for the block, side by side from the north-west, and returns the number on one side. It gives
// ErrNoData if the tile does not have the band.
func (b *Block) Band(tag string, dst []int32) (int, error) {
	q, err := b.r.band(tag)
	if err != nil {
		return 0, err
	}
	return q.n, q.decode(b.k, dst)
}

// ErrorCode returns the terrain error of the block as in the file: one sigma is 2^(code/16) cm, and 255 = unknown.
func (b *Block) ErrorCode() uint8 { return b.r.src.errCode[b.k] }

// Extent returns the area of a tile that has data, in steps of one block. The value ok is false if the tile has no data.
func (c *Cursor) Extent(id TileID) (b Bounds, ok bool, err error) {
	r, err := c.tile(id)
	if err != nil {
		return b, false, err
	}
	x0, y0, x1, y1 := r.w, r.h, -1, -1
	for k := range r.w * r.h {
		if !r.void(k) {
			x0, y0, x1, y1 = min(x0, k%r.w), min(y0, k/r.w), max(x1, k%r.w), max(y1, k/r.w)
		}
	}
	if x1 < 0 {
		return b, false, nil
	}
	w, n := float64(r.e0), float64(r.n0)
	return Bounds{w + float64(x0*BlockSize), n - float64((y1+1)*BlockSize-1), w + float64((x1+1)*BlockSize-1), n - float64(y0*BlockSize)}, true, nil
}
