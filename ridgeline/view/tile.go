package view

import (
	"encoding/binary"
	"slices"
)

// Plane is one kind of data in a tile. The planes are separate, so a reader gets only what it shows.
type Plane uint8

const (
	Terrain Plane = iota // height of the ground
	Objects              // height of trees and buildings above the ground
	Cover                // land cover, see ridgeline.Class
	Quality              // terrain error
	Planes  = 4
)

// Tile has the encoded planes of a tile. An empty plane has no data.
type Tile struct {
	Plane [Planes][]byte
	// Partial tells that the overviews of some store tiles are not ready, so the tile will change.
	Partial bool
}

func (t *Tile) size() (n int) {
	for _, p := range t.Plane {
		n += len(p)
	}
	return n + 128
}

// The largest error of the terrain and of the objects at each level, in cm. The terrain error changes the slope of a cell by
// approximately 1 % or less, which shading does not show.
var (
	terrainLimit = [MaxLevel + 1]int32{5, 6, 10, 18, 32, 50, 80, 120, 180, 250, 350}
	objectLimit  = [MaxLevel + 1]int32{50, 80, 120, 170, 200, 200, 200, 200, 200, 200, 200}
)

func (r *raster) encode(level int) *Tile {
	o := &Tile{Partial: r.partial}
	if !slices.Contains(r.mask.v, 1) {
		return o
	}
	o.Plane[Terrain] = appendMasked(nil, &r.mask, &r.terrain, terrainLimit[level])
	if limit := objectLimit[level]; slices.ContainsFunc(r.object.v, func(v int32) bool { return v > limit }) {
		o.Plane[Objects] = appendSmooth(nil, r.object.v, r.object.n, Apron, limit)
	}
	if slices.ContainsFunc(r.class.v, func(v int32) bool { return v != 0 }) {
		o.Plane[Cover] = appendClasses(nil, r.class.v, r.class.n)
	}
	o.Plane[Quality] = appendClasses(nil, r.quality.v, r.quality.n)
	return o
}

// appendMasked encodes heights that can have places without data. The mask comes first, with its length, and the length is 0 if
// all places have data.
func appendMasked(dst []byte, mask, g *grid, limit int32) []byte {
	var m []byte
	if slices.Contains(mask.v, 0) {
		m = appendClasses(nil, mask.v, mask.n)
	}
	dst = append(binary.AppendUvarint(dst, uint64(len(m))), m...)
	fill(g.v, g.n)
	return appendSmooth(dst, g.v, g.n, g.apron, limit)
}

// fill gives a height to the places without data, so they are cheap to encode.
func fill(v []int32, n int) {
	first := slices.IndexFunc(v, func(h int32) bool { return h != noHeight })
	if first < 0 {
		clear(v)
		return
	}
	last := v[first]
	for i := range v {
		if i%n == 0 && i > 0 {
			last = v[i-n]
		}
		if v[i] == noHeight {
			v[i] = last
		}
		last = v[i]
	}
}
