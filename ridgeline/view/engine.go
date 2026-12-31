package view

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/consi/clearhop/ridgeline"
)

// Options limits the memory of an Engine. A zero selects the default.
type Options struct {
	CacheMB int                           // encoded tiles; default 64
	Dir     string                        // directory of the overviews; necessary
	Report  func(format string, a ...any) // gets problems that do not stop the work
}

// Engine makes view tiles. All goroutines can use it at the same time.
type Engine struct {
	st   *ridgeline.Store
	o    Options
	room chan struct{}

	mu      sync.Mutex
	cursors *sync.Pool // a cursor can keep an old version of a tile, so each version of the store has its own pool
	version string
	bounds  *ridgeline.Bounds // of the data
	tiles   map[ridgeline.TileID]stamp
	epoch   int
	cache   map[Key]*list.Element
	order   *list.List // of *entry, new entries in front
	bytes   int
	flights map[Key]*flight
	ready   map[ridgeline.TileID]*overview // the coarse levels, or nil if the tile is damaged
	fine    map[fineKey]*fineLevel         // the fine levels in use
	fineAt  int                            // time of the last use, and
	fineMem int                            // the bytes of all fine levels
	loads   map[ridgeline.TileID]*load     // files that a reader loads now
	urgent  []ridgeline.TileID
	packed  map[ridgeline.TileID]bool   // the pack exists, or it is not possible to make it
	packOf  map[ridgeline.TileID]around // the data in the file of the pack, if this engine made or examined it
	wake    chan struct{}
	watch   map[chan struct{}]bool
	reliefs []*relief // the last one in use at the end
	homes   map[ridgeline.TileID][]Homes
}

// relief is the relief of a tile that is in memory, or that a reader loads now.
type relief struct {
	id   ridgeline.TileID
	once sync.Once
	r    *ridgeline.Relief
	lost bool // it was not possible to load it, so the next Refresh forgets it. The lock of the engine protects this
}
type entry struct {
	key  Key
	tile *Tile
}
type flight struct {
	done chan struct{}
	tile *Tile
	err  error
}
type fineKey struct {
	id    ridgeline.TileID
	level int
}
type fineLevel struct {
	l    *layer
	used int
}

// load is the file of an overview that one reader loads for all.
type load struct {
	once sync.Once
	o    *overview
	err  error
}

// mostFine is the memory for the fine levels in bytes. A tile has 1.4 MB at level 5, 0.4 MB at level 6 and 0.1 MB at level 7. A
// screen shows few store tiles at level 5 and more than 100 at level 7, so each level stays or goes separately.
const mostFine = 42 << 20

// mostReliefs is the number of reliefs in memory, 1.3 MB each. A circle with a radius of 50 km needs up to 50 of them. A circle of
// 250 km has 750 tiles, but the workers go through it in lines from the centre, so they need only a part at the same time.
const mostReliefs = 150

// New returns an engine for a store. Run must run at the same time to make the overviews.
func New(st *ridgeline.Store, o Options) (*Engine, error) {
	if o.CacheMB == 0 {
		o.CacheMB = 64
	}
	if o.Dir == "" {
		return nil, errors.New("view: no directory for the overviews")
	}
	if o.Report == nil {
		o.Report = func(string, ...any) {}
	}
	e := &Engine{st: st, o: o, room: make(chan struct{}, runtime.GOMAXPROCS(0)), wake: make(chan struct{}, 1), watch: map[chan struct{}]bool{}, cache: map[Key]*list.Element{}, order: list.New(), fine: map[fineKey]*fineLevel{}, packOf: map[ridgeline.TileID]around{}, homes: map[ridgeline.TileID][]Homes{}}
	_, err := e.Refresh()
	return e, err
}

