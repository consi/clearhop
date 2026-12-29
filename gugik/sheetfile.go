package gugik

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/consi/clearhop/ridgeline"
)

// sheetRaster is a sheet on the common 1 m grid in EVRF2007. Row 0 is the north row. It is a memory-mapped work file, so many
// sheets can be open with little memory.
type sheetRaster struct {
	e0, n0, w, h     int // centre of the north-west cell
	terrain, surface []int32
	close            func() error
}

const sheetMagic = "CHS2"

// convertSheet reads the two published files and writes the work file.
func convertSheet(s *Sheet, terrain, surface, dst string) error {
	t, err := readGrid(terrain, s.Bounds, float64(s.Terrain.StepCM)/100)
	if err != nil {
		return badFile(terrain, err)
	}
	p, err := readGrid(surface, s.Bounds, float64(s.Surface.StepCM)/100)
	if err != nil {
		return badFile(surface, err)
	}
	e0, e1 := int(math.Ceil(t.x0-1e-6)), int(math.Floor(t.x0+float64(t.w-1)*t.step+1e-6))
	n0, n1 := int(math.Ceil(t.y0-1e-6)), int(math.Floor(t.y0+float64(t.h-1)*t.step+1e-6))
	w, h := e1-e0+1, n1-n0+1
	if w <= 0 || h <= 0 {
		return fmt.Errorf("%s: empty sheet", terrain)
	}
	var c [4]float64 // corrections in the corners: south-west, south-east, north-west, north-east
	if s.KRON {
		for i := range c {
			q := ridgeline.Point{E: float64([2]int{e0, e1}[i&1]), N: float64([2]int{n0, n1}[i>>1])}
			if c[i], err = KronToEVRF(q); err != nil {
				return fmt.Errorf("sheet %s: %w", s.ID, err)
			}
		}
	}
	b := make([]byte, 24, 24+8*w*h)
	copy(b, sheetMagic)
	for i, v := range []int{e0, n1, w, h} {
		binary.LittleEndian.PutUint32(b[4+4*i:], uint32(int32(v)))
	}
	b = b[:cap(b)]
	T, S := b[24:24+4*w*h], b[24+4*w*h:]
	for y := range h {
		n := float64(n1 - y)
		fy := (n - float64(n0)) / math.Max(1, float64(n1-n0))
		for x := range w {
			e := float64(e0 + x)
			tv, sv := t.at(e, n), p.highest(e, n)
			if tv == hole || sv == hole {
				tv, sv = hole, hole
			} else if s.KRON {
				fx := float64(x) / math.Max(1, float64(w-1))
				d := int32(math.Round((c[0]*(1-fx)+c[1]*fx)*(1-fy) + (c[2]*(1-fx)+c[3]*fx)*fy))
				tv, sv = tv+d, sv+d
			}
			i := 4 * (y*w + x)
			binary.LittleEndian.PutUint32(T[i:], uint32(tv))
			binary.LittleEndian.PutUint32(S[i:], uint32(sv))
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return ridgeline.WriteFileAtomic(dst, b)
}

func openSheet(path string) (*sheetRaster, error) {
	d, unmap, err := ridgeline.MapFile(path)
	if err != nil {
		return nil, err
	}
	f := func(i int) int { return int(int32(binary.LittleEndian.Uint32(d[4+4*i:]))) }
	r := &sheetRaster{e0: f(0), n0: f(1), w: f(2), h: f(3), close: unmap}
	n := r.w * r.h
	if string(d[:4]) != sheetMagic || r.w <= 0 || r.h <= 0 || len(d) != 24+8*n {
		unmap()
		return nil, errors.New(path + " is not a valid work file")
	}
	v := unsafe.Slice((*int32)(unsafe.Pointer(&d[24])), 2*n) // work files stay on this computer, so the byte order is native
	r.terrain, r.surface = v[:n:n], v[n:]
	return r, nil
}
