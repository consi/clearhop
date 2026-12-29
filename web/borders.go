package web

import (
	"encoding/binary"
	"math"

	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/view"
)

const (
	borderCells = 1024 // cells on the side of a boundary tile
	borderUnits = 4096 // coordinate units on the side
)

// borders adds the boundaries in a tile to b. The lines end at the edge of the tile, so no part is drawn two times.
func (s *Server) borders(b []byte, k view.Key) []byte {
	size := float64(int(borderCells) << k.Level)
	box := ridgeline.Bounds{MinE: float64(k.X) * size, MinN: float64(k.Y) * size}
	box.MaxE, box.MaxN = box.MinE+size, box.MinN+size
	rank, zoom := ridgeline.District, 14
	switch l := k.Level; {
	case l >= 9:
		rank, zoom = ridgeline.Voivodeship, 7
	case l >= 7:
		rank, zoom = ridgeline.County, 7
	case l >= 5:
		rank, zoom = ridgeline.Municipality, 8
	case l >= 3:
		zoom = 10
	case l >= 2:
		zoom = 12
	}
	unit := size / borderUnits
	var line [][2]int64
	flush := func(r ridgeline.Rank) {
		if len(line) > 1 {
			b = binary.AppendUvarint(append(b, byte(r)), uint64(len(line)))
			var last [2]int64
			for _, p := range line {
				b = binary.AppendVarint(binary.AppendVarint(b, p[0]-last[0]), p[1]-last[1])
				last = p
			}
		}
		line = line[:0]
	}
	add := func(p ridgeline.Point) {
		q := [2]int64{int64(math.Round((p.E - box.MinE) / unit)), int64(math.Round((box.MaxN - p.N) / unit))}
		if len(line) == 0 || line[len(line)-1] != q {
			line = append(line, q)
		}
	}
	for a := range s.m.Arcs(box, rank, zoom) {
		for i := 1; i < len(a.Points); i++ {
			p, q, ok := clip(a.Points[i-1], a.Points[i], box)
			if !ok {
				flush(a.Rank)
				continue
			}
			if p != a.Points[i-1] {
				flush(a.Rank)
			}
			add(p)
			add(q)
			if q != a.Points[i] {
				flush(a.Rank)
			}
		}
		flush(a.Rank)
	}
	return b
}

// clip returns the part of a line in a box (Liang-Barsky).
func clip(p, q ridgeline.Point, b ridgeline.Bounds) (ridgeline.Point, ridgeline.Point, bool) {
	t0, t1 := 0., 1.
	de, dn := q.E-p.E, q.N-p.N
	for _, c := range [4][2]float64{{-de, p.E - b.MinE}, {de, b.MaxE - p.E}, {-dn, p.N - b.MinN}, {dn, b.MaxN - p.N}} {
		switch r := c[1] / c[0]; {
		case c[0] == 0:
			if c[1] < 0 {
				return p, q, false
			}
		case c[0] < 0:
			t0 = math.Max(t0, r)
		default:
			t1 = math.Min(t1, r)
		}
	}
	if t0 > t1 {
		return p, q, false
	}
	o, e := p, q
	if t0 > 0 {
		o = p.Lerp(q, t0)
	}
	if t1 < 1 {
		e = p.Lerp(q, t1)
	}
	return o, e, true
}
