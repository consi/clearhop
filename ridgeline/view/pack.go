package view

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/consi/clearhop/ridgeline"
)

// A pack has the finished tiles of level 4 for one store tile. This level needs 4000 blocks for each tile, which is too slow
// while a user moves the map, and the overviews start at level 5.
const (
	packLevel = overviewLevel - 1
	packSide  = ridgeline.TileSize / (Size << packLevel)
	packMagic = "LPPK\x03" // the last byte changes with the limits of the errors, too
	packHead  = len(packMagic) + 8 + packSide*packSide*Planes*4 + 4
)

func packPath(dir string, id ridgeline.TileID) string {
	return filepath.Join(dir, strconv.Itoa(id.E), strconv.Itoa(id.N)+".lpp")
}

// around has the versions of a store tile and its neighbours, from the south-west, because the margins of the tiles come from them.
type around [9]stamp

// around returns the present versions. The caller holds e.mu.
func (e *Engine) around(id ridgeline.TileID) (o around) {
	for i := range o {
		o[i] = e.tiles[ridgeline.TileID{E: id.E - 1 + i%3, N: id.N - 1 + i/3}]
	}
	return
}

// same reports whether tile x, y of a pack is equal in two versions. Only the tiles at the sides use the neighbours.
func (a around) same(b around, x, y int) bool {
	for i := range a {
		dx, dy := i%3-1, i/3-1
		if (dx == 0 || x == (packSide-1)*(dx+1)/2) && (dy == 0 || y == (packSide-1)*(dy+1)/2) && a[i] != b[i] {
			return false
		}
	}
	return true
}

// sum identifies the versions in the file.
func (a around) sum() uint64 {
	b := []byte{}
	for _, s := range a {
		b = binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(b, uint64(s.size)), uint64(s.time))
	}
	return uint64(crc32.ChecksumIEEE(b))<<32 | uint64(crc32.Checksum(b, crc32.MakeTable(crc32.Castagnoli)))
}

// packHeader reads the lengths of the planes, and it examines that the pack belongs to the present data.
func packHeader(f *os.File, stamp uint64) ([]byte, error) {
	h := make([]byte, packHead)
	if _, err := f.ReadAt(h, 0); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	if string(h[:len(packMagic)]) != packMagic || crc32.ChecksumIEEE(h[:packHead-4]) != le.Uint32(h[packHead-4:]) {
		return nil, ErrCorrupt
	}
	if le.Uint64(h[len(packMagic):]) != stamp {
		return nil, errors.New("view: old pack")
	}
	return h[len(packMagic)+8 : packHead-4], nil
}

// readPack reads one tile. The decoder of the reader finds damage in the planes.
func readPack(path string, stamp uint64, x, y int) (*Tile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h, err := packHeader(f, stamp)
	if err != nil {
		return nil, err
	}
	at, want := int64(packHead), (y*packSide+x)*Planes
	size := func(i int) int { return int(binary.LittleEndian.Uint32(h[4*i:])) }
	for i := range want {
		at += int64(size(i))
	}
	n := 0
	for i := range Planes {
		n += size(want + i)
	}
	b := make([]byte, n)
	if _, err := f.ReadAt(b, at); err != nil {
		return nil, err
	}
	t := &Tile{}
	for i := range t.Plane {
		k := size(want + i)
		t.Plane[i], b = b[:k:k], b[k:]
	}
	return t, nil
}

// packCells has the cells of a complete store tile at the level of the packs, 8 MB. The builder of an overview has all blocks in
// its hands, so it makes the cells for the pack at the same time.
type packCells struct {
	id      ridgeline.TileID
	terrain []int32  // cm
	object  []uint16 // cm
	mask    []uint8
	class   []uint8
	quality []uint8 // side of 64 m
}

const (
	packCellSide = ridgeline.TileSize >> packLevel
	packBlock    = ridgeline.BlockSize >> packLevel // cells on the side of a block
)

func newPackCells(id ridgeline.TileID) *packCells {
	const n, m = packCellSide, packCellSide / packBlock
	o := &packCells{id, make([]int32, n*n), make([]uint16, n*n), make([]uint8, n*n), make([]uint8, n*n), make([]uint8, m*m)}
	for i := range o.terrain {
		o.terrain[i] = noHeight
	}
	for i := range o.quality {
		o.quality[i] = 255
	}
	return o
}

