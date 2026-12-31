package gugik

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

// Catalog records what the user asked for and what is on disk. The difference between the two is the work to do, so an
// interrupted run continues where it stopped.
type Catalog struct {
	Version int                  `json:"version"`
	Areas   []AreaEntry          `json:"areas"`
	Sheets  map[string][]Sheet   `json:"sheets"` // wanted, by sheet number
	Tiles   map[string]TileEntry `json:"tiles"`  // built, by tile ID
	Cover   map[string]string    `json:"cover"`  // wanted date of the land cover package, by county
	dir     string
	base    []byte // the file as this process knows it
}

// AreaEntry is one requested area.
type AreaEntry struct {
	Key     string    `json:"key"`
	Name    string    `json:"name"`
	Sheets  []string  `json:"sheets"`
	Margin  []string  `json:"margin,omitempty"` // tiles with a margin outside the border
	Updated time.Time `json:"updated"`
	// Import is set for an area that came from an export file. Such an area has tiles, but no sheets.
	Import *ImportEntry `json:"import,omitempty"`
}

// ImportEntry describes the origin of an imported area.
type ImportEntry struct {
	File    string    `json:"file"` // path or address
	ID      string    `json:"id"`   // of the export
	Created time.Time `json:"created"`
	Code    string    `json:"code"`  // TERYT code, empty for Poland
	Tiles   []string  `json:"tiles"` // complete tiles
	Total   int       `json:"total"` // tiles that the import needs
}

// TileEntry describes a tile file.
type TileEntry struct {
	Surveys map[string]Sheet  `json:"surveys"` // by Sheet.Key
	Bytes   int               `json:"bytes"`
	CRC     uint32            `json:"crc32"`
	Cover   map[string]string `json:"cover"`            // land cover packages, by county
	Margin  string            `json:"margin,omitempty"` // elevation model of the margin outside the border
	Built   time.Time         `json:"built"`
	// Imported has the keys of the areas that an import put into the tile. Segments has the checksums of the installed parts.
	Imported []string `json:"imported,omitempty"`
	Segments []string `json:"segments,omitempty"`
}

const catalogName = "catalog.json"

// OpenCatalog reads the catalog of a data directory. A new directory gives an empty catalog.
func OpenCatalog(dir string) (*Catalog, error) {
	c := &Catalog{Version: 1, Sheets: map[string][]Sheet{}, Tiles: map[string]TileEntry{}, Cover: map[string]string{}, dir: dir}
	b, err := os.ReadFile(filepath.Join(dir, catalogName))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, catalogName), err)
	}
	c.base = b
	if c.Version != 1 {
		return nil, fmt.Errorf("%s has version %d; this program knows version 1", catalogName, c.Version)
	}
	if c.Sheets == nil {
		c.Sheets = map[string][]Sheet{}
	}
	if c.Tiles == nil {
		c.Tiles = map[string]TileEntry{}
	}
	if c.Cover == nil {
		c.Cover = map[string]string{}
	}
	return c, nil
}

// Save writes the catalog atomically, together with the changes that other processes wrote. It has no indents, because a large
// installation writes many megabytes after each tile.
func (c *Catalog) Save() error {
	unlock, err := waitLock(context.Background(), filepath.Join(c.dir, locksDir, "catalog")) // a write needs only a moment
	if err != nil {
		return err
	}
	defer unlock()
	if err := c.sync(); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := ridgeline.WriteFileAtomic(filepath.Join(c.dir, catalogName), b); err != nil {
		return err
	}
	c.base = b
	return nil
}

