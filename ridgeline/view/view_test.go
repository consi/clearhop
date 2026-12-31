package view

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/consi/clearhop/ridgeline"
)

var vectors = flag.Bool("vectors", false, "write the test data for the decoder of the browser")

// hill has data in a square at the corner that two tiles have in common.
type hill struct{ id ridgeline.TileID }

const side = 1536 // m

func (h hill) at(e, n int) (t, o int32) {
	x, y := float64(e), float64(n)
	t = int32(15000 + 3000*math.Sin(x/300)*math.Cos(y/400) + 40*math.Sin(x/7))
	if e/40%3 == 0 && n/40%2 == 0 {
		o = 1200
	}
	return
}
func (h hill) Rows(_ context.Context, y0, _ int, t, o []int32) error {
	b := h.id.Bounds()
	for i := range t {
		x, y := i%ridgeline.TileSize, y0+i/ridgeline.TileSize
		t[i], o[i] = 15000, 0
		if h.has(x, y) {
			t[i], o[i] = h.at(int(b.MinE)+x, int(b.MaxN)-y)
		}
	}
	return nil
}
func (h hill) has(x, y int) bool {
	if h.id.E%2 == 0 { // the west tile has data in its east part
		x = ridgeline.TileSize - 1 - x
	}
	return x < side && y < side
}