// Refresh looks for changes in the store. It reports whether there is new data.
func (e *Engine) Refresh() (bool, error) {
	ids, err := e.st.List()
	if err != nil {
		return false, err
	}
	tiles, h := map[ridgeline.TileID]stamp{}, fnv.New64a()
	fmt.Fprintln(h, overviewMagic, packMagic) // the browsers must not keep tiles from overviews of another format
	for _, id := range ids {
		i, err := os.Stat(id.Path(e.st.Dir()))
		if err != nil {
			continue // removed at this moment
		}
		s := stamp{i.Size(), i.ModTime().UnixNano()}
		tiles[id] = s
		fmt.Fprintln(h, id, s)
	}
	v := fmt.Sprintf("%016x", h.Sum64())
	e.mu.Lock()
	same := v == e.version
	e.mu.Unlock()
	if same {
		return false, nil
	}
	bounds, err := extent(e.st.Dir(), tiles)
	if err != nil {
		e.o.Report("%v", err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.bounds = bounds
	ready := map[ridgeline.TileID]*overview{}
	for id, o := range e.ready {
		if s, ok := tiles[id]; ok && s == e.tiles[id] {
			ready[id] = o
		}
	}
	// An installation changes one tile after the other, so everything that comes from the other tiles stays in memory.
	changed := func(id ridgeline.TileID) bool { return tiles[id] != e.tiles[id] }
	for k := range e.cache {
		if slices.ContainsFunc(ridgeline.TilesIn(k.source()), changed) {
			e.drop(k)
		}
	}
	for k := range e.fine {
		if changed(k.id) {
			e.forget(k)
		}
	}
	maps.DeleteFunc(e.homes, func(id ridgeline.TileID, _ []Homes) bool { return changed(id) })
	e.reliefs = slices.DeleteFunc(e.reliefs, func(x *relief) bool { return x.lost || changed(x.id) })
	e.version, e.tiles, e.ready = v, tiles, ready
	e.epoch++
	e.urgent, e.loads = nil, map[ridgeline.TileID]*load{}
	e.packed = map[ridgeline.TileID]bool{}
	e.flights = map[Key]*flight{}
	e.st.Refresh()
	e.cursors = &sync.Pool{New: func() any { return e.st.Cursor() }}
	e.notify()
	return true, nil
}

// Notify tells the watchers about a change that is not in the tiles.
func (e *Engine) Notify() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.notify()
}

// notify wakes the builder and the watchers. The caller holds e.mu.
func (e *Engine) notify() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
	for c := range e.watch {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// Watch returns a channel that gets a value after each change of State, and a function that stops it.
func (e *Engine) Watch() (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.watch[c] = true
	return c, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.watch, c)
	}
}

// State returns an identifier of the data in the store, the number of store tiles, and the number of those with an overview.
func (e *Engine) State() (version string, tiles, ready int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.version, len(e.tiles), len(e.ready)
}

// extent calculates the area with data. Only the outermost tiles on the four sides can change it, so it opens few files.
func extent(dir string, tiles map[ridgeline.TileID]stamp) (*ridgeline.Bounds, error) {
	st, err := ridgeline.Open(dir, ridgeline.Options{CacheMB: -1, MaxTiles: 1})
	if err != nil {
		return nil, err
	}
	defer st.Close()
	cur := st.Cursor()
	defer cur.Close()
	left := maps.Clone(tiles)
	var o *ridgeline.Bounds
	for len(left) > 0 {
		var all *ridgeline.Bounds
		for id := range left {
			b := id.Bounds()
			if all != nil {
				b = b.Union(*all)
			}
			all = &b
		}
		if o != nil && o.Union(*all) == *o {
			break
		}
		for id := range left {
			b := id.Bounds()
			if b.MinE != all.MinE && b.MinN != all.MinN && b.MaxE != all.MaxE && b.MaxN != all.MaxN {
				continue
			}
			delete(left, id)
			x, ok, e := cur.Extent(id)
			if e != nil {
				err = e // the other tiles still give a useful area
			}
			if ok {
				if o != nil {
					x = x.Union(*o)
				}
				o = &x
			}
		}
	}
	return o, err
}

// Bounds returns the area with data, and false if the store is empty.
func (e *Engine) Bounds() (b ridgeline.Bounds, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.bounds == nil {
		return b, false
	}
	return *e.bounds, true
}