// sync reads the changes of other processes. The entries that this process changed stay as they are.
func (c *Catalog) sync() error {
	b, err := os.ReadFile(filepath.Join(c.dir, catalogName))
	if errors.Is(err, fs.ErrNotExist) || err == nil && bytes.Equal(b, c.base) {
		return nil
	}
	if err != nil {
		return err
	}
	disk, err := OpenCatalog(c.dir)
	if err != nil {
		return err
	}
	type parts struct {
		Areas  []json.RawMessage          `json:"areas"`
		Sheets map[string]json.RawMessage `json:"sheets"`
		Tiles  map[string]json.RawMessage `json:"tiles"`
		Cover  map[string]json.RawMessage `json:"cover"`
	}
	var old parts
	if len(c.base) > 0 {
		if err := json.Unmarshal(c.base, &old); err != nil {
			return err
		}
	}
	areas := map[string]json.RawMessage{}
	for _, a := range old.Areas {
		var k struct{ Key string }
		if err := json.Unmarshal(a, &k); err != nil {
			return err
		}
		areas[k.Key] = a
	}
	mine, theirs := map[string]AreaEntry{}, map[string]AreaEntry{}
	var order []string
	for _, a := range disk.Areas {
		theirs[a.Key] = a
		order = append(order, a.Key)
	}
	for _, a := range c.Areas {
		if t, ok := theirs[a.Key]; ok && a.Import != nil && t.Import != nil && a.Import.ID == t.Import.ID { // two imports of the same file
			m := *a.Import
			m.Tiles = slices.Clone(m.Tiles)
			for _, k := range t.Import.Tiles {
				if !slices.Contains(m.Tiles, k) {
					m.Tiles = append(m.Tiles, k)
				}
			}
			a.Import = &m
		} else if !ok {
			order = append(order, a.Key)
		}
		mine[a.Key] = a
	}
	all, err := merge(mine, theirs, areas)
	if err != nil {
		return err
	}
	c.Areas = nil
	for _, k := range order {
		if a, ok := all[k]; ok {
			c.Areas = append(c.Areas, a)
		}
	}
	var e1, e2, e3 error
	c.Sheets, e1 = merge(c.Sheets, disk.Sheets, old.Sheets)
	c.Tiles, e2 = merge(c.Tiles, disk.Tiles, old.Tiles)
	c.Cover, e3 = merge(c.Cover, disk.Cover, old.Cover)
	c.base = disk.base
	return errors.Join(e1, e2, e3)
}

// merge puts the entries of mine that are different from old into theirs.
func merge[V any](mine, theirs map[string]V, old map[string]json.RawMessage) (map[string]V, error) {
	for k, v := range mine {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if o := old[k]; !bytes.Equal(b, o) {
			if o != nil { // another version of the program can write the same values in another form
				var w V
				if err := json.Unmarshal(o, &w); err != nil {
					return nil, err
				}
				if o, err = json.Marshal(w); err != nil {
					return nil, err
				}
			}
			if !bytes.Equal(b, o) {
				theirs[k] = v
			}
		}
	}
	for k := range old {
		if _, ok := mine[k]; !ok {
			delete(theirs, k)
		}
	}
	return theirs, nil
}

// Area returns the entry with the given key, or nil.
func (c *Catalog) Area(key string) *AreaEntry {
	for i := range c.Areas {
		if c.Areas[i].Key == key {
			return &c.Areas[i]
		}
	}
	return nil
}

// Want adds an area. Sheets that are known already keep their survey unless update is set. The value margin has the tiles from
// MarginTiles.
func (c *Catalog) Want(key, name string, sheets map[string][]Sheet, margin []ridgeline.TileID, update bool) {
	e := AreaEntry{Key: key, Name: name, Updated: time.Now().UTC().Truncate(time.Second)}
	for id, l := range sheets {
		e.Sheets = append(e.Sheets, id)
		if _, ok := c.Sheets[id]; !ok || update {
			c.Sheets[id] = l
		}
	}
	sort.Strings(e.Sheets)
	for _, id := range margin {
		e.Margin = append(e.Margin, id.String())
	}
	if a := c.Area(key); a != nil {
		*a = e
	} else {
		c.Areas = append(c.Areas, e)
	}
	c.prune()
}

// Drop removes an area. Sheets that another area uses stay.
func (c *Catalog) Drop(key string) bool {
	for i, a := range c.Areas {
		if a.Key == key {
			c.Areas = append(c.Areas[:i], c.Areas[i+1:]...)
			c.prune()
			return true
		}
	}
	return false
}

// Counties returns the counties that the given sheets need.
func Counties(sheets map[string][]Sheet) (o []string) {
	seen := map[string]bool{}
	for _, l := range sheets {
		for _, k := range l[0].Counties {
			if !seen[k] {
				seen[k] = true
				o = append(o, k)
			}
		}
	}
	sort.Strings(o)
	return
}