func testStore(t testing.TB) (dir string, st *ridgeline.Store) {
	dir = t.TempDir()
	for _, id := range []ridgeline.TileID{{E: 30, N: 32}, {E: 31, N: 32}} {
		h := hill{id}
		const w = ridgeline.TileSize / 8
		src := make([]uint8, w*w)
		for i := range src {
			if h.has(i%w*8, i/w*8) {
				src[i] = 1
			}
		}
		cover, err := ridgeline.EncodeBand(ridgeline.LandCover, "class", ridgeline.Classes, 16, 256*256, func(k int, d []int32) {
			for i := range d {
				d[i] = int32((k%7 + i/100) % 7)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		d, _, err := ridgeline.EncodeTile(t.Context(), ridgeline.TileSpec{ID: id, Sources: []ridgeline.Source{{Kind: ridgeline.NoData}, {Kind: ridgeline.LidarEVRF, Year: 2025, StepCM: 100, SigmaTerrain: 5, SigmaSurface: 5}}, CellSource: src, Bands: []ridgeline.Section{cover}}, h)
		if err != nil {
			t.Fatal(err)
		}
		if err := ridgeline.WriteTile(dir, id, d); err != nil {
			t.Fatal(err)
		}
	}
	st, err := ridgeline.Open(dir, ridgeline.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return
}

// unpack decodes the heights of a tile.
func unpack(t *testing.T, b []byte, level int) (mask, v []int32) {
	t.Helper()
	n, k := binary.Uvarint(b)
	m := Size >> max(0, maskLevel-level)
	if n > 0 {
		var err error
		if mask, err = decodeClasses(b[k:k+int(n)], m); err != nil {
			t.Fatal(err)
		}
	}
	v, err := decodeSmooth(b[k+int(n):], Size+2*Apron, Apron)
	if err != nil {
		t.Fatal(err)
	}
	return mask, v
}

func start(t *testing.T, st *ridgeline.Store, dir string) *Engine {
	t.Helper()
	e, err := New(st, Options{Dir: dir, Report: t.Errorf})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	return e
}
func ready(t *testing.T, e *Engine) {
	t.Helper()
	w, stop := e.Watch()
	defer stop()
	for {
		if _, n, r := e.State(); n == r {
			return
		}
		select {
		case <-w:
		case <-time.After(60 * time.Second):
			t.Fatal("no overviews")
		}
	}
}

func TestTiles(t *testing.T) {
	dir, st := testStore(t)
	files := filepath.Join(t.TempDir(), "overview")
	e := start(t, st, files)
	// the first request can come before the overviews
	if _, err := e.Tile(t.Context(), Key{8, 7, 8}); err != nil {
		t.Fatal(err)
	}
	ready(t, e)
	h := hill{ridgeline.TileID{E: 31, N: 32}}
	corner := h.id.Bounds()
	for level := range MaxLevel + 1 {
		s := Size << level
		k := Key{uint8(level), uint16(int(corner.MinE) / s), uint16(int(corner.MaxN) / s)}
		x, err := e.Tile(t.Context(), k)
		if err != nil || x.Partial || len(x.Plane[Terrain]) == 0 || len(x.Plane[Cover]) == 0 || len(x.Plane[Quality]) == 0 {
			t.Fatalf("level %d: %v %+v", level, err, x)
		}
		if y, _ := e.Tile(t.Context(), k); level > 0 && y != x {
			t.Error("the tile is not in the cache")
		}
		mask, v := unpack(t, x.Plane[Terrain], level)
		if (mask == nil) != (level < 3) {
			t.Errorf("level %d: mask %v", level, mask != nil)
		}
		b := k.Bounds()
		const n = Size + 2*Apron
		count := 0
		for i := range v {
			ex, ny := i%n-Apron, i/n-Apron
			e0, n0 := int(b.MinE)+ex<<level, int(b.MaxN)-ny<<level
			tx, ty := e0-int(corner.MinE), int(corner.MaxN)-n0
			if tx < 0 {
				tx = -tx - 1
			}
			cell := 1 << level
			if tx < 0 || ty < 0 || tx >= side-cell || ty >= side-cell {
				continue
			}
			sum := 0.
			for j := range 16 { // the mean of some cells is near the mean of all
				a, _ := h.at(e0+j%4*cell/4, n0-j/4*cell/4)
				sum += float64(a)
			}
			// the store has an error of up to 0.2 m, and its rough parts can have more
			if d := math.Abs(sum/16 - float64(v[i])); d > float64(terrainLimit[level])+40+float64(cell)*4 {
				t.Fatalf("level %d cell %d,%d: %.0f cm error", level, ex, ny, d)
			}
			count++
		}
		if count == 0 {
			t.Errorf("level %d: nothing compared", level)
		}
		if *vectors {
			writeVector(t, level, x)
		}
	}
	if x, err := e.Tile(t.Context(), Key{0, 1, 1}); err != nil || len(x.Plane[Terrain]) != 0 {
		t.Error("a place without data:", err)
	}
	if _, err := e.Tile(t.Context(), Key{Level: 11}); err == nil {
		t.Error("no error for a bad level")
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := e.Tile(ctx, Key{3, 250, 269}); !errors.Is(err, context.Canceled) {
		t.Error("a request without a reader:", err)
	}

	// a second engine reads the files, and it gives the same tiles
	f := start(t, st, files)
	ready(t, f)
	k := Key{7, 15, 16}
	a, e1 := e.Tile(t.Context(), k)
	b, e2 := f.Tile(t.Context(), k)
	if err := errors.Join(e1, e2); err != nil || !bytes.Equal(a.Plane[Objects], b.Plane[Objects]) {
		t.Error("the tile from the file is different:", err)
	}
	// the packs have the same tiles as a direct calculation
	for wait := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		f.mu.Lock()
		n := len(f.packed)
		f.mu.Unlock()
		if n == 2 {
			break
		}
		if time.Since(wait) > time.Minute {
			t.Fatal("no packs")
		}
	}
	k = Key{packLevel, 124, 131}
	cur := st.Cursor()
	r, err := read(t.Context(), cur, k)
	cur.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	version := f.around(h.id).sum()
	f.mu.Unlock()
	x, err := readPack(packPath(files, h.id), version, 0, 3)
	if want := r.encode(packLevel); err != nil || len(want.Plane[Terrain]) == 0 || !bytes.Equal(x.Plane[Terrain], want.Plane[Terrain]) || !bytes.Equal(x.Plane[Quality], want.Plane[Quality]) {
		t.Error("the pack is different:", err)
	}
	if _, err := readPack(packPath(files, h.id), version+1, 0, 3); err == nil {
		t.Error("no error for an old pack")
	}
	if ok, err := f.Refresh(); ok || err != nil {
		t.Error("a change without a reason:", err)
	}
	if err := os.Remove(h.id.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.Refresh(); !ok || err != nil {
		t.Error("the change was not found:", err)
	}
	if x, err := f.Tile(t.Context(), Key{0, uint16(corner.MinE/Size) + 2, uint16(corner.MaxN / Size)}); err != nil || len(x.Plane[Terrain]) != 0 {
		t.Error("the removed tile is still visible:", err)
	}
	if err := f.Clean(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(overviewPath(files, h.id)); err == nil {
		t.Error("the old overview is still there")
	}
}

// writeVector keeps some tiles for the test of the decoder in TypeScript. The heights are after the encoded planes.
func writeVector(t *testing.T, level int, x *Tile) {
	if level != 1 && level != 3 && level != 7 {
		return
	}
	_, v := unpack(t, x.Plane[Terrain], level)
	c, err := decodeClasses(x.Plane[Cover], Size>>max(0, classLevel-level)+2)
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	o := []byte{byte(level)}
	for _, p := range x.Plane[:3] {
		o = append(le.AppendUint32(o, uint32(len(p))), p...)
	}
	sum := func(v []int32) uint32 {
		h := uint32(2166136261)
		for _, x := range v {
			h = (h ^ uint32(x)) * 16777619
		}
		return h
	}
	o = le.AppendUint32(le.AppendUint32(o, sum(v)), sum(c))
	if err := os.WriteFile(filepath.Join("testdata", "level"+string(rune('0'+level))+".bin"), o, 0o644); err != nil {
		t.Fatal(err)
	}
}

func FuzzDecode(f *testing.F) {
	v := make([]int32, 20*20)
	for i := range v {
		v[i] = int32(i*i%97 - 40)
	}
	f.Add(appendSmooth(nil, v, 20, Apron, 3))
	for i := range v {
		v[i] = int32(i / 50)
	}
	f.Add(appendClasses(nil, v, 20))
	f.Fuzz(func(t *testing.T, d []byte) {
		if _, err := decodeSmooth(d, 20, Apron); err != nil && !errors.Is(err, ErrCorrupt) {
			t.Fatal(err)
		}
		if _, err := decodeClasses(d, 20); err != nil && !errors.Is(err, ErrCorrupt) {
			t.Fatal(err)
		}
	})
}

// A tile that arrives next to an old one gets a correct overview. The builder read the margin of the old tile before, so it
// knew that the new tile did not exist.
func TestNewTile(t *testing.T) {
	dir, st := testStore(t)
	id := ridgeline.TileID{E: 31, N: 32}
	b, err := os.ReadFile(id.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(id.Path(dir)); err != nil {
		t.Fatal(err)
	}
	files := t.TempDir()
	e := start(t, st, files)
	ready(t, e)
	for wait := time.Now(); ; time.Sleep(20 * time.Millisecond) { // the pack needs the margin
		if _, err := os.Stat(packPath(files, ridgeline.TileID{E: 30, N: 32})); err == nil {
			break
		}
		if time.Since(wait) > time.Minute {
			t.Fatal("no pack")
		}
	}
	if err := ridgeline.WriteTile(dir, id, b); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.Refresh(); !ok || err != nil {
		t.Fatal("the new tile was not found:", err)
	}
	ready(t, e)
	corner := id.Bounds()
	x, err := e.Tile(t.Context(), Key{5, uint16(corner.MinE / Size / 32), uint16(corner.MaxN / Size / 32)})
	if err != nil || len(x.Plane[Terrain]) == 0 {
		t.Error("the new tile has no overview:", err)
	}
	r, ok := e.Relief(id)
	if !ok || r == nil || r.Terrain[0] == ridgeline.NoRelief {
		t.Error("the new tile has no relief")
	}
	if h, ok := e.Homes(id); !ok || h == nil {
		t.Error("the new tile has no numbers of buildings")
	}
	// An empty overview from an older version is repaired.
	i, err := os.Stat(id.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	s := stamp{i.Size(), i.ModTime().UnixNano()}
	l, err := loadOverview(files, id, s)
	if err != nil {
		t.Fatal(err)
	}
	for k := range l.terrain {
		l.terrain[k] = noData
	}
	const n = overviewSize * overviewSize
	l.relief = &ridgeline.Relief{Solid: make([]uint8, n), Crown: make([]uint8, n), Trees: make([]uint8, n)}
	l.homes = make([]uint8, n)
	if err := os.WriteFile(overviewPath(files, id), l.bytes(s), 0o644); err != nil {
		t.Fatal(err)
	}
	if l, _, err := e.prepare(t.Context(), st, id, s); err != nil || examine(st, id, l) != nil {
		t.Error("the empty overview stays:", err)
	}
}

// A change of one tile keeps what comes from the other tiles, and nothing else.
func TestRefresh(t *testing.T) {
	dir, st := testStore(t)
	e := start(t, st, t.TempDir())
	ready(t, e)
	west, east := ridgeline.TileID{E: 30, N: 32}, ridgeline.TileID{E: 31, N: 32}
	b := east.Bounds()
	x, y := int(b.MinE)/Size, int(b.MaxN)/Size-1
	keys := []Key{{0, uint16(x + 1), uint16(y)}, {0, uint16(x), uint16(y)}, {6, uint16(x >> 6), uint16(y >> 6)}} // the last two need the west tile
	var old [3]*Tile
	for i, k := range keys {
		var err error
		if old[i], err = e.Tile(t.Context(), k); err != nil || len(old[i].Plane[Terrain]) == 0 {
			t.Fatal("no tile:", err)
		}
	}
	r, _ := e.Relief(east)
	w, _ := e.Relief(west)
	if err := os.Chtimes(west.Path(dir), time.Now(), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.Refresh(); !ok || err != nil {
		t.Fatal("the change was not found:", err)
	}
	ready(t, e)
	for i, k := range keys {
		v, err := e.Tile(t.Context(), k)
		if err != nil || (v == old[i]) != (i == 0) || !bytes.Equal(v.Plane[Terrain], old[i].Plane[Terrain]) {
			t.Errorf("tile %v: %v, the same: %v", k, err, v == old[i])
		}
	}
	if v, _ := e.Relief(east); v == nil || v != r {
		t.Error("the relief of the other tile was lost")
	}
	if v, _ := e.Relief(west); v == nil || v == w {
		t.Error("the relief of the new tile is old")
	}
}

// The fine levels stay below the limit of the memory, and the levels in use stay.
func TestFineLevels(t *testing.T) {
	_, st := testStore(t)
	e, err := New(st, Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	o := (&layer{overviewSize, make([]int16, overviewSize*overviewSize), make([]uint16, overviewSize*overviewSize), make([]uint8, overviewSize*overviewSize), make([]uint8, overviewSize*overviewSize/4), nil, nil}).levels()
	first := ridgeline.TileID{}
	e.ready[first], e.tiles[first] = o, stamp{}
	for i := range 100 {
		e.keep(ridgeline.TileID{E: i}, o, overviewLevel)
		if l, wait := e.level(first, coarseLevel-1); l == nil || wait {
			t.Fatal("a level in use is gone after", i)
		}
		size := 0
		for _, f := range e.fine {
			size += f.l.size()
		}
		if size != e.fineMem || size > mostFine {
			t.Fatalf("%d bytes, expected %d", size, e.fineMem)
		}
	}
}

// Without a place for the files, the engine still makes all levels.
func TestReadOnly(t *testing.T) {
	_, st := testStore(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var reports atomic.Int32
	e, err := New(st, Options{Dir: filepath.Join(file, "overview"), Report: func(string, ...any) { reports.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); e.Run(ctx) }()
	defer func() { stop(); <-done }()
	ready(t, e)
	b, ok := e.Bounds()
	if !ok || reports.Load() == 0 {
		t.Fatal(ok, reports.Load())
	}
	for _, level := range []uint8{packLevel, overviewLevel, MaxLevel} {
		s := float64(int(Size) << level)
		v, err := e.Tile(t.Context(), Key{level, uint16((b.MinE + b.MaxE) / 2 / s), uint16((b.MinN + b.MaxN) / 2 / s)})
		if err != nil || v.Partial || len(v.Plane[0]) == 0 {
			t.Errorf("level %d: %v", level, err)
		}
	}
}

func TestSmoothLimit(t *testing.T) {
	const n = 261
	v := make([]int32, n*n)
	for i := range v {
		v[i] = int32(i*7919%4001) - 2000
	}
	for _, limit := range []int32{0, 3, 50} {
		w, err := decodeSmooth(appendSmooth(nil, v, n, 3, limit), n, 3)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(v, w, func(a, b int32) bool { return max(a-b, b-a) <= limit }) {
			t.Error("the error is larger than", limit)
		}
	}
}

// After a change of a neighbour, the engine makes only the tiles at that side again. The files must be the same as new ones.
func TestPacks(t *testing.T) {
	dir, st := testStore(t)
	finish := func(e *Engine) {
		t.Helper()
		for wait := time.Now(); ; time.Sleep(20 * time.Millisecond) {
			e.mu.Lock()
			n := len(e.tiles) - len(e.packed)
			e.mu.Unlock()
			if n == 0 {
				return
			}
			if time.Since(wait) > time.Minute {
				t.Fatal("no packs")
			}
		}
	}
	files, fresh := t.TempDir(), t.TempDir()
	e := start(t, st, files)
	finish(e)
	east := ridgeline.TileID{E: 31, N: 32}
	first, err := os.ReadFile(packPath(files, east))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ridgeline.TileID{E: 30, N: 32}.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.Refresh(); !ok || err != nil {
		t.Fatal("the change was not found:", err)
	}
	finish(e)
	finish(start(t, st, fresh))
	for _, path := range []string{packPath("", east), overviewPath("", east)} {
		a, e1 := os.ReadFile(filepath.Join(files, path))
		b, e2 := os.ReadFile(filepath.Join(fresh, path))
		if e1 != nil || e2 != nil || !bytes.Equal(a, b) || bytes.Equal(a, first) {
			t.Error("different files:", path, e1, e2)
		}
	}
	var a, b around
	b[3] = stamp{1, 1} // in the west
	b[8] = stamp{1, 1} // in the north-east
	n := 0
	for i := range packSide * packSide {
		if !a.same(b, i%packSide, i/packSide) {
			n++
		}
	}
	if n != packSide+1 {
		t.Error(n, "tiles need the neighbours")
	}
}

// The cells of a coarser level come from the finer one, and they must be the same as those from the block.
func TestCoarser(t *testing.T) {
	_, st := testStore(t)
	cur := st.Cursor()
	defer cur.Close()
	corner := ridgeline.TileID{E: 31, N: 32}.Bounds()
	a, b := new(cells), new(cells)
	area := ridgeline.Bounds{MinE: corner.MinE - 500, MinN: corner.MaxN - side - 100, MaxE: corner.MinE + 500, MaxN: corner.MaxN}
	n, partial := 0, 0
	for q, err := range cur.Blocks(t.Context(), area) {
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.reduce(q, maskLevel); err != nil {
			t.Fatal(err)
		}
		for level := maskLevel + 1; level <= blockShift; level++ {
			a.coarser()
			if _, err := b.reduce(q, level); err != nil {
				t.Fatal(err)
			}
			m := 1 << (2 * (blockShift - level))
			if !slices.Equal(a.t[:m], b.t[:m]) || !slices.Equal(a.o[:m], b.o[:m]) || !slices.Equal(a.m[:m], b.m[:m]) || !slices.Equal(a.c[:m], b.c[:m]) {
				t.Fatalf("block %v %v: level %d is different", q.E, q.N, level)
			}
		}
		if n++; q.Partial() {
			partial++
		}
	}
	if n == 0 || partial == 0 {
		t.Error(n, "blocks,", partial, "with places without data")
	}
}
