package ridgeline

import (
	"math"
	"math/bits"
)

// ReliefStep is the side in metres of the cells of a relief.
const ReliefStep = 32

const (
	reliefSide = BlockSize / ReliefStep  // cells on the side of a block
	reliefPart = ReliefStep / SketchStep // samples on the side of a cell
)

// ReliefSize is the number of cells on the side of the relief of a tile.
const ReliefSize = TileSize / ReliefStep

// ReliefCell shows what a path meets in a square of 32 x 32 m. All heights are in cm.
type ReliefCell struct {
	Data    bool
	Terrain int32   // mean height of the terrain
	Solid   int32   // top of the terrain and the buildings, above Terrain
	Crown   int32   // top of all objects, above Terrain
	Trees   float64 // part of a path that is in the crowns, 0 to 1
	// Buildings has a bit for each place of 4 x 4 m with a building, in raster order. See CountBuildings.
	Buildings uint64
}

// Relief calculates the relief of a block, in raster order. The tops are not the highest points of a cell, because a path does
// not go through all of it. They are the mean of the highest points on the rows, or on the columns if this is larger. So a thin wall
// has its complete height: a path that crosses it goes along the rows or along the columns.
func (c *Cursor) Relief(b *Block) (o [reliefSide * reliefSide]ReliefCell, err error) {
	s := &c.relief
	if err := c.sketchOfBlock(b, s); err != nil {
		return o, err
	}
	for i := range o {
		var solid, crown [2 * reliefPart]int32
		for k := range solid {
			solid[k], crown[k] = math.MinInt32, math.MinInt32
		}
		n, sum, trees := int32(0), int32(0), 0.
		for k := range reliefPart * reliefPart {
			x, y := k%reliefPart, k/reliefPart
			j := (i/reliefSide*reliefPart+y)*sketchSide + i%reliefSide*reliefPart + x
			if s.kind(j) == NoData {
				continue
			}
			t := s.base + int32(s.terrain[j])
			top := t + s.above(j)
			if Class(s.class[j]) == ClassBuilding && s.object[j] >= lowestBuilding {
				o[i].Buildings |= 1 << k
			}
			low := top
			if s.object[j] > 0 && s.class[j] != noClass && Class(s.class[j]).Trees() {
				low = t
				if d := s.density[sketchEight(j)]; d != noDensity {
					trees += float64(d) / 254
				}
			}
			for _, l := range [2]int{x, reliefPart + y} {
				solid[l], crown[l] = max(solid[l], low), max(crown[l], top)
			}
			n++
			sum += t
		}
		if n == 0 {
			continue
		}
		q := &o[i]
		q.Data, q.Terrain, q.Trees = true, sum/n, trees/float64(n)
		q.Solid = max(meanTop(solid[:reliefPart]), meanTop(solid[reliefPart:])) - q.Terrain
		q.Crown = max(meanTop(crown[:reliefPart]), meanTop(crown[reliefPart:])) - q.Terrain
		q.Solid, q.Crown = max(0, q.Solid), max(0, q.Crown)
	}
	return o, nil
}

// meanTop is the mean of the lines that have data.
func meanTop(l []int32) int32 {
	sum, n := int64(0), int64(0)
	for _, v := range l {
		if v != math.MinInt32 {
			sum += int64(v)
			n++
		}
	}
	return int32(sum / n)
}

const (
	lowestBuilding   = 200 // cm
	smallestBuilding = 3   // places of 4 x 4 m, so 48 m²; smaller objects are cars, sheds and errors of the land cover
)

// CountBuildings finds the buildings of a tile. The argument has ReliefCell.Buildings for each cell, and the function uses it as its
// work memory. The result is the number of buildings with their centre in each cell. Buildings that touch each other are one, and a
// building on the edge of the tile can be in the result of both tiles.
func CountBuildings(cells []uint64) []uint8 {
	const n, side = ReliefSize, ReliefSize * reliefPart
	o := make([]uint8, n*n)
	take := func(x, y int) bool {
		if x < 0 || y < 0 || x >= side || y >= side {
			return false
		}
		c, bit := &cells[y/reliefPart*n+x/reliefPart], uint64(1)<<(y%reliefPart*reliefPart+x%reliefPart)
		if *c&bit == 0 {
			return false
		}
		*c &^= bit
		return true
	}
	var stack [][2]int
	for i := range cells {
		for cells[i] != 0 {
			k := bits.TrailingZeros64(cells[i])
			x, y := i%n*reliefPart+k%reliefPart, i/n*reliefPart+k/reliefPart
			take(x, y)
			stack = append(stack[:0], [2]int{x, y})
			size, sumX, sumY := 0, 0, 0
			for len(stack) > 0 {
				p := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				size, sumX, sumY = size+1, sumX+p[0], sumY+p[1]
				for _, q := range [4][2]int{{p[0] - 1, p[1]}, {p[0] + 1, p[1]}, {p[0], p[1] - 1}, {p[0], p[1] + 1}} {
					if take(q[0], q[1]) {
						stack = append(stack, q)
					}
				}
			}
			if c := &o[sumY/size/reliefPart*n+sumX/size/reliefPart]; size >= smallestBuilding && *c < math.MaxUint8 {
				*c++
			}
		}
	}
	return o
}

// Relief has the cells of a tile in raster order, for calculations with many long paths. It is much smaller than the blocks.
type Relief struct {
	Terrain []int16 // 10 cm, or NoRelief
	Solid   []uint8 // 50 cm above Terrain
	Crown   []uint8 // 50 cm above Terrain
	Trees   []uint8 // of 100
}

// NoRelief is the terrain of a cell without data.
const NoRelief = math.MinInt16

// The units of a Relief in cm.
const (
	ReliefUnit    = 10
	ReliefTopUnit = 50
)