// FindCover asks for the dates of the land cover packages that the wanted sheets need. It asks for a known package again only
// if its county is in update.
func (c *Catalog) FindCover(ctx context.Context, cl *Client, update []string) error {
	var ask []string
	for _, k := range Counties(c.Sheets) {
		if c.Cover[k] == "" || slices.Contains(update, k) {
			ask = append(ask, k)
		}
	}
	v, err := cl.CoverVersions(ctx, ask)
	maps.Copy(c.Cover, v)
	return err
}

func (c *Catalog) prune() {
	used := map[string]bool{}
	for _, a := range c.Areas {
		for _, id := range a.Sheets {
			used[id] = true
		}
	}
	for id := range c.Sheets {
		if !used[id] {
			delete(c.Sheets, id)
		}
	}
	keep := map[string]bool{}
	for _, k := range Counties(c.Sheets) {
		keep[k] = true
	}
	for k := range c.Cover {
		if !keep[k] {
			delete(c.Cover, k)
		}
	}
}

// TileJob is the work for one tile.
type TileJob struct {
	ID      ridgeline.TileID
	Want    []*Sheet          // all surveys that belong into the tile
	Need    []*Sheet          // surveys whose files are necessary to build it
	Changed []bool            // blocks with new data
	Cleared []bool            // blocks that lose their data
	Cover   map[string]string // land cover packages of the tile
	Fresh   bool              // build from nothing
	Recover bool              // only the land cover is new
	Delete  bool              // no wanted data is left
	margin  *margin           // nil = the tile has no margin
	keep    []string          // imported areas in the tile
	held    []bool            // blocks of the imported areas; nil = none
	crc     uint32            // of the tile that the plan knows
	marks   []string          // its imported areas
}

// errMoved shows that another process changed a tile after the plan.
var errMoved = errors.New("another process changed the tile")

// check examines that a tile is as the plan knows it. The caller has the lock of the tile.
func (c *Catalog) check(j *TileJob) error {
	if err := c.sync(); err != nil {
		return err
	}
	if t := c.Tiles[j.ID.String()]; t.CRC != j.crc || !slices.Equal(t.Imported, j.marks) {
		return errMoved
	}
	return nil
}

// reach is the area that the cells of a sheet can touch. The grid can be a little larger than the bounds in the index.
func reach(b ridgeline.Bounds) ridgeline.Bounds {
	return ridgeline.Bounds{MinE: b.MinE - 4, MinN: b.MinN - 4, MaxE: b.MaxE + 4, MaxN: b.MaxN + 4}
}

func eachBlock(id ridgeline.TileID, b ridgeline.Bounds, f func(k int)) {
	t := id.Bounds()
	if b = reach(b); !b.Intersects(t) {
		return
	}
	x0, x1 := max(0, int((b.MinE-t.MinE)/ridgeline.BlockSize)), min(blkW-1, int((b.MaxE-t.MinE)/ridgeline.BlockSize))
	y0, y1 := max(0, int((t.MaxN-b.MaxN)/ridgeline.BlockSize)), min(blkW-1, int((t.MaxN-b.MinN)/ridgeline.BlockSize))
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			f(y*blkW + x)
		}
	}
}

