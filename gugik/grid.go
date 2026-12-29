package gugik

import (
	"archive/zip"
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	"github.com/consi/clearhop/ridgeline"
)

const hole = math.MinInt32 // cell without data

// grid is a raw raster as published. Row 0 is the south row. Heights are in cm.
type grid struct {
	w, h         int
	x0, y0, step float64 // centre of cell (0,0)
	v            []int32
}

// maxCells protects against damaged headers. The largest real sheets have about 25 million cells.
const maxCells = 120_000_000

// readGrid reads an ARC/INFO ASCII grid, or an XYZ list in a zip file.
func readGrid(path string, b ridgeline.Bounds, step float64) (*grid, error) {
	var g *grid
	var err error
	if strings.HasSuffix(path, ".zip") {
		g, err = readZip(path, b, step)
	} else {
		var f *os.File
		if f, err = os.Open(path); err == nil {
			defer f.Close()
			g, err = readASC(f)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return g, nil
}
func readZip(path string, b ridgeline.Bounds, step float64) (*grid, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	if len(z.File) != 1 {
		return nil, fmt.Errorf("zip has %d files, expected 1", len(z.File))
	}
	f, err := z.File[0].Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readXYZ(f, b, step)
}

// scanner reads numbers separated by white space, fast and without garbage.
type scanner struct {
	r   *bufio.Reader
	err error
	eof bool
}

// next returns the next number in thousandths.
func (s *scanner) next() int64 {
	var c byte
	for {
		if c, s.err = s.r.ReadByte(); s.err != nil {
			s.eof = s.err == io.EOF
			return 0
		}
		if c > ' ' {
			break
		}
	}
	neg := c == '-'
	n, frac, digits := int64(0), -1, 0
	if neg {
		c, s.err = s.r.ReadByte()
	}
	for ; s.err == nil && c > ' '; c, s.err = s.r.ReadByte() {
		switch {
		case c == '.' || c == ',':
			if frac >= 0 {
				s.err = errors.New("bad number")
				return 0
			}
			frac = 0
		case c >= '0' && c <= '9':
			if digits++; digits > 24 {
				s.err = errors.New("number too long")
				return 0
			}
			if frac < 3 && n < 1e14 {
				n = n*10 + int64(c-'0')
				if frac >= 0 {
					frac++
				}
			}
		default:
			s.err = fmt.Errorf("unexpected character %q", c)
			return 0
		}
	}
	if s.err == io.EOF {
		s.err = nil // the next call reports the end
	}
	if s.err == nil && digits == 0 {
		s.err = errors.New("bad number")
	}
	for frac = max(frac, 0); frac < 3; frac++ {
		n *= 10
	}
	if neg {
		n = -n
	}
	return n
}
func toCM(milli int64) int32 {
	if milli >= 0 {
		return int32((milli + 5) / 10)
	}
	return int32((milli - 5) / 10)
}

func readASC(r io.Reader) (*grid, error) {
	s := &scanner{r: bufio.NewReaderSize(r, 1<<20)}
	g := &grid{}
	head := map[string]int64{"nodata_value": -9999000}
	for {
		c, err := s.r.Peek(1)
		if err != nil {
			return nil, err
		}
		if c[0] <= ' ' {
			s.r.ReadByte()
			continue
		}
		if c[0] == '-' || c[0] >= '0' && c[0] <= '9' {
			break
		}
		k, err := s.r.ReadString(' ')
		if err != nil || len(k) > 32 || len(head) > 8 {
			return nil, errors.New("bad grid header")
		}
		v := s.next()
		if s.err != nil || s.eof {
			return nil, errors.New("bad grid header")
		}
		head[strings.ToLower(strings.TrimSpace(k))] = v
	}
	g.w, g.h, g.step = int(head["ncols"]/1000), int(head["nrows"]/1000), float64(head["cellsize"])/1000
	if g.w <= 0 || g.h <= 0 || g.w > maxCells || g.h > maxCells/g.w || !(g.step > 0) {
		return nil, fmt.Errorf("bad grid size %d x %d", g.w, g.h)
	}
	if x, ok := head["xllcenter"]; ok {
		g.x0, g.y0 = float64(x)/1000, float64(head["yllcenter"])/1000
	} else if x, ok := head["xllcorner"]; ok {
		g.x0, g.y0 = float64(x)/1000+g.step/2, float64(head["yllcorner"])/1000+g.step/2
	} else {
		return nil, errors.New("grid header has no origin")
	}
	nodata := head["nodata_value"]
	g.v = make([]int32, g.w*g.h)
	for y := g.h - 1; y >= 0; y-- {
		for x := range g.w {
			v := s.next()
			if s.err != nil {
				return nil, fmt.Errorf("row %d column %d: %w", g.h-1-y, x, s.err)
			}
			if v == nodata {
				g.v[y*g.w+x] = hole
			} else {
				g.v[y*g.w+x] = toCM(v)
			}
		}
	}
	if s.next(); !s.eof {
		return nil, errors.New("data after the last row")
	}
	return g, nil
}

// readXYZ reads "E N height" lines. The bounds come from the sheet index.
func readXYZ(r io.Reader, b ridgeline.Bounds, step float64) (*grid, error) {
	s := &scanner{r: bufio.NewReaderSize(r, 1<<20)}
	var g *grid
	n := 0
	for {
		x, y := s.next(), int64(0)
		if s.eof {
			break
		}
		y = s.next()
		h := s.next()
		if s.err != nil {
			return nil, fmt.Errorf("point %d: %w", n, s.err)
		}
		e, nn := float64(x)/1000, float64(y)/1000
		if g == nil { // the first point gives the phase of the grid
			g = &grid{step: step}
			g.x0 = e - math.Ceil((e-b.MinE)/step+4)*step
			g.y0 = nn - math.Ceil((nn-b.MinN)/step+4)*step
			w, h := (b.MaxE-g.x0)/step+6, (b.MaxN-g.y0)/step+6
			if !(w > 0 && h > 0 && w*h < maxCells) {
				return nil, fmt.Errorf("point %d (%.2f, %.2f) is far from the sheet", n, e, nn)
			}
			g.w, g.h = int(w), int(h)
			g.v = make([]int32, g.w*g.h)
			for i := range g.v {
				g.v[i] = hole
			}
		}
		fx, fy := (e-g.x0)/step, (nn-g.y0)/step
		i, j := math.Round(fx), math.Round(fy)
		if math.Abs(fx-i) > .02 || math.Abs(fy-j) > .02 || i < 0 || j < 0 || int(i) >= g.w || int(j) >= g.h {
			return nil, fmt.Errorf("point %d (%.2f, %.2f) is not on the grid of the sheet", n, e, nn)
		}
		if h > -9000000 {
			g.v[int(j)*g.w+int(i)] = toCM(h)
		}
		n++
	}
	if g == nil {
		return nil, errors.New("no points")
	}
	return g, nil
}

// at returns the height at a position, by linear interpolation if the position is between cells.
func (g *grid) at(e, n float64) int32 {
	x, y := (e-g.x0)/g.step, (n-g.y0)/g.step
	i, j := int(math.Floor(x+1e-6)), int(math.Floor(y+1e-6))
	fx, fy := x-float64(i), y-float64(j)
	if i < 0 || j < 0 || i >= g.w || j >= g.h {
		return hole
	}
	k := j*g.w + i
	if fx < 1e-3 && fy < 1e-3 {
		return g.v[k]
	}
	if i+1 >= g.w || j+1 >= g.h {
		return hole
	}
	c := [4]int32{g.v[k], g.v[k+1], g.v[k+g.w], g.v[k+g.w+1]}
	for _, v := range c {
		if v == hole {
			return hole
		}
	}
	return int32(math.Round((float64(c[0])*(1-fx)+float64(c[1])*fx)*(1-fy) + (float64(c[2])*(1-fx)+float64(c[3])*fx)*fy))
}

// highest returns the largest height in the 1 m cell around a position. Samples on the cell edge count for both cells.
func (g *grid) highest(e, n float64) int32 {
	r := .5 + 1e-6
	i0, i1 := int(math.Ceil((e-r-g.x0)/g.step)), int(math.Floor((e+r-g.x0)/g.step))
	j0, j1 := int(math.Ceil((n-r-g.y0)/g.step)), int(math.Floor((n+r-g.y0)/g.step))
	m := int32(hole)
	for j := max(j0, 0); j <= min(j1, g.h-1); j++ {
		for i := max(i0, 0); i <= min(i1, g.w-1); i++ {
			m = max(m, g.v[j*g.w+i])
		}
	}
	return m
}
