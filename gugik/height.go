package gugik

import (
	"bytes"
	"compress/flate"
	_ "embed"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync"

	"github.com/consi/clearhop/ridgeline"
)

// The correction is the difference of the two official PL-geoid-2011 models (GUGiK, by way of PROJ-data, CC BY 4.0).
//
//go:embed data/kron86_evrf2007.bin
var shiftData []byte

type shiftGrid struct {
	w, h           int
	x0, y0, dx, dy float64
	v              []int16 // 0.01 cm, -32768 = no value
}

var loadShift = sync.OnceValues(func() (*shiftGrid, error) {
	b, err := io.ReadAll(flate.NewReader(bytes.NewReader(shiftData)))
	if err != nil || len(b) < 40 {
		return nil, errors.New("gugik: embedded height correction is damaged")
	}
	le := binary.LittleEndian
	f := func(i int) float64 { return math.Float64frombits(le.Uint64(b[8+8*i:])) }
	g := &shiftGrid{w: int(le.Uint32(b)), h: int(le.Uint32(b[4:])), x0: f(0), y0: f(1), dx: f(2), dy: f(3)}
	if len(b) != 40+2*g.w*g.h {
		return nil, errors.New("gugik: embedded height correction is damaged")
	}
	g.v = make([]int16, g.w*g.h)
	for i := range g.v {
		p := int16(0)
		if i%g.w > 0 {
			p = g.v[i-1]
		}
		g.v[i] = p + int16(le.Uint16(b[40+2*i:]))
	}
	return g, nil
})

// KronToEVRF returns the correction in cm that changes a KRON86 height at p into an EVRF2007 height.
func KronToEVRF(p ridgeline.Point) (float64, error) {
	g, err := loadShift()
	if err != nil {
		return 0, err
	}
	lat, lon := p.LatLon()
	x, y := (lon-g.x0)/g.dx, (g.y0-lat)/g.dy
	i, j := int(math.Floor(x)), int(math.Floor(y))
	// Clamp to the grid edge: the geoid changes slowly, so the nearest row is good enough.
	i, j = max(0, min(i, g.w-2)), max(0, min(j, g.h-2))
	if x < -2 || y < -2 || x > float64(g.w)+1 || y > float64(g.h)+1 {
		return 0, errors.New("gugik: point is outside the height correction grid")
	}
	x = max(0, min(x-float64(i), 1))
	y = max(0, min(y-float64(j), 1))
	k := j*g.w + i
	c := [4]int16{g.v[k], g.v[k+1], g.v[k+g.w], g.v[k+g.w+1]}
	for _, v := range c {
		if v == math.MinInt16 {
			return 0, errors.New("gugik: no height correction at this point")
		}
	}
	return ((float64(c[0])*(1-x)+float64(c[1])*x)*(1-y) + (float64(c[2])*(1-x)+float64(c[3])*x)*y) / 100, nil
}