// Run makes the missing overviews until the context ends. The tiles that a reader waits for come first.
func (e *Engine) Run(ctx context.Context) error {
	// A store of its own keeps the memory small: few open tiles and no blocks.
	st, err := ridgeline.Open(e.st.Dir(), ridgeline.Options{CacheMB: -1, MaxTiles: 4})
	if err != nil {
		return err
	}
	defer st.Close()
	var later []readyCells // of the last overviews. Their packs need only the blocks around the tiles
	last := -1
	for {
		// The store remembers files, and also that a file does not exist. So it must forget them after each change of the data.
		e.mu.Lock()
		now := e.epoch
		e.mu.Unlock()
		if now != last {
			st.Refresh()
			last = now
		}
		id, s, epoch, ok := e.next()
		if ok && epoch != last {
			continue
		}
		if !ok {
			if id, epoch, ok := e.missingPack(); ok {
				if epoch == last { // or the store has old files
					if err := e.nextPack(ctx, st, id, epoch, nil); err != nil {
						return err
					}
				}
				continue
			}
			select {
			case <-e.wake:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		l, fine, err := e.prepare(ctx, st, id, s)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var o *overview
		if err != nil {
			e.o.Report("overview of tile %v: %v", id, err)
		} else {
			o = l.levels()
		}
		e.mu.Lock()
		if e.epoch == epoch {
			e.ready[id] = nil
			if o != nil {
				e.keep(id, o, overviewLevel)
				small := *o
				for i := range coarseLevel - overviewLevel {
					small[i] = nil
				}
				e.ready[id] = &small
			}
			e.notify()
		}
		e.mu.Unlock()
		if err == nil && fine != nil {
			if later = append(later, readyCells{epoch, fine}); len(later) > mostLater {
				later = slices.Delete(later, 0, 1)
			}
		}
		for len(later) > 0 && !e.waited() {
			if err := e.nextPack(ctx, st, later[0].fine.id, later[0].epoch, later[0].fine); err != nil {
				return err
			}
			later = slices.Delete(later, 0, 1)
		}
	}
}

// readyCells are the cells for a pack that waits, because a reader needs other overviews first.
type readyCells struct {
	epoch int
	fine  *packCells
}

const mostLater = 4 // 8 MB each. The other packs come from the blocks

// waited reports whether a reader waits for an overview.
func (e *Engine) waited() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.ContainsFunc(e.urgent, func(id ridgeline.TileID) bool {
		_, done := e.ready[id]
		return !done
	})
}

// prepare loads or makes an overview. If it reads the tile, it also returns the cells for the pack.
func (e *Engine) prepare(ctx context.Context, st *ridgeline.Store, id ridgeline.TileID, s stamp) (l *layer, fine *packCells, err error) {
	if l, err := loadOverview(e.o.Dir, id, s); err == nil && examine(st, id, l) == nil {
		return l, nil, nil
	}
	build := func() (err error) {
		fine = newPackCells(id)
		if l, err = buildOverview(ctx, st, id, fine); err == nil {
			err = examine(st, id, l)
		}
		return
	}
	err = build()
	if err != nil && ctx.Err() == nil { // possibly the file is new and the store still has the old one
		st.Refresh()
		err = build()
	}
	if err != nil {
		return nil, nil, err
	}
	if i, err := os.Stat(id.Path(st.Dir())); err != nil || (stamp{i.Size(), i.ModTime().UnixNano()}) != s {
		return l, nil, nil // a newer file came during the work, so do not keep this overview for it
	}
	b := l.bytes(s)
	if err := ridgeline.WriteFileAtomic(overviewPath(e.o.Dir, id), b); err != nil {
		e.o.Report("cannot keep an overview, so the next start is slower: %v", err)
	}
	l, err = parseLayer(b, s) // the same values as after a new start of the program
	return l, fine, err
}

// examine compares an overview with its tile. An overview without data for a tile with data would be a hole in the map that stays.
func examine(st *ridgeline.Store, id ridgeline.TileID, l *layer) error {
	if slices.ContainsFunc(l.terrain, func(h int16) bool { return h != noData }) {
		return nil // nearly always, and then it is not necessary to open the tile, which reads more than 1 MB of the file
	}
	cur := st.Cursor()
	defer cur.Close()
	_, data, err := cur.Extent(id)
	if err == nil && data {
		err = errors.New("the tile has data, but its overview is empty")
	}
	return err
}

// next selects the next overview to make.
func (e *Engine) next() (id ridgeline.TileID, s stamp, epoch int, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for len(e.urgent) > 0 {
		id := e.urgent[0]
		e.urgent = e.urgent[1:]
		if _, done := e.ready[id]; !done {
			return id, e.tiles[id], e.epoch, true
		}
	}
	for id, s := range e.tiles {
		if _, done := e.ready[id]; !done {
			return id, s, e.epoch, true
		}
	}
	return
}

// missingPack selects the next pack to make. The packs that do not come with an overview come after all overviews.
func (e *Engine) missingPack() (id ridgeline.TileID, epoch int, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for t := range e.tiles {
		if !e.packed[t] {
			return t, e.epoch, true
		}
	}
	return
}

// nextPack makes one pack. It gives an error only if the context ends.
func (e *Engine) nextPack(ctx context.Context, st *ridgeline.Store, id ridgeline.TileID, epoch int, fine *packCells) error {
	e.mu.Lock()
	now := e.around(id)
	same := e.epoch == epoch
	e.mu.Unlock()
	if !same {
		return nil
	}
	err := e.buildPack(ctx, st, id, now, fine)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		e.o.Report("%v", err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil {
		e.packOf[id] = now
	}
	if e.epoch == epoch {
		e.packed[id] = true
	}
	return nil
}

// Clean removes the overviews of tiles that are not in the store any more, and the files of an interrupted write.
func (e *Engine) Clean() error {
	e.mu.Lock()
	keep := map[string]bool{}
	for id := range e.tiles {
		keep[overviewPath(e.o.Dir, id)], keep[packPath(e.o.Dir, id)] = true, true
	}
	e.mu.Unlock()
	return filepath.WalkDir(e.o.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || keep[p] {
			return nil
		}
		rest := strings.HasPrefix(d.Name(), ".tmp-")
		if i, err := d.Info(); rest && (err != nil || time.Since(i.ModTime()) < time.Hour) {
			return nil // another program possibly writes it now
		}
		if !rest && filepath.Ext(p) != ".lpo" && filepath.Ext(p) != ".lpp" {
			return nil
		}
		return os.Remove(p)
	})
}

// keep remembers the fine levels of an overview from the given level. The caller holds e.mu.
func (e *Engine) keep(id ridgeline.TileID, o *overview, level int) {
	e.fineAt++
	for ; level < coarseLevel; level++ {
		k := fineKey{id, level}
		if e.fine[k] == nil {
			e.fine[k] = &fineLevel{o[level-overviewLevel], e.fineAt}
			e.fineMem += o[level-overviewLevel].size()
		}
	}
	for e.fineMem > mostFine {
		var old fineKey
		at := e.fineAt + 1
		for k, f := range e.fine {
			if f.used < at {
				old, at = k, f.used
			}
		}
		e.forget(old)
	}
}
func (e *Engine) forget(k fineKey) {
	e.fineMem -= e.fine[k].l.size()
	delete(e.fine, k)
}

// level returns a level of an overview. It gives wait if the overview is not ready.
func (e *Engine) level(id ridgeline.TileID, level int) (l *layer, wait bool) {
	e.mu.Lock()
	s, exists := e.tiles[id]
	o, ready := e.ready[id]
	epoch := e.epoch
	if !exists || ready && o == nil {
		e.mu.Unlock()
		return nil, false
	}
	if !ready {
		e.urgent = append(e.urgent, id)
		e.mu.Unlock()
		return nil, true
	}
	if level >= coarseLevel {
		e.mu.Unlock()
		return o[level-overviewLevel], false
	}
	if f := e.fine[fineKey{id, level}]; f != nil {
		e.fineAt++
		f.used = e.fineAt
		e.mu.Unlock()
		return f.l, false
	}
	f := e.loads[id]
	if f == nil {
		f = &load{}
		e.loads[id] = f
	}
	e.mu.Unlock()
	f.once.Do(func() {
		var l *layer
		if l, f.err = loadOverview(e.o.Dir, id, s); f.err == nil {
			f.o = l.levels()
		}
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.epoch == epoch {
		first := e.loads[id] == f
		if first {
			delete(e.loads, id)
		}
		if f.err == nil {
			e.keep(id, f.o, level)
		} else if first { // the file is gone, so make it again
			delete(e.ready, id)
			e.urgent = append(e.urgent, id)
			e.notify()
		}
	}
	if f.err != nil {
		return nil, true
	}
	return f.o[level-overviewLevel], false
}

// Relief returns the relief of a store tile. It gives false if the overview is not ready, and nothing if the tile does not exist.
func (e *Engine) Relief(id ridgeline.TileID) (r *ridgeline.Relief, ready bool) {
	e.mu.Lock()
	s, exists := e.tiles[id]
	if !exists {
		e.mu.Unlock()
		return nil, true
	}
	if o, done := e.ready[id]; !done || o == nil {
		if !done {
			e.urgent = append(e.urgent, id)
		}
		e.mu.Unlock()
		return nil, false
	}
	i := slices.IndexFunc(e.reliefs, func(x *relief) bool { return x.id == id })
	var x *relief
	if i >= 0 {
		x = e.reliefs[i]
		e.reliefs = append(slices.Delete(e.reliefs, i, i+1), x)
	} else {
		x = &relief{id: id}
		if e.reliefs = append(e.reliefs, x); len(e.reliefs) > mostReliefs {
			e.reliefs = slices.Delete(e.reliefs, 0, 1)
		}
	}
	e.mu.Unlock()
	x.once.Do(func() {
		if r, err := loadRelief(e.o.Dir, id, s); err == nil { // without it, the calculation reads the blocks
			x.r = r
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		x.lost = true
	})
	return x.r, x.r != nil
}

// Homes returns the cells of a store tile that have buildings. It gives false if the overview is not ready, and nothing if the tile
// does not exist. The result stays in memory, approximately 100 KB for a tile.
func (e *Engine) Homes(id ridgeline.TileID) (o []Homes, ready bool) {
	e.mu.Lock()
	s, exists := e.tiles[id]
	o, known := e.homes[id]
	v, done := e.ready[id]
	epoch := e.epoch
	e.mu.Unlock()
	if !exists || known {
		return o, true
	}
	if !done || v == nil {
		return nil, false
	}
	o, err := loadHomes(e.o.Dir, id, s)
	if err != nil {
		return nil, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if epoch == e.epoch {
		e.homes[id] = o
	}
	return o, true
}

// Tile returns a tile. Requests for the same tile at the same time do the work only one time.
func (e *Engine) Tile(ctx context.Context, k Key) (*Tile, error) {
	if k.Level > MaxLevel {
		return nil, fmt.Errorf("view: level %d does not exist", k.Level)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e.mu.Lock()
		if x := e.cache[k]; x != nil {
			e.order.MoveToFront(x)
			e.mu.Unlock()
			return x.Value.(*entry).tile, nil
		}
		f := e.flights[k]
		if f == nil {
			f = &flight{done: make(chan struct{})}
			e.flights[k] = f
			epoch := e.epoch
			e.mu.Unlock()
			f.tile, f.err = e.make(ctx, k)
			e.mu.Lock()
			if e.epoch == epoch {
				delete(e.flights, k)
				if f.err == nil && !f.tile.Partial {
					e.store(k, f.tile)
				}
			}
			e.mu.Unlock()
			close(f.done)
			return f.tile, f.err
		}
		e.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if f.err == nil {
			return f.tile, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The other request failed, possibly because its reader went away. Try it here.
	}
}

// store puts a tile into the cache. The caller holds e.mu.
func (e *Engine) store(k Key, t *Tile) {
	e.cache[k] = e.order.PushFront(&entry{k, t})
	for e.bytes += t.size(); e.bytes > e.o.CacheMB<<20 && e.order.Len() > 1; {
		e.drop(e.order.Back().Value.(*entry).key)
	}
}
func (e *Engine) drop(k Key) {
	x := e.cache[k]
	e.bytes -= x.Value.(*entry).tile.size()
	e.order.Remove(x)
	delete(e.cache, k)
}

func (e *Engine) make(ctx context.Context, k Key) (*Tile, error) {
	if k.Level == packLevel {
		id := ridgeline.TileID{E: int(k.X) / packSide, N: int(k.Y) / packSide}
		e.mu.Lock()
		_, exists := e.tiles[id]
		x, y := int(k.X)%packSide, int(k.Y)%packSide
		now := e.around(id)
		if old, ok := e.packOf[id]; ok && old.same(now, x, y) {
			now = old // possibly a neighbour changed, but not for this tile
		}
		e.mu.Unlock()
		if exists {
			if t, err := readPack(packPath(e.o.Dir, id), now.sum(), x, y); err == nil {
				return t, nil
			}
		}
	}
	select {
	case e.room <- struct{}{}:
		defer func() { <-e.room }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if k.Level < overviewLevel {
		e.mu.Lock()
		pool := e.cursors
		e.mu.Unlock()
		cur := pool.Get().(*ridgeline.Cursor)
		defer pool.Put(cur)
		r, err := read(ctx, cur, k)
		if err != nil {
			return nil, err
		}
		defer rasters.Put(r)
		return r.encode(int(k.Level)), nil
	}
	r := newRaster(int(k.Level))
	defer rasters.Put(r)
	for _, id := range ridgeline.TilesIn(k.source()) {
		l, wait := e.level(id, int(k.Level))
		if wait {
			r.partial = true
		}
		if l != nil {
			r.put(l, id, k)
		}
	}
	if r.partial {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
	return r.encode(int(k.Level)), nil
}
