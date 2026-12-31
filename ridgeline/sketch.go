package ridgeline

import (
	"errors"
	"math"
)

// SketchStep is the distance in metres between the cells that a sketch has.
const SketchStep = 4

const sketchSide = BlockSize / SketchStep

// noClass shows that a tile has no land cover or no tree density.
const noClass, noDensity = 255, 255

// sketch has one cell of each 4 x 4 m of a block. It is approximately 15 times smaller than a decoded block, so calculations with
// many long paths do not decode the same blocks again and again.
type sketch struct {
	base    int32                           // cm
	floor   uint16                          // surface - terrain of a cell without an object, cm
	kinds   [2]SourceKind                   // of the main and of the second source
	second  uint64                          // the 8 m cells of the second source, see sourceMap
	terrain [sketchSide * sketchSide]int16  // cm above the base
	object  [sketchSide * sketchSide]uint16 // cm
	class   [sketchSide * sketchSide]uint8
	density [8 * 8]uint8 // of 254, in cells of 8 m; noDensity = unknown or no object
}

// kind returns the kind of the source of cell i.
func (s *sketch) kind(i int) SourceKind { return s.kinds[s.second>>sketchEight(i)&1] }

// above returns surface - terrain of cell i in cm.
func (s *sketch) above(i int) int32 {
	if s.object[i] > 0 {
		return int32(s.object[i])
	}
	return int32(s.floor)
}

// sketchEight returns the 8 m cell of cell i. Both are in raster order.
func sketchEight(i int) int { return i/(2*sketchSide)*8 + i%sketchSide/2 }

// voidSketch is the sketch of all blocks without data.
var voidSketch sketch

// SketchSample is a sample with the values of the bands at the same place.
type SketchSample struct {
	Sample          // Sigma is not known, so it is +Inf
	Class   int32   // LandCover, or below 0 if the tile does not have it
	Density float64 // see Cursor.Density, or below 0 if it is not known or there is no object
}

// Sketch returns the values of a cell that is less than 4 m from p in each direction. Use it if the distance between samples is
// SketchStep or more. Then the result is as good as the one of At, because no sample shows what is between the samples.
func (c *Cursor) Sketch(p Point) (o SketchSample, err error) {
	o = SketchSample{Sample: Sample{Point: p, Sigma: math.Inf(1)}, Class: -1, Density: -1}
	r, k, x, y, err := c.locate(p)
	if err != nil {
		if errors.Is(err, ErrNoData) {
			err = nil
		}
		return o, err
	}
	s := c.lastSketch
	if s == nil || c.sketchOf != (cacheKey{r, int32(k)}) {
		if s, err = c.loadSketch(r, k); err != nil {
			return o, err
		}
		c.lastSketch, c.sketchOf = s, cacheKey{r, int32(k)}
	}
	i := y/SketchStep*sketchSide + x/SketchStep
	if o.Kind = s.kind(i); o.Kind == NoData {
		return o, nil
	}
	o.Terrain, o.Object = float64(s.base+int32(s.terrain[i]))/100, float64(s.object[i])/100
	o.Surface = float64(s.base+int32(s.terrain[i])+s.above(i)) / 100
	if s.class[i] != noClass {
		o.Class = int32(s.class[i])
	}
	if d := s.density[sketchEight(i)]; d != noDensity && s.object[i] > 0 {
		o.Density = float64(d) / 254
	}
	return o, nil
}

func (c *Cursor) loadSketch(r *tile, k int) (*sketch, error) {
	if c.st.sketch != nil {
		if s := c.st.sketch.get(r, k); s != nil {
			return s, nil
		}
	}
	if r.void(k) {
		return &voidSketch, nil
	}
	var b *Block
	if c.st.cache != nil {
		if b = c.st.cache.peek(r, k); b != nil {
			defer c.st.letGo(b)
		}
	}
	switch {
	case b != nil:
	case c.st.cache == nil:
		var err error
		if b, err = c.load(r, k); err != nil {
			return nil, err
		}
	default: // The block does not go into the cache of blocks, because its next user is the sketch.
		b = &c.own[0]
		if err := r.decodeCells(k, b, nil, SketchStep/2); err != nil {
			return nil, err
		}
		c.decoded++
	}
	s := new(sketch)
	if err := c.sketchOfBlock(b, s); err != nil {
		return nil, err
	}
	if c.st.sketch != nil {
		c.st.sketch.put(r, k, s)
	}
	return s, nil
}

// sketchOfBlock writes the sketch of a decoded block to s.
func (c *Cursor) sketchOfBlock(b *Block, s *sketch) error {
	r, k := b.r, b.k
	*s = sketch{base: b.Terrain(BlockSize/2, BlockSize/2), floor: uint16(min(math.MaxUint16, b.floor))}
	src := r.src
	s.kinds[0] = src.src[src.a[k]].Kind
	if src.b[k] != noSecond {
		s.kinds[1], s.second = src.src[src.b[k]].Kind, src.mask[k]
	}
	for i := range s.density {
		s.density[i] = noDensity
	}
	class, err := c.bandBlock(r, k, LandCover)
	hasClass := err == nil
	if err != nil && !errors.Is(err, ErrNoData) {
		return err
	}
	var density bandCells
	hasDensity := false
	if b.mode > 0 { // only objects need the density
		density, err = c.bandBlock(r, k, TreeDensity)
		hasDensity = err == nil
		if err != nil && !errors.Is(err, ErrNoData) {
			return err
		}
	}
	for i := range s.terrain {
		x, y := i%sketchSide*SketchStep+SketchStep/2, i/sketchSide*SketchStep+SketchStep/2
		s.class[i] = noClass
		if s.kind(i) == NoData {
			continue
		}
		s.terrain[i], s.object[i] = int16(max(math.MinInt16, min(math.MaxInt16, b.Terrain(x, y)-s.base))), uint16(min(math.MaxUint16, b.Obstacle(x, y)))
		if hasClass {
			s.class[i] = uint8(class.at(x, y))
		}
		if q := &s.density[sketchEight(i)]; hasDensity && s.object[i] > 0 && *q == noDensity {
			v, d := density.at(x, y), 0.
			if v == DensityFromObstacles {
				d = b.density(x, y)
			} else {
				d = float64(v) / densityLevels
			}
			*q = uint8(math.Round(d * 254))
		}
	}
	return nil
}
