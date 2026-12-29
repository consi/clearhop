package gugik

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/consi/clearhop/ridgeline"
)

// coverStep is the cell side of the land cover raster in m.
const (
	coverStep = 4
	coverN    = ridgeline.BlockSize / coverStep // cells on the side of a block
	coverW    = tileW / coverStep
)

// coverLayers gives the class of each BDOT10k layer. A later layer covers the layers before it.
var coverLayers = []struct {
	name  string
	class ridgeline.Class
}{
	{"PTTR", ridgeline.ClassOpen}, {"PTWZ", ridgeline.ClassBare}, {"PTNZ", ridgeline.ClassBare}, {"PTGN", ridgeline.ClassBare},
	{"PTZB", ridgeline.ClassUrban}, {"PTUT", ridgeline.ClassShrub}, {"PTRK", ridgeline.ClassShrub}, {"PTLZ", ridgeline.ClassForest},
	{"PTKM", ridgeline.ClassBare}, {"PTPL", ridgeline.ClassBare}, {"PTWP", ridgeline.ClassWater}, {"BUBD", ridgeline.ClassBuilding},
	{"BUZT", ridgeline.ClassBuilding},
}

type polygon struct {
	order  int // index in coverLayers
	bounds ridgeline.Bounds
	ends   []int32 // end of each ring in points
	points []ridgeline.Point
}

// LandCover contains the land cover polygons of one or more counties.
type LandCover struct{ polygons []polygon }

// Add reads a BDOT10k package of a county, a zip file with shapefiles.
func (l *LandCover) Add(path string) error {
	z, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer z.Close()
	found := false
	for _, f := range z.File {
		for i, c := range coverLayers {
			if !strings.HasSuffix(f.Name, "OT_"+c.name+"_A.shp") {
				continue
			}
			found = true
			r, err := f.Open()
			if err != nil {
				return err
			}
			b, err := io.ReadAll(io.LimitReader(r, 1<<30))
			r.Close()
			if err == nil {
				err = l.shapes(b, i)
			}
			if err != nil {
				return fmt.Errorf("%s: %s: %w", path, f.Name, err)
			}
		}
	}
	if !found {
		return fmt.Errorf("%s: no land cover layers", path)
	}
	sort.SliceStable(l.polygons, func(i, j int) bool { return l.polygons[i].order < l.polygons[j].order })
	return nil
}

var errShape = errors.New("damaged shapefile")

// shapes reads the polygons of a .shp file.
func (l *LandCover) shapes(b []byte, order int) error {
	le := binary.LittleEndian
	if len(b) < 100 || binary.BigEndian.Uint32(b) != 9994 {
		return errShape
	}
	f := func(p []byte) float64 { return math.Float64frombits(le.Uint64(p)) }
	for b = b[100:]; len(b) >= 12; {
		n := 2 * int(binary.BigEndian.Uint32(b[4:]))
		if n < 4 || n > len(b)-8 {
			return errShape
		}
		r := b[8 : 8+n]
		b = b[8+n:]
		switch le.Uint32(r) {
		case 0:
			continue
		case 5, 15, 25: // polygon, also with Z or M values after the points
		default:
			return fmt.Errorf("%w: shape type %d", errShape, le.Uint32(r))
		}
		if len(r) < 44 {
			return errShape
		}
		rings, points := int(le.Uint32(r[36:])), int(le.Uint32(r[40:]))
		if rings < 1 || points < 1 || rings > len(r) || points > len(r) || 44+4*rings+16*points > len(r) {
			return errShape
		}
		p := polygon{order: order, bounds: ridgeline.Bounds{MinE: f(r[4:]), MinN: f(r[12:]), MaxE: f(r[20:]), MaxN: f(r[28:])}, points: make([]ridgeline.Point, points)}
		for i := 1; i <= rings; i++ {
			e := points
			if i < rings {
				e = int(le.Uint32(r[44+4*i:]))
			}
			if e > points || i > 1 && e < int(p.ends[i-2]) {
				return errShape
			}
			p.ends = append(p.ends, int32(e))
		}
		for i := range p.points {
			q := r[44+4*rings+16*i:]
			p.points[i] = ridgeline.Point{E: f(q), N: f(q[8:])}
			if math.IsNaN(p.points[i].E) || math.IsNaN(p.points[i].N) {
				return errShape
			}
		}
		l.polygons = append(l.polygons, p)
	}
	return nil
}

