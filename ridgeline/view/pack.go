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

// packStamp identifies the versions of a store tile and its neighbours, because the margins of the tiles come from them. The
// caller holds e.mu.
func (e *Engine) packStamp(id ridgeline.TileID) uint64 {
	b := []byte{}
	for i := range 9 {
		s := e.tiles[ridgeline.TileID{E: id.E - 1 + i%3, N: id.N - 1 + i/3}]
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

// buildPack makes the pack of a store tile, if the file is not there.
func (e *Engine) buildPack(ctx context.Context, st *ridgeline.Store, id ridgeline.TileID, stamp uint64) error {
	path := packPath(e.o.Dir, id)
	if f, err := os.Open(path); err == nil {
		_, err = packHeader(f, stamp)
		f.Close()
		if err == nil {
			return nil
		}
	}
	var tiles [packSide * packSide]*Tile
	errs := make([]error, len(tiles))
	next := make(chan int, len(tiles))
	for i := range tiles {
		next <- i
	}
	close(next)
	var wg sync.WaitGroup
	for range max(1, cap(e.room)/2) { // the other processors stay free for the user
		wg.Add(1)
		go func() {
			defer wg.Done()
			cur := st.Cursor()
			defer cur.Close()
			for i := range next {
				r, err := read(ctx, cur, Key{packLevel, uint16(id.E*packSide + i%packSide), uint16(id.N*packSide + i/packSide)})
				if errs[i] = err; err != nil {
					return
				}
				tiles[i] = r.encode(packLevel)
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
