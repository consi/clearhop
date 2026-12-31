package ridgeline

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// TileID is the number of a tile. The south-west corner of the tile is at (E, N) * TileSize metres.
type TileID struct{ E, N int }

func (k TileID) String() string { return fmt.Sprintf("%d/%d", k.E, k.N) }

// Path returns the file of the tile inside a store directory.
func (k TileID) Path(dir string) string {
	return filepath.Join(dir, "base", strconv.Itoa(k.E), strconv.Itoa(k.N)+".lpb")
}

// Bounds returns the area of the tile, measured between cell centres.
func (k TileID) Bounds() Bounds {
	e, n := float64(k.E*TileSize), float64(k.N*TileSize)
	return Bounds{e, n, e + TileSize - 1, n + TileSize - 1}
}

// TilesIn returns the numbers of all tiles that touch b.
func TilesIn(b Bounds) (o []TileID) {
	c := func(v float64) int { return int(math.Floor((v + .5) / TileSize)) }
	for n := c(b.MinN); n <= c(b.MaxN); n++ {
		for e := c(b.MinE); e <= c(b.MaxE); e++ {
			o = append(o, TileID{e, n})
		}
	}
	return
}

// Options limits the memory of a Store. A zero selects the default.
type Options struct {
	CacheMB  int // decoded blocks shared by all cursors; default 128, negative disables the cache. Sketches use up to half of it more
	MaxTiles int // tiles kept open while idle; default 32
}

// Store is a directory of tiles. All goroutines can use it at the same time.
type Store struct {
	dir    string
	max    int
	mu     sync.Mutex
	open   map[TileID]*handle
	tick   uint64
	closed bool
	cache  *blockCache[Block]
	sketch *blockCache[sketch]
	// blocks has the memory of blocks that left the cache and that no cursor uses. A block has 71 KB, so new memory for each one
	// takes more time than the decoder, and the garbage collector must run all the time.
	blocks  sync.Pool
	version atomic.Uint64 // number of calls of Refresh and Close
	borders *Borders
	climate *Climate
}

type handle struct {
	*tile
	id    TileID
	once  sync.Once
	ready atomic.Bool // set after a successful load
	err   error
	unmap func() error
	size  int64 // of the file, and
	time  time.Time
	refs  int
	gone  bool // evicted: unmap when the last cursor lets go
	last  uint64
}

// Open opens a store. The directory may still be empty.
func Open(dir string, o Options) (*Store, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("ridgeline: %s is not a directory", dir)
	}
	if o.CacheMB == 0 {
		o.CacheMB = 128
	}
	if o.MaxTiles <= 0 {
		o.MaxTiles = 32
	}
	s := &Store{dir: dir, max: o.MaxTiles, open: map[TileID]*handle{}}
	if o.CacheMB > 0 {
		s.blocks.New = func() any { return new(Block) }
		s.cache = newBlockCache[Block](o.CacheMB << 20)
		s.cache.keep, s.cache.drop = func(b *Block) { b.users.Add(1) }, s.letGo
		s.sketch = newBlockCache[sketch](o.CacheMB << 20 / 2)
	}
	return s, nil
}

// letGo ends one use of a block. The last user makes its memory free for another block. If a user forgets this call, the garbage
// collector gets the block.
func (s *Store) letGo(b *Block) {
	if b.users.Add(-1) == 0 {
		s.blocks.Put(b)
	}
}

// Dir returns the directory of the store.
func (s *Store) Dir() string { return s.dir }

// List returns the tiles present on disk.
func (s *Store) List() ([]TileID, error) {
	var o []TileID
	m, err := filepath.Glob(filepath.Join(s.dir, "base", "*", "*.lpb"))
	for _, p := range m {
		e, e1 := strconv.Atoi(filepath.Base(filepath.Dir(p)))
		n, e2 := strconv.Atoi(strings.TrimSuffix(filepath.Base(p), ".lpb"))
		if e1 == nil && e2 == nil {
			o = append(o, TileID{e, n})
		}
	}
	sort.Slice(o, func(i, j int) bool { return o[i].N < o[j].N || o[i].N == o[j].N && o[i].E < o[j].E })
	return o, err
}