// Raster draws the land cover of a tile with one byte for each 4 x 4 m cell. The scan lines are 2 m apart, and a cell gets the
// class of a polygon if one of its four sample points is in the polygon. Thus small buildings stay visible.
func (l *LandCover) Raster(id ridgeline.TileID) []ridgeline.Class {
	const sub = 2.
	o := make([]ridgeline.Class, coverW*coverW)
	t := id.Bounds()
	west, north := t.MinE-.5, t.MaxN+.5 // Bounds is between cell centres
	const lines = coverW * 2
	var cross []float64
	for i := range l.polygons {
		p := &l.polygons[i]
		if !p.bounds.Intersects(t) {
			continue
		}
		class := coverLayers[p.order].class
		y0, y1 := max(0, int((north-p.bounds.MaxN)/sub)), min(lines-1, int((north-p.bounds.MinN)/sub))
		// Bucket the edges by their first line, so that large polygons do not need a scan of all edges for each line.
		type edge struct{ x, dx, end float64 }
		start := make([][]edge, max(0, y1-y0+1))
		from := int32(0)
		for _, to := range p.ends {
			for k := from; k < to; k++ {
				a, b := p.points[k], p.points[from]
				if k+1 < to {
					b = p.points[k+1]
				}
				if a.N == b.N {
					continue
				}
				if a.N < b.N {
					a, b = b, a
				}
				ya, yb := (north-a.N)/sub-.5, (north-b.N)/sub-.5 // in lines, from north to south
				first := max(y0, int(math.Ceil(ya)))
				if first > y1 || float64(first) >= yb {
					continue
				}
				dx := (b.E - a.E) / (yb - ya)
				start[first-y0] = append(start[first-y0], edge{a.E + (float64(first)-ya)*dx, dx, yb})
			}
			from = to
		}
		var active []edge
		for y := y0; y <= y1; y++ {
			active = append(active, start[y-y0]...)
			cross = cross[:0]
			k := 0
			for _, e := range active {
				if float64(y) >= e.end {
					continue
				}
				cross = append(cross, e.x)
				e.x += e.dx
				active[k] = e
				k++
			}
			active = active[:k]
			sort.Float64s(cross)
			row := o[y/2*coverW:][:coverW]
			for j := 0; j+1 < len(cross); j += 2 {
				x0, x1 := int(math.Ceil((cross[j]-west)/sub-.5)), int(math.Ceil((cross[j+1]-west)/sub-.5))-1
				for x := max(0, x0) / 2; x <= min(coverW*2-1, x1)/2 && x1 >= max(0, x0); x++ {
					row[x] = class
				}
			}
		}
	}
	return o
}

// coverBand makes the land cover band of a tile. The blocks in held keep their values from base.
func coverBand(c []ridgeline.Class, base []byte, held []bool) (ridgeline.Section, error) {
	var old func(k int, dst []int32) error
	if held != nil && base != nil {
		var n int
		var err error
		if old, n, err = ridgeline.ReadBand(base, ridgeline.LandCover); errors.Is(err, ridgeline.ErrNoData) || err == nil && n != coverN {
			old = nil
		} else if err != nil {
			return ridgeline.Section{}, err
		}
	}
	var failed error
	s, err := ridgeline.EncodeBand(ridgeline.LandCover, "class", ridgeline.Classes, coverN, blkW*blkW, func(k int, d []int32) {
		if old != nil && held[k] {
			if err := old(k, d); err != nil {
				failed = err
				clear(d)
			}
			return
		}
		o := k/blkW*coverN*coverW + k%blkW*coverN
		for i := range d {
			d[i] = int32(c[o+i/coverN*coverW+i%coverN])
		}
	})
	return s, errors.Join(failed, err)
}