// Jobs compares the wanted sheets with the tiles on disk. The function force selects sheets to build again in any case.
func (c *Catalog) Jobs(force func(*Sheet) bool) []TileJob {
	want := map[ridgeline.TileID][]*Sheet{}
	for id := range c.Sheets {
		for i := range c.Sheets[id] {
			s := &c.Sheets[id][i]
			for _, t := range ridgeline.TilesIn(reach(s.Bounds)) {
				want[t] = append(want[t], s)
			}
		}
	}
	outer := map[string]bool{}
	for _, a := range c.Areas {
		for _, k := range a.Margin {
			outer[k] = true
		}
	}
	imports := map[string][]AreaEntry{}
	for _, a := range c.Areas {
		if a.Import == nil {
			continue
		}
		tiles := map[string]bool{}
		for _, k := range a.Import.Tiles {
			tiles[k] = true
		}
		// The import of a newer file starts with an empty list of tiles. Until it is complete, the tiles of the old file stay.
		for k, t := range c.Tiles {
			if slices.ContainsFunc(t.Imported, func(m string) bool { return markKey(m) == a.Key }) {
				tiles[k] = true
			}
		}
		for k := range tiles {
			imports[k] = append(imports[k], a)
		}
	}
	for _, l := range []iter.Seq[string]{maps.Keys(c.Tiles), maps.Keys(outer)} {
		for k := range l {
			if t, ok := parseID(k); ok && want[t] == nil {
				want[t] = nil
			}
		}
	}
	var jobs []TileJob
	for t, l := range want {
		old, exists := c.Tiles[t.String()]
		if _, err := os.Stat(t.Path(c.dir)); err != nil {
			old, exists = TileEntry{}, false
		}
		planned := c.Tiles[t.String()]
		have := old.Surveys
		edge := outer[t.String()]
		sort.Slice(l, func(i, j int) bool { return l[i].Key() < l[j].Key() })
		j := TileJob{ID: t, Want: l, Changed: make([]bool, blkW*blkW), Cleared: make([]bool, blkW*blkW), Fresh: !exists, Delete: len(l) == 0 && !edge && len(imports[t.String()]) == 0, crc: planned.CRC, marks: planned.Imported}
		if j.Delete {
			jobs = append(jobs, j)
			continue
		}
		if !exists && len(l) == 0 && !edge { // only a new import can make this tile
			continue
		}
		var gone []bool // blocks of imported areas that were removed
		if in := imports[t.String()]; exists && (len(in) > 0 || len(old.Imported) > 0) {
			j.keep, j.held, gone = importedBlocks(t, in, old.Imported)
		}
		j.Cover = map[string]string{}
		for _, s := range l {
			for _, k := range s.Counties {
				if v := c.Cover[k]; v != "" {
					j.Cover[k] = v
				}
			}
		}
		if edge {
			j.margin = newMargin(t)
		}
		covered := make([]bool, blkW*blkW)
		wanted := map[string]bool{}
		dirty := !exists || edge != (old.Margin != "") || gone != nil
		if j.held != nil {
			copy(covered, j.held)
		}
		for _, s := range l {
			k := s.Key()
			wanted[k] = true
			_, ok := have[k]
			change := !ok || force != nil && force(s)
			dirty = dirty || change
			eachBlock(t, s.Bounds, func(b int) { covered[b] = true; j.Changed[b] = j.Changed[b] || change })
		}
		for k, s := range have {
			if !wanted[k] {
				dirty = true
				eachBlock(t, s.Bounds, func(b int) { j.Cleared[b] = !covered[b] })
			}
		}
		for k, ok := range gone {
			j.Cleared[k] = j.Cleared[k] || ok && !covered[k]
		}
		if !dirty {
			if len(l) > 0 && !maps.Equal(j.Cover, old.Cover) {
				j.Recover = true
				jobs = append(jobs, j)
			}
			continue
		}
		if j.held == nil && (edge || old.Margin != "") { // the margin can grow or shrink, so build the complete tile again
			j.Fresh = true
		} else if edge {
			// The imported blocks stay. All other blocks of the margin are new.
			if _, err := j.margin.cells(); err == nil {
				for k, ok := range j.margin.mask {
					j.Changed[k] = j.Changed[k] || ok && !j.held[k]
				}
			}
		}
		if j.Fresh {
			j.Need = l
			jobs = append(jobs, j)
			continue
		}
		keep := ridgeline.KeepMask(j.Changed, j.Cleared)
		for _, s := range l {
			use := false
			eachBlock(t, s.Bounds, func(b int) { use = use || !keep[b] && !j.Cleared[b] })
			if use {
				j.Need = append(j.Need, s)
			}
		}
		jobs = append(jobs, j)
	}
	sort.Slice(jobs, func(i, j int) bool {
		a, b := jobs[i].ID, jobs[j].ID
		return a.N < b.N || a.N == b.N && a.E < b.E
	})
	return jobs
}

// importMark is the entry of an imported area in TileEntry.Imported. The code stays with the key, because the area can go away.
func (a *AreaEntry) importMark() string { return a.Key + "=" + a.Import.Code }

// markKey returns the key of the area from an importMark.
func markKey(mark string) string { k, _, _ := strings.Cut(mark, "="); return k }

