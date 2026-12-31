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

// sketch has one cell of each 4 x 4 m of a block. It is approximately 9 times smaller than a decoded block, so calculations with
// many long paths do not decode the same blocks again and again.
type sketch struct {
	base    int32                           // cm
	terrain [sketchSide * sketchSide]int16  // cm above the base
	above   [sketchSide * sketchSide]uint16 // surface - terrain, cm
	object  [sketchSide * sketchSide]uint16 // cm
	kind    [sketchSide * sketchSide]SourceKind
	class   [sketchSide * sketchSide]uint8
	density [sketchSide * sketchSide]uint8 // of 254, noDensity = unknown
}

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
	if errors.Is(err, ErrNoData) {
		return o, nil
	}
	if err != nil {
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
	if o.Kind = s.kind[i]; o.Kind == NoData {
		return o, nil
	}
	o.Terrain, o.Object = float64(s.base+int32(s.terrain[i]))/100, float64(s.object[i])/100
	o.Surface = float64(s.base+int32(s.terrain[i])+int32(s.above[i])) / 100
	if s.class[i] != noClass {
		o.Class = int32(s.class[i])
	}
	if s.density[i] != noDensity {
		o.Density = float64(s.density[i]) / 254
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
	// The block does not go into the cache of blocks, because its next user is the sketch.
	b := &c.own[0]
	if c.st.cache == nil || c.st.cache.peek(r, k) == nil {
		b.r = nil
		if c.cur == b {
			c.cur = nil
		}
		if err := r.decode(k, b, nil, &c.scratch); err != nil {
			b.r = nil
			return nil, err
		}
		c.decoded++
	} else {
		b = c.st.cache.peek(r, k)
	}
	s, err := c.sketchOfBlock(b)
	if err != nil {
		return nil, err
	}
	if c.st.sketch != nil {
		c.st.sketch.put(r, k, s)
	}
	return s, nil
}

// sketchOfBlock makes the sketch of a decoded block.
func (c *Cursor) sketchOfBlock(b *Block) (*sketch, error) {
	r, k := b.r, b.k
	s := &sketch{base: b.Terrain(BlockSize/2, BlockSize/2)}
	class, err := c.bandBlock(r, k, LandCover)
	hasClass := err == nil
	if err != nil && !errors.Is(err, ErrNoData) {
		return nil, err
	}
	var density bandCells
	hasDensity := false
	if b.mode > 0 { // only objects need the density
		density, err = c.bandBlock(r, k, TreeDensity)
		hasDensity = err == nil
		if err != nil && !errors.Is(err, ErrNoData) {
			return nil, err
		}
	}
	for i := range s.terrain {
		x, y := i%sketchSide*SketchStep+SketchStep/2, i/sketchSide*SketchStep+SketchStep/2
		s.class[i], s.density[i] = noClass, noDensity
		if s.kind[i] = b.Source(x, y).Kind; s.kind[i] == NoData {
			continue
		}
		t := b.Terrain(x, y)
		s.terrain[i], s.above[i], s.object[i] = int16(max(math.MinInt16, min(math.MaxInt16, t-s.base))), uint16(min(math.MaxUint16, max(0, b.Surface(x, y)-t))), uint16(min(math.MaxUint16, b.Obstacle(x, y)))
		if hasClass {
			s.class[i] = uint8(class.at(x, y))
		}
		if !hasDensity || s.object[i] == 0 {
			continue
		}
		d := b.density(x, y)
		if v := density.at(x, y); v != DensityFromObstacles {
			d = float64(v) / densityLevels
		}
		s.density[i] = uint8(math.Round(d * 254))
	}
	return s, nil
}