// add keeps the cells of the block x, y. The blocks do not touch the same cells, so all goroutines can do it at the same time.
func (p *packCells) add(q *ridgeline.Block, c *cells, x, y int) error {
	classes, err := c.reduce(q, packLevel)
	if err != nil {
		return err
	}
	for i := range packBlock * packBlock {
		k := (y*packBlock+i/packBlock)*packCellSide + x*packBlock + i%packBlock
		p.terrain[k], p.object[k], p.mask[k] = c.t[i], uint16(c.o[i]), uint8(c.m[i])
		if classes {
			p.class[k] = uint8(c.c[i])
		}
	}
	p.quality[y*packCellSide/packBlock+x] = q.ErrorCode()
	return nil
}

// raster makes tile k. Only the margin outside the store tile comes from the blocks.
func (p *packCells) raster(ctx context.Context, cur *ridgeline.Cursor, k Key) (*raster, error) {
	r := newRaster(packLevel)
	b, t := k.Bounds(), p.id.Bounds()
	x, y := int(t.MinE-b.MinE)>>packLevel, int(b.MaxN-t.MaxN)>>packLevel
	lay(&r.terrain, p.terrain, packCellSide, x, y, func(v int32) int32 { return v })
	lay(&r.object, p.object, packCellSide, x, y, func(v uint16) int32 { return int32(v) })
	same := func(v uint8) int32 { return int32(v) }
	lay(&r.mask, p.mask, packCellSide, x, y, same)
	lay(&r.class, p.class, packCellSide, x, y, same)
	lay(&r.quality, p.quality, packCellSide/packBlock, x/packBlock, y/packBlock, same)
	all := k.source()
	for _, id := range ridgeline.TilesIn(all) {
		if id == p.id {
			continue
		}
		t := id.Bounds()
		if err := r.blocks(ctx, cur, k, ridgeline.Bounds{MinE: max(all.MinE, t.MinE), MinN: max(all.MinN, t.MinN), MaxE: min(all.MaxE, t.MaxE), MaxN: min(all.MaxN, t.MaxN)}); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// buildPack makes the pack of a store tile, if the file is not there. It uses the cells if there are any. The tiles of the old
// pack that did not change go to the new one.
func (e *Engine) buildPack(ctx context.Context, st *ridgeline.Store, id ridgeline.TileID, now around, fine *packCells) error {
	path, stamp := packPath(e.o.Dir, id), now.sum()
	if f, err := os.Open(path); err == nil {
		_, err = packHeader(f, stamp)
		f.Close()
		if err == nil {
			return nil
		}
	}
	e.mu.Lock()
	old, exists := e.packOf[id]
	e.mu.Unlock()
	var tiles [packSide * packSide]*Tile
	errs := make([]error, len(tiles))
	next := make(chan int, len(tiles))
	for i := range tiles {
		x, y := i%packSide, i/packSide
		if exists && old.same(now, x, y) {
			if t, err := readPack(path, old.sum(), x, y); err == nil {
				tiles[i] = t
				continue
			}
		}
		next <- i
	}
	close(next)
	workers := max(1, cap(e.room)/2) // the other processors stay free for the user
	if fine != nil {
		workers = max(1, cap(e.room)-1) // a short work, and the next overview waits for it
	}
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cur := st.Cursor()
			defer cur.Close()
			for i := range next {
				k := Key{packLevel, uint16(id.E*packSide + i%packSide), uint16(id.N*packSide + i/packSide)}
				var r *raster
				var err error
				if fine != nil {
					r, err = fine.raster(ctx, cur, k)
				} else {
					r, err = read(ctx, cur, k)
				}
				if errs[i] = err; err != nil {
					return
				}
				tiles[i] = r.encode(packLevel)
				rasters.Put(r)
			}
		}()
	}
	wg.Wait()
	if err := errors.Join(append(errs, ctx.Err())...); err != nil {
		return fmt.Errorf("pack of tile %v: %w", id, err)
	}
	le := binary.LittleEndian
	o := le.AppendUint64([]byte(packMagic), stamp)
	for _, t := range tiles {
		for _, p := range t.Plane {
			o = le.AppendUint32(o, uint32(len(p)))
		}
	}
	o = le.AppendUint32(o, crc32.ChecksumIEEE(o))
	for _, t := range tiles {
		for _, p := range t.Plane {
			o = append(o, p...)
		}
	}
	return ridgeline.WriteFileAtomic(path, o)
}
