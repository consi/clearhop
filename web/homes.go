package web

import (
	"bytes"
	"cmp"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"slices"

	"github.com/consi/clearhop/ridgeline"
)

// homesQuery asks for the buildings that the sectors of a plan can reach.
type homesQuery struct {
	Circles []struct {
		Site   position `json:"site"`
		Radius float64  `json:"radius"` // m
	} `json:"circles"`
}

type homesResult struct {
	Missing int     `json:"missing"` // tiles that are not ready, so the numbers are too small
	Cell    float64 `json:"cell"`    // m
	// Cells has the cells with buildings, from south to north and from west to east: for each one the difference of its number to the
	// one before and the count, as uvarint, then deflate. The number is the row x 2^20 + the column, from the origin.
	Cells []byte `json:"cells"`
}

const homesAcross = 600 // cells for the diameter of the largest circle

// homes counts the buildings around some sites. A building belongs to a circle if the middle of its cell is in it.
func (s *Server) homes(ctx context.Context, q homesQuery) (*homesResult, error) {
	if len(q.Circles) == 0 || len(q.Circles) > mostSectors {
		return nil, errors.New("the plan needs 1 to 100 sectors")
	}
	type circle struct{ x, y, radius float64 } // in cells of the relief
	const step = ridgeline.ReliefStep
	var circles []circle
	tiles := map[ridgeline.TileID]bool{}
	most := 0.
	for _, c := range q.Circles {
		p, err := c.Site.point()
		if err != nil {
			return nil, err
		}
		if !(c.Radius > 0 && c.Radius <= mostRadius) {
			return nil, errors.New("the radius is not correct")
		}
		most = math.Max(most, c.Radius)
		circles = append(circles, circle{(p.E + .5) / step, (p.N + .5) / step, c.Radius / step})
		for _, id := range ridgeline.TilesIn(ridgeline.Bounds{MinE: p.E - c.Radius, MinN: p.N - c.Radius, MaxE: p.E + c.Radius, MaxN: p.N + c.Radius}) {
			tiles[id] = true
		}
	}
	shift := 0
	for 2*most/float64(int(step)<<shift) > homesAcross {
		shift++
	}
	o := &homesResult{Cell: float64(int(step) << shift)}
	count := map[int64]int{}
	for id := range tiles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		l, ready := s.engine.Homes(id)
		if !ready {
			o.Missing++
			continue
		}
		for _, h := range l {
			for _, c := range circles {
				if x, y := float64(h.X)+.5-c.x, float64(h.Y)+.5-c.y; x*x+y*y <= c.radius*c.radius {
					count[int64(h.Y>>shift)<<20|int64(h.X>>shift)] += int(h.Count)
					break
				}
			}
		}
	}
	type cell struct {
		at int64
		n  int
	}
	list := make([]cell, 0, len(count))
	for at, n := range count {
		list = append(list, cell{at, n})
	}
	slices.SortFunc(list, func(a, b cell) int { return cmp.Compare(a.at, b.at) })
	var b []byte
	last := int64(0)
	for _, c := range list {
		b = binary.AppendUvarint(binary.AppendUvarint(b, uint64(c.at-last)), uint64(c.n))
		last = c.at
	}
	var z bytes.Buffer
	w := packers.Get().(*flate.Writer)
	defer packers.Put(w)
	w.Reset(&z)
	w.Write(b)
	w.Close()
	o.Cells = z.Bytes()
	return o, nil
}