func (s *Store) acquire(id TileID) (*handle, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	h := s.open[id]
	if h == nil {
		h = &handle{id: id}
		s.open[id] = h
	}
	h.refs++
	s.tick++
	h.last = s.tick
	s.mu.Unlock()
	h.once.Do(func() { h.load(s.dir) })
	if h.err != nil {
		if !errors.Is(h.err, ErrNoData) { // the next call tries again, because the cause can be temporary
			s.mu.Lock()
			if s.open[id] == h {
				delete(s.open, id)
			}
			s.mu.Unlock()
		}
		s.release(h)
		return nil, h.err
	}
	return h, nil
}
func (h *handle) load(dir string) {
	if i, err := os.Stat(h.id.Path(dir)); err == nil { // before the file opens, so a change at this moment is not lost
		h.size, h.time = i.Size(), i.ModTime()
	}
	d, unmap, err := MapFile(h.id.Path(dir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = ErrNoData
		}
		h.err = err
		return
	}
	r, err := parseTile(d, false)
	if err == nil && r.cellMM != 1000 {
		err = fmt.Errorf("%w: cells of %d mm", ErrVersion, r.cellMM)
	}
	if err == nil && (int(r.e0) != h.id.E*TileSize || int(r.n0) != (h.id.N+1)*TileSize-1) {
		err = corrupt("tile %v holds data for another place", h.id)
	}
	if err != nil {
		unmap()
		h.err = fmt.Errorf("tile %v: %w", h.id, err)
		return
	}
	h.tile, h.unmap = r, unmap
	h.ready.Store(true)
}

func (s *Store) release(h *handle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h.refs--
	if h.gone && h.refs == 0 {
		s.free(h)
		return
	}
	for len(s.open) > s.max {
		var v *handle
		for _, q := range s.open {
			if q.refs == 0 && (v == nil || q.last < v.last) {
				v = q
			}
		}
		if v == nil {
			return // everything is in use
		}
		s.drop(v)
	}
}

// drop removes a handle from the store. The last cursor that uses the tile releases it. The caller holds s.mu.
func (s *Store) drop(h *handle) {
	delete(s.open, h.id)
	h.gone = true
	if h.refs == 0 {
		s.free(h)
	}
}

// free removes the blocks of a tile from the cache and releases the file. No cursor uses the tile at this time, so no cursor can
// put new blocks into the cache.
func (s *Store) free(h *handle) {
	if s.cache != nil && h.ready.Load() {
		s.cache.purge(h.tile)
		s.sketch.purge(h.tile)
	}
	if h.unmap != nil {
		h.unmap()
		h.unmap = nil
	}
}

// current reports whether the tile is in memory and its file is still the same.
func (h *handle) current(dir string) bool {
	if !h.ready.Load() {
		return false
	}
	i, err := os.Stat(h.id.Path(dir))
	return err == nil && i.Size() == h.size && i.ModTime().Equal(h.time)
}

// Refresh removes the data of all files that changed from memory. The next read opens these files again and thus finds the new
// versions. The other tiles keep their blocks, because an installation changes one tile after the other. A cursor keeps the old
// version of a tile until it goes to other tiles.
func (s *Store) Refresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version.Add(1)
	s.borders, s.climate = nil, nil
	for _, h := range s.open {
		if !h.current(s.dir) {
			s.drop(h)
		}
	}
}

// Close releases the store. If a cursor still uses a tile, the tile stays in memory until the cursor closes.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.closed = true
	s.version.Add(1)
	for _, h := range s.open {
		s.drop(h)
	}
	return nil
}

// Stats shows the use of resources.
type Stats struct {
	OpenTiles    int
	CachedBlocks int
	Hits, Misses uint64
}

