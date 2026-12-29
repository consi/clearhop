package ridgeline

import (
	"context"
	"errors"
	"math"
	"slices"
)

// better compares a block of two tiles: more data first, then the smaller error, then the newer survey. It returns true if the
// block of t is better than the block of u.
func (t *tile) better(u *tile, k int) bool {
	rank := func(t *tile) (holes int, sigma float64, year int) {
		for _, i := range []uint8{t.src.a[k], t.src.b[k]} {
			if i == noSecond {
				continue
			}
			s := &t.src.src[i]
			if s.Kind == NoData {
				holes++
				continue
			}
			sigma = math.Max(sigma, s.Sigma())
			if year == 0 || s.Year < year {
				year = s.Year
			}
		}
		if holes > 0 && t.src.b[k] == noSecond {
			holes = 2 // no data at all
		}
		return
	}
	h, s, y := rank(t)
	h2, s2, y2 := rank(u)
	switch {
	case h != h2:
		return h < h2
	case s != s2:
		return s < s2
	}
	return y > y2
}

// MergeTiles adds the blocks of a tile to another version of the same tile. Each block comes from the tile with the better data;
// if they are equal, base wins. The blocks keep their exact values. The only exception is a seam between different surveys:
// blocks there can share terrain posts that do not agree, and then the block of add is encoded again. The result is base, and
// changed is 0, if add has nothing better.
func MergeTiles(ctx context.Context, base, add []byte) (d []byte, changed int, err error) {
	a, err := parseTile(base, true)
	if err != nil {
		return nil, 0, err
	}
	b, err := parseTile(add, true)
	if err != nil {
		return nil, 0, err
	}
	if a.w != tileBlocks || a.h != tileBlocks || a.w != b.w || a.h != b.h || a.e0 != b.e0 || a.n0 != b.n0 || a.om != b.om || a.cellMM != b.cellMM || len(a.prof) != len(b.prof) {
		return nil, 0, errors.New("ridgeline: the tiles have different layouts")
	}
	spec := TileSpec{origin: make([]*tile, a.w*a.h), CellSource: make([]uint8, a.w*a.h*64), w: a.w, h: a.h, e0: int(a.e0), n0: int(a.n0)}
	for i, p := range Profiles {
		if len(a.prof) != len(Profiles) || a.prof[i] != p.coded() || b.prof[i] != p.coded() {
			return nil, 0, errors.New("ridgeline: the tiles have different precision profiles")
		}
	}
	pick := make([]*tile, a.w*a.h) // nil = no data; such blocks must not set terrain posts
	for k := range pick {
		if a.void(k) && b.void(k) {
			continue
		}
		if pick[k] = a; b.better(a, k) {
			pick[k] = b
			changed++
		}
	}
	if changed == 0 {
		return base, 0, nil
	}
	defer guard(&err, "tile") // the posts panic if they are damaged
	copy(spec.origin, pick)
	nx := a.nx
	first := make([]*tile, nx*a.ny) // the blocks of a set the posts first
	for _, t := range []*tile{a, b} {
		for k, p := range pick {
			if p != t {
				continue
			}
			x, y := k%a.w*8, k/a.w*8
			for j := range 81 {
				i := (y+j/9)*nx + x + j%9
				if t == a {
					first[i] = a
				} else if first[i] == a && a.post(i%nx, i/nx) != b.post(i%nx, i/nx) {
					spec.origin[k] = nil
				}
			}
		}
	}
	// Only the sources of blocks with a new encoding. The encoder adds the sources of the other blocks. Thus the list does not
	// grow with each merge.
	spec.Sources = []Source{{Kind: NoData}}
	const void = 0
	source := func(s Source) uint8 { // a tile has at most 254 sources, so the index is never too large
		i := slices.Index(spec.Sources, s)
		if s.Kind == NoData {
			i = void
		}
		if i < 0 {
			i = len(spec.Sources)
			spec.Sources = append(spec.Sources, s)
		}
		return uint8(i)
	}
	for k, o := range spec.origin {
		for i := range 64 {
			c := &spec.CellSource[(k/a.w*8+i/8)*a.w*8+k%a.w*8+i%8]
			if pick[k] == nil {
				*c = void
			} else if o == nil {
				*c = source(b.src.src[b.src.id(k, i%8*8, i/8*8)])
			}
		}
	}
	for _, t := range []*tile{a, b} {
		for _, s := range t.opt {
			if t == b && hasBand(spec.Bands, s.Tag) {
				continue
			}
			v, err := mergeBand(s.Tag, pick)
			if err != nil {
				return nil, 0, err
			}
			spec.Bands = append(spec.Bands, v)
		}
	}
	d, _, err = EncodeTile(ctx, spec, mergedRaster(pick))
	return d, changed, err
}

// void reports whether a block has no data.
func (t *tile) void(k int) bool {
	return t.src.src[t.src.a[k]].Kind == NoData && t.src.b[k] == noSecond
}

func hasBand(l []Section, tag string) bool {
	for _, s := range l {
		if s.Tag == tag {
			return true
		}
	}
	return false
}

// mergeBand joins a band. A tile without the band gives zeros.
func mergeBand(tag string, pick []*tile) (Section, error) {
	bands := map[*tile]*band{}
	var like *band
	for _, t := range pick {
		if _, ok := bands[t]; ok || t == nil {
			continue
		}
		b, err := t.band(tag)
		if err != nil && !errors.Is(err, ErrNoData) {
			return Section{}, err
		}
		if bands[t] = b; b != nil && like == nil {
			like = b
		}
	}
	if like == nil {
		return EncodeBand(tag, "", Levels, 1, len(pick), func(_ int, d []int32) { d[0] = 0 })
	}
	var failed error
	codec := like.codec
	if codec == bandDense {
		codec = Levels
	}
	s, err := EncodeBand(tag, like.unit, codec, like.n, len(pick), func(k int, d []int32) {
		clear(d)
		if b := bands[pick[k]]; b != nil && b.n == like.n {
			if err := b.decode(k, d); err != nil {
				failed = err
				clear(d)
			}
		}
	})
	return s, errors.Join(failed, err)
}

// mergedRaster gives the decoded heights of the selected tiles.
type mergedRaster []*tile

func (m mergedRaster) Rows(ctx context.Context, y0, y1 int, terrain, obstacle []int32) error {
	var b Block
	var s [gridN * gridN]int32
	const w = tileBlocks
	for k := y0 / BlockSize * w; k < (y1+BlockSize-1)/BlockSize*w; k++ {
		if k%w == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if m[k] == nil {
			b.ground, b.mode = [gridN * gridN]int32{}, 0
		} else if err := m[k].decode(k, &b, nil, &s); err != nil {
			return err
		}
		top := k / w * BlockSize
		for y := max(y0, top); y < min(y1, top+BlockSize); y++ {
			o := (y-y0)*w*BlockSize + k%w*BlockSize
			for x := range BlockSize {
				terrain[o+x], obstacle[o+x] = b.Terrain(x, y-top), b.Obstacle(x, y-top)
			}
		}
	}
	return nil
}
