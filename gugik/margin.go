package gugik

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"

	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

// Outside Poland there is no GUGiK data. A margin along the border gets its heights from Copernicus DEM GLO-30, so that links
// and coverage near the border have terrain. GLO-30 is a surface model: its heights contain a part of the trees and buildings.
const (
	MarginWidth = 15000 // m
	marginData  = "GLO-30 2021"
	nearBorder  = 300 // m; the width of the strip in Poland that also gets the global model where lidar is missing

	demNotice = "(c) DLR e.V. 2010-2014 and (c) Airbus Defence and Space GmbH 2014-2018 provided under COPERNICUS by the European Union and ESA; all rights reserved"
)

// The accuracy of GLO-30 is 4 m for 90 % of the points. The surface has a larger error, because the model averages the trees.
// The difference between its height system EGM2008 and EVRF2007 is some decimetres, so it is part of this error.
var marginSource = ridgeline.Source{Kind: ridgeline.GlobalModel, Year: 2021, StepCM: 3000, SigmaTerrain: 250, SigmaSurface: 400, ID: "Copernicus DEM GLO-30", License: demNotice}

// demCell is the south-west corner of a file of the global model, in degrees.
type demCell struct{ lat, lon int }

func (c demCell) name() string {
	return fmt.Sprintf("Copernicus_DSM_COG_10_N%02d_00_E%03d_00_DEM", c.lat, c.lon)
}

// sea tells if the cell can be completely in the Baltic. Such cells do not exist on the server.
func (c demCell) sea() bool { return c.lat >= 54 }

// margin is the part of a tile that gets its heights from the global model.
type margin struct {
	id   ridgeline.TileID
	once sync.Once
	mask []bool // for each block
	need []demCell
	err  error
}

func newMargin(id ridgeline.TileID) *margin { return &margin{id: id} }

// cells returns the files that the margin needs.
func (m *margin) cells() ([]demCell, error) {
	m.once.Do(func() {
		b, err := poland.Borders()
		if err != nil {
			m.err = err
			return
		}
		m.mask = marginMask(b, m.id, false)
		t := m.id.Bounds()
		seen := map[demCell]bool{}
		for k, ok := range m.mask {
			if !ok {
				continue
			}
			for c := range 4 {
				p := ridgeline.Point{E: t.MinE + float64((k%blkW+c&1)*ridgeline.BlockSize), N: t.MaxN - float64((k/blkW+c>>1)*ridgeline.BlockSize)}
				lat, lon := p.LatLon()
				if q := (demCell{int(math.Floor(lat)), int(math.Floor(lon))}); !seen[q] {
					seen[q] = true
					m.need = append(m.need, q)
				}
			}
		}
	})
	return m.need, m.err
}

// marginMask finds the blocks of a tile that are outside Poland, but not more than MarginWidth from the border. With the
// value any, it stops at the first block. The result is nil if there are no such blocks.
func marginMask(b *ridgeline.Borders, id ridgeline.TileID, any bool) []bool {
	const side = 8 // blocks on the side of a coarse cell
	const cell = side * ridgeline.BlockSize
	t := id.Bounds()
	type segment struct{ a, b ridgeline.Point }
	var all, near []segment
	wide := ridgeline.Bounds{MinE: t.MinE - MarginWidth, MinN: t.MinN - MarginWidth, MaxE: t.MaxE + MarginWidth, MaxN: t.MaxN + MarginWidth}
	for a := range b.Arcs(wide, ridgeline.Country, 14) {
		for i := 1; i < len(a.Points); i++ {
			all = append(all, segment{a.Points[i-1], a.Points[i]})
		}
	}
	if len(all) == 0 {
		return nil
	}
	distance := func(s segment, p ridgeline.Point) float64 {
		dx, dy := s.b.E-s.a.E, s.b.N-s.a.N
		k := 0.
		if l := dx*dx + dy*dy; l > 0 {
			k = math.Max(0, math.Min(1, ((p.E-s.a.E)*dx+(p.N-s.a.N)*dy)/l))
		}
		return math.Hypot(p.E-s.a.E-k*dx, p.N-s.a.N-k*dy)
	}
	closest := func(l []segment, p ridgeline.Point) float64 {
		d := math.Inf(1)
		for _, s := range l {
			d = math.Min(d, distance(s, p))
		}
		return d
	}
	var o []bool
	set := func(k int) {
		if o == nil {
			o = make([]bool, blkW*blkW)
		}
		o[k] = true
	}
	const reach = cell * .7072 // from the centre of a coarse cell to its corner
	for y := 0; y < blkW; y += side {
		for x := 0; x < blkW; x += side {
			p := ridgeline.Point{E: t.MinE + float64(x*ridgeline.BlockSize) + cell/2, N: t.MaxN - float64(y*ridgeline.BlockSize) - cell/2}
			d := closest(all, p)
			if d > MarginWidth {
				continue
			}
			if d > reach+nearBorder {
				if b.At(p) == nil {
					for j := range side * side {
						set((y+j/side)*blkW + x + j%side)
					}
				}
			} else {
				near = near[:0]
				for _, s := range all {
					if distance(s, p) <= 2*reach+nearBorder {
						near = append(near, s)
					}
				}
				for j := range side * side {
					q := ridgeline.Point{E: p.E - cell/2 + (float64(j%side)+.5)*ridgeline.BlockSize, N: p.N + cell/2 - (float64(j/side)+.5)*ridgeline.BlockSize}
					if closest(near, q) <= nearBorder || b.At(q) == nil {
						set((y+j/side)*blkW + x + j%side)
					}
				}
			}
			if any && o != nil {
				return o
			}
		}
	}
	return o
}

