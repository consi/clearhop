package ridgeline

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"strings"
	"testing"
)

// TestFrozenFormat decodes the frozen reference file and compares everything a v1 reader must reproduce.
// Never update testdata/v1.*: an incompatible change needs a new major version.
func TestFrozenFormat(t *testing.T) {
	d, err := os.ReadFile("testdata/v1.lpb")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile("testdata/v1.sum")
	r, err := parseTile(d, true)
	if err != nil {
		t.Fatal(err)
	}
	c := crc32.NewIEEE()
	le := binary.LittleEndian
	var b Block
	var sc [gridN * gridN]int32
	for k := range r.w * r.h {
		if err := r.decode(k, &b, nil, &sc); err != nil {
			t.Fatal(err)
		}
		for y := range BlockSize {
			for x := range BlockSize {
				s := b.Source(x, y)
				binary.Write(c, le, []int32{b.Terrain(x, y), b.Surface(x, y), int32(s.Year), int32(s.SigmaTerrain), int32(r.src.errCode[k])})
			}
		}
	}
	l16, l64 := make([]int32, r.w*4*r.h*4), make([]int32, r.w*r.h)
	for k := range l64 {
		e := r.maxCell(k)
		l64[k] = e.mx
		for i := range 16 {
			l16[(k/r.w*4+i/4)*r.w*4+k%r.w*4+i%4] = e.mx - int32(e.q>>(4*i)&15)*e.st
		}
	}
	for _, l := range [][]int32{l16, l64, r.max256, r.max1024} {
		binary.Write(c, le, l)
	}
	for _, s := range r.opt {
		l, err := r.band(s.Tag)
		if err != nil {
			t.Fatal(err)
		}
		g := make([]int32, l.n*l.n)
		for k := range r.w * r.h {
			if err := l.decode(k, g); err != nil {
				t.Fatal(err)
			}
			binary.Write(c, le, g)
		}
	}
	if got := fmt.Sprintf("%dx%d %08x", r.w, r.h, c.Sum32()); got != strings.TrimSpace(string(want)) {
		t.Fatalf("got %s, want %s", got, want)
	}
	for i := range d {
		d[i] ^= 0x10
		if _, err := parseTile(d, true); !errors.Is(err, ErrCorrupt) && !errors.Is(err, ErrVersion) {
			t.Fatalf("damage at byte %d not detected: %v", i, err)
		}
		d[i] ^= 0x10
	}
}

type memRaster struct {
	w, h int
	t, o []int32
}

func (m *memRaster) Rows(_ context.Context, y0, y1 int, t, o []int32) error {
	copy(t, m.t[y0*m.w:y1*m.w])
	copy(o, m.o[y0*m.w:y1*m.w])
	return nil
}