// Stats returns the use of resources at this time.
func (s *Store) Stats() (o Stats) {
	s.mu.Lock()
	for _, h := range s.open {
		if h.ready.Load() {
			o.OpenTiles++
		}
	}
	s.mu.Unlock()
	if s.cache != nil {
		o.Hits, o.Misses = s.cache.hits.Load(), s.cache.miss.Load()
		for i := range s.cache.sh {
			c := &s.cache.sh[i]
			c.mu.Lock()
			o.CachedBlocks += len(c.m)
			c.mu.Unlock()
		}
	}
	return
}

// blockCache keeps decoded blocks. It has 16 parts with separate locks, and it uses the CLOCK algorithm. The blocks do not
// change. When the cache removes a block, a different cursor can still read it. So the garbage collector releases the memory, or
// the functions keep and drop count the users. The cache is a user too.
type blockCache[V any] struct {
	keep, drop func(*V)
	sh         [16]cacheShard[V]
	hits, miss atomic.Uint64
}
type cacheKey struct {
	r *tile
	k int32
}
type cacheShard[V any] struct {
	mu   sync.Mutex
	m    map[cacheKey]int
	ring []cacheSlot[V]
	hand int
	cap  int
}
type cacheSlot[V any] struct {
	key  cacheKey
	b    *V
	used bool
}

func newBlockCache[V any](bytes int) *blockCache[V] {
	c := &blockCache[V]{}
	n := max(4, bytes/int(unsafe.Sizeof(*new(V)))/len(c.sh))
	for i := range c.sh {
		c.sh[i].m, c.sh[i].cap = map[cacheKey]int{}, n
	}
	return c
}
func (c *blockCache[V]) shard(k int32) *cacheShard[V] { return &c.sh[(k^k>>8)&15] }
func (c *blockCache[V]) get(r *tile, k int) *V {
	s := c.shard(int32(k))
	s.mu.Lock()
	i, ok := s.m[cacheKey{r, int32(k)}]
	var b *V
	if ok {
		s.ring[i].used = true
		if b = s.ring[i].b; c.keep != nil {
			c.keep(b)
		}
	}
	s.mu.Unlock()
	if ok {
		c.hits.Add(1)
	} else {
		c.miss.Add(1)
	}
	return b
}

// peek is get without an effect on the statistics or on the sequence of removal. The caller is a user of the block too.
func (c *blockCache[V]) peek(r *tile, k int) *V {
	s := c.shard(int32(k))
	s.mu.Lock()
	defer s.mu.Unlock()
	if i, ok := s.m[cacheKey{r, int32(k)}]; ok {
		if c.keep != nil {
			c.keep(s.ring[i].b)
		}
		return s.ring[i].b
	}
	return nil
}
func (c *blockCache[V]) put(r *tile, k int, b *V) {
	key := cacheKey{r, int32(k)}
	s := c.shard(int32(k))
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.m[key]; ok {
		return
	}
	if c.keep != nil {
		c.keep(b)
	}
	if len(s.ring) < s.cap {
		s.m[key] = len(s.ring)
		s.ring = append(s.ring, cacheSlot[V]{key, b, false})
		return
	}
	for s.ring[s.hand].used {
		s.ring[s.hand].used = false
		s.hand = (s.hand + 1) % len(s.ring)
	}
	delete(s.m, s.ring[s.hand].key)
	if c.drop != nil {
		c.drop(s.ring[s.hand].b)
	}
	s.ring[s.hand] = cacheSlot[V]{key, b, false}
	s.m[key] = s.hand
	s.hand = (s.hand + 1) % len(s.ring)
}
func (c *blockCache[V]) purge(r *tile) {
	for i := range c.sh {
		s := &c.sh[i]
		s.mu.Lock()
		keep := s.ring[:0]
		for _, q := range s.ring {
			if q.key.r != r {
				keep = append(keep, q)
			}
		}
		clear(s.ring[len(keep):])
		s.ring, s.hand = keep, 0
		clear(s.m)
		for j, q := range keep {
			s.m[q.key] = j
		}
		s.mu.Unlock()
	}
}