// MarginTiles returns the tiles that need a margin for an area with the given bounds. An area in the interior has none.
func MarginTiles(area ridgeline.Bounds) ([]ridgeline.TileID, error) {
	b, err := poland.Borders()
	if err != nil {
		return nil, err
	}
	var o []ridgeline.TileID
	for _, id := range ridgeline.TilesIn(ridgeline.Bounds{MinE: area.MinE - MarginWidth, MinN: area.MinN - MarginWidth, MaxE: area.MaxE + MarginWidth, MaxN: area.MaxN + MarginWidth}) {
		if marginMask(b, id, true) != nil {
			o = append(o, id)
		}
	}
	return o, nil
}

// readDEM reads a downloaded file of the global model. An empty file means sea.
func readDEM(path string) (*demTile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return &demTile{}, nil
	}
	d, err := parseTIFF(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return d, nil
}

// marginRaster gives the global model on the 1 m grid of a tile. It keeps heights on a grid of 8 m, and interpolates again.
type marginRaster struct {
	e0, n0 int // centre of the north-west cell
	mask   []bool
	posts  []float32 // (cellsW + 1) squared, in cm; NaN = not used
}

func (m *margin) raster(open func(demCell) (*demTile, error)) (*marginRaster, error) {
	cells, err := m.cells()
	if err != nil {
		return nil, err
	}
	dem := map[demCell]*demTile{}
	for _, c := range cells {
		if dem[c], err = open(c); err != nil {
			return nil, err
		}
	}
	const n = cellsW + 1
	r := &marginRaster{e0: m.id.E * tileW, n0: (m.id.N+1)*tileW - 1, mask: m.mask, posts: make([]float32, n*n)}
	for i := range r.posts {
		r.posts[i] = float32(math.NaN())
	}
	for k, ok := range m.mask {
		if !ok {
			continue
		}
		for j := range 81 {
			x, y := k%blkW*8+j%9, k/blkW*8+j/9
			if i := y*n + x; r.posts[i] != r.posts[i] {
				lat, lon := ridgeline.Point{E: float64(r.e0 + x*cellM), N: float64(r.n0 - y*cellM)}.LatLon()
				if d := dem[demCell{int(math.Floor(lat)), int(math.Floor(lon))}]; d != nil {
					if v := d.at(lat, lon); v > -400 && v < 2900 {
						r.posts[i] = float32(v * 100)
					}
				}
			}
		}
	}
	return r, nil
}

func (r *marginRaster) row(e0, n int) (x0, x1 int, terrain, surface []int32) {
	y := r.n0 - n
	if y < 0 || y >= tileW || e0 != r.e0 {
		return 0, 0, nil, nil
	}
	const w = cellsW + 1
	o := make([]int32, tileW)
	up, down := r.posts[y/cellM*w:][:w], r.posts[(y/cellM+1)*w:][:w]
	fy := float32(y%cellM) / cellM
	for c := range cellsW {
		t := o[c*cellM:][:cellM]
		a, b := up[c]*(1-fy)+down[c]*fy, up[c+1]*(1-fy)+down[c+1]*fy
		if !r.mask[y/ridgeline.BlockSize*blkW+c/8] || a != a || b != b {
			for i := range t {
				t[i] = hole
			}
			continue
		}
		for i := range t {
			f := float32(i) / cellM
			t[i] = int32(math.Round(float64(a*(1-f) + b*f)))
		}
	}
	return 0, tileW, o, o
}