// TilesOf returns the tiles that an area needs, as far as the catalog knows them.
func (c *Catalog) TilesOf(key string) map[ridgeline.TileID]bool {
	o := map[ridgeline.TileID]bool{}
	a := c.Area(key)
	if a == nil {
		return o
	}
	for _, id := range a.Sheets {
		for _, s := range c.Sheets[id] {
			for _, t := range ridgeline.TilesIn(reach(s.Bounds)) {
				o[t] = true
			}
		}
	}
	l := slices.Clone(a.Margin)
	if a.Import != nil {
		l = append(l, a.Import.Tiles...)
	}
	for k, t := range c.Tiles {
		if slices.ContainsFunc(t.Imported, func(m string) bool { return markKey(m) == key }) {
			l = append(l, k)
		}
	}
	for _, k := range l {
		if t, ok := parseID(k); ok {
			o[t] = true
		}
	}
	return o
}

func parseID(s string) (t ridgeline.TileID, ok bool) {
	_, err := fmt.Sscanf(s, "%d/%d", &t.E, &t.N)
	return t, err == nil
}

// DropDamaged examines the checksums of the given tiles and removes the damaged ones from the catalog. Then Jobs and an import
// make them from nothing. A tile that is correct, but not the one in the catalog, stays, and an import reads its parts again.
func (c *Catalog) DropDamaged(ctx context.Context, tiles map[ridgeline.TileID]bool) (o []ridgeline.TileID, err error) {
	for id := range tiles {
		k := id.String()
		e, ok := c.Tiles[k]
		if !ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		b, err := os.ReadFile(id.Path(c.dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue // Jobs and Installed find this
		}
		if err != nil {
			return nil, err
		}
		if len(b) == e.Bytes && crc32.ChecksumIEEE(b) == e.CRC {
			continue
		}
		if _, err := ridgeline.VerifyBytes(ctx, b, false); err != nil {
			c.forget(k)
			o = append(o, id)
			continue
		}
		e.Segments = nil
		c.Tiles[k] = e
	}
	slices.SortFunc(o, func(a, b ridgeline.TileID) int { return cmp.Or(cmp.Compare(a.N, b.N), cmp.Compare(a.E, b.E)) })
	return o, nil
}

// forget removes a tile whose data is lost. The imports that need it are then not complete.
func (c *Catalog) forget(k string) {
	delete(c.Tiles, k)
	for i := range c.Areas {
		if m := c.Areas[i].Import; m != nil {
			m.Tiles = slices.DeleteFunc(m.Tiles, func(t string) bool { return t == k })
		}
	}
}

// Installed reports whether a tile has a segment of an export file.
func (c *Catalog) Installed(id ridgeline.TileID, segment string) bool {
	if !slices.Contains(c.Tiles[id.String()].Segments, segment) {
		return false
	}
	_, err := os.Stat(id.Path(c.dir))
	return err == nil
}

// AddImport adds an area for an import. An area that came from GUGiK stays as it is, and the import only improves its tiles.
func (c *Catalog) AddImport(key, name string, e ImportEntry) {
	n := AreaEntry{Key: key, Name: name, Updated: time.Now().UTC().Truncate(time.Second), Import: &e}
	if a := c.Area(key); a == nil {
		c.Areas = append(c.Areas, n)
	} else if a.Import != nil {
		*a = n
	} else {
		return
	}
	for _, k := range e.Tiles { // these tiles are complete because of other imports
		t := c.Tiles[k]
		if m := n.importMark(); !slices.Contains(t.Imported, m) {
			t.Imported = append(t.Imported, m)
			c.Tiles[k] = t
		}
	}
}

// MergeTile puts a part of a tile from an export file into the store and records it. The values in areas are the keys of the
// imported areas that need the tile. It returns the number of blocks that changed.
func (c *Catalog) MergeTile(ctx context.Context, id ridgeline.TileID, part []byte, segments, areas []string, lock sync.Locker) (int, error) {
	unlock, err := c.lockTile(ctx, id)
	if err != nil {
		return 0, err
	}
	defer unlock()
	path := id.Path(c.dir)
	changed := -1
	base, err := os.ReadFile(path)
	if err == nil {
		if _, e := ridgeline.VerifyBytes(ctx, base, false); errors.Is(e, ridgeline.ErrCorrupt) { // nothing in it can be used
			base, err = nil, fs.ErrNotExist
		}
	}
	d := part
	switch {
	case err == nil:
		if d, changed, err = ridgeline.MergeTiles(ctx, base, part); err != nil {
			return 0, err
		}
		if changed > 0 {
			if _, err := ridgeline.VerifyBytes(ctx, d, true); err != nil {
				return 0, fmt.Errorf("self-check: %w", err)
			}
		}
	case !errors.Is(err, fs.ErrNotExist):
		return 0, err
	}
	if changed != 0 {
		if err := ridgeline.WriteTile(c.dir, id, d); err != nil {
			return 0, err
		}
	}
	lock.Lock()
	defer lock.Unlock()
	if err := c.sync(); err != nil {
		return 0, err
	}
	k := id.String()
	e := c.Tiles[k]
	if base == nil {
		c.forget(k) // the file of an old entry is not there
		e = TileEntry{}
	}
	e.Bytes, e.CRC, e.Built = len(d), crc32.ChecksumIEEE(d), time.Now().UTC().Truncate(time.Second)
	add := func(l *[]string, v string) {
		if !slices.Contains(*l, v) {
			*l = append(*l, v)
		}
	}
	for _, s := range segments {
		add(&e.Segments, s)
	}
	for _, key := range areas {
		if a := c.Area(key); a != nil && a.Import != nil {
			add(&a.Import.Tiles, k)
			add(&e.Imported, a.importMark())
		}
	}
	c.Tiles[k] = e
	return max(changed, 0), c.Save()
}

// importedBlocks returns the keys and the blocks of the imported areas in a tile, and the blocks of areas that are not there
// any more.
func importedBlocks(t ridgeline.TileID, in []AreaEntry, old []string) (keep []string, held, gone []bool) {
	b, err := poland.Borders()
	if err != nil { // the boundaries are part of the program, so this cannot occur
		panic(err)
	}
	u := b.TileUnits(t)
	mark := func(m *[]bool, code string) {
		if *m == nil {
			*m = make([]bool, blkW*blkW)
		}
		for k, ok := range u.Touch(code) {
			(*m)[k] = (*m)[k] || ok
		}
	}
	for _, a := range in {
		keep = append(keep, a.Key)
		mark(&held, a.Import.Code)
	}
	for _, k := range old {
		key, code, _ := strings.Cut(k, "=")
		if !slices.Contains(keep, key) {
			mark(&gone, code)
		}
	}
	for i, a := range in {
		keep[i] = a.importMark()
	}
	return
}

// Problem is a difference between the catalog and the files on disk.
type Problem struct {
	Tile string
	Err  error
}

// CheckFiles compares tiles with the catalog: missing files, unknown files and changed content. The function in selects the
// tiles; nil selects all.
func (c *Catalog) CheckFiles(content bool, in func(ridgeline.TileID) bool) (o []Problem, err error) {
	st, err := ridgeline.Open(c.dir, ridgeline.Options{CacheMB: -1})
	if err != nil {
		return nil, err
	}
	defer st.Close()
	l, err := st.List()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, id := range l {
		k := id.String()
		seen[k] = true
		if in != nil && !in(id) {
			continue
		}
		e, ok := c.Tiles[k]
		if !ok {
			o = append(o, Problem{k, errors.New("not in the catalog")})
			continue
		}
		if fi, err := os.Stat(id.Path(c.dir)); err != nil {
			o = append(o, Problem{k, err})
		} else if int(fi.Size()) != e.Bytes {
			o = append(o, Problem{k, fmt.Errorf("file has %d bytes, the catalog says %d", fi.Size(), e.Bytes)})
		} else if content {
			b, err := os.ReadFile(id.Path(c.dir))
			if err == nil && crc32.ChecksumIEEE(b) != e.CRC {
				err = errors.New("content differs from the catalog")
			}
			if err != nil {
				o = append(o, Problem{k, err})
			}
		}
	}
	for k := range c.Tiles {
		if t, ok := parseID(k); !seen[k] && (in == nil || ok && in(t)) {
			o = append(o, Problem{k, errors.New("file is missing")})
		}
	}
	sort.Slice(o, func(i, j int) bool { return o[i].Tile < o[j].Tile })
	return o, nil
}
