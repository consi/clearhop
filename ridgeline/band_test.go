package ridgeline

import (
	"errors"
	"math/rand/v2"
	"os"
	"testing"
)

func TestBands(t *testing.T) {
	const n, blocks = 16, 50
	val := func(k int) func(i int) int32 {
		return func(i int) int32 {
			switch {
			case k%5 == 0:
				return int32(k % 7) // one value
			case i%n > k%n:
				return 2
			case i/n > 9:
				return 4
			}
			return int32((i*k + i/3) % 5)
		}
	}
	for _, codec := range []BandCodec{Classes, Levels} {
		s, err := EncodeBand(LandCover, "class", codec, n, blocks, func(k int, d []int32) {
			for i := range d {
				d[i] = val(k)(i)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		b, err := parseBand(s, blocks)
		if err != nil {
			t.Fatal(err)
		}
		var g [n * n]int32
		for k := range blocks {
			if err := b.decode(k, g[:]); err != nil {
				t.Fatal(err)
			}
			for i, v := range g {
				if v != val(k)(i) {
					t.Fatalf("codec %d block %d value %d: got %d, want %d", codec, k, i, v, val(k)(i))
				}
			}
		}
	}
	for _, bad := range []func() (Section, error){
		func() (Section, error) { return EncodeBand("KLAS", "", Classes, 8, 1, func(int, []int32) {}) },
		func() (Section, error) { return EncodeBand(LandCover, "", Classes, 65, 1, func(int, []int32) {}) },
		func() (Section, error) {
			return EncodeBand(LandCover, "", Classes, 8, 1, func(_ int, d []int32) { d[3] = 255 })
		},
	} {
		if _, err := bad(); err == nil {
			t.Error("no error for a bad band")
		}
	}
}

func FuzzParseBand(f *testing.F) {
	s, _ := EncodeBand(LandCover, "", Classes, 4, 6, func(k int, d []int32) { d[k] = int32(k) })
	f.Add(s.Data)
	s, _ = EncodeBand(TreeDensity, "", Levels, 4, 6, func(k int, d []int32) { d[k] = int32(k) })
	f.Add(s.Data)
	f.Fuzz(func(t *testing.T, d []byte) {
		b, err := parseBand(Section{LandCover, d}, 6)
		var g [BlockSize * BlockSize]int32
		for k := 0; err == nil && k < 6; k++ {
			err = b.decode(k, g[:])
		}
		if err != nil && !errors.Is(err, ErrCorrupt) && !errors.Is(err, ErrVersion) {
			t.Fatal(err)
		}
	})
}

// A cursor remembers the last results, and they must not change what it returns.
func TestCursorMemory(t *testing.T) {
	src := testStore(t, Options{})
	ids, err := src.List()
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.ReadFile(ids[0].Path(src.Dir()))
	if err != nil {
		t.Fatal(err)
	}
	head, err := parseTile(d, false)
	if err != nil {
		t.Fatal(err)
	}
	band := func(tag string, n int, codec BandCodec, value func(i int) int32) Section {
		s, err := EncodeBand(tag, "", codec, n, head.w*head.h, func(k int, d []int32) {
			for i := range d {
				d[i] = value(i / (k%3*7 + 1))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	const other = "test"
	d, err = ReplaceBands(d, band(LandCover, 16, Classes, func(i int) int32 { return int32(i % 8) }), band(other, 16, Classes, func(i int) int32 { return int32(i % 5) }), band(TreeDensity, 8, Levels, func(i int) int32 { return int32(8 - i%3*i%9) }))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := WriteTile(dir, ids[0], d); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir, Options{CacheMB: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c, r := st.Cursor(), rand.New(rand.NewPCG(3, 4))
	defer c.Close()
	b := ids[0].Bounds()
	p, found := randPoint(r, b), 0
	for range 3000 {
		if r.IntN(20) == 0 {
			p = randPoint(r, b)
		}
		p.E, p.N = p.E+20*r.Float64()-10, p.N+20*r.Float64()-10
		n := st.Cursor()
		for _, i := range r.Perm(4) {
			var got, want float64
			var e1, e2 error
			switch i {
			case 0:
				got, e1 = c.Density(p)
				want, e2 = n.Density(p)
			case 1:
				var v, w int32
				v, e1 = c.BandAt(LandCover, p)
				w, e2 = n.BandAt(LandCover, p)
				got, want = float64(v), float64(w)
			case 2:
				var v, w int32
				v, e1 = c.BandAt(other, p)
				w, e2 = n.BandAt(other, p)
				got, want = float64(v), float64(w)
			case 3:
				var v, w Sample
				v, e1 = c.At(p)
				w, e2 = n.At(p)
				got, want = v.Surface, w.Surface
			}
			if got != want || (e1 == nil) != (e2 == nil) || e1 != nil && !errors.Is(e1, ErrNoData) {
				t.Fatalf("read %d at %v: %g %v, with a new cursor %g %v", i, p, got, e1, want, e2)
			}
		}
		if s, _ := n.At(p); s.HasData() {
			found++
		}
		n.Close()
	}
	if found < 300 {
		t.Fatalf("only %d places with data", found)
	}
	a, i := randPoint(r, b), 0
	l, err := c.AppendProfile(t.Context(), nil, a, p, 1.5)
	if err != nil {
		t.Fatal(err)
	}
	for s, err := range c.Profile(t.Context(), a, p, 1.5) {
		if err != nil || i >= len(l) || s != l[i] {
			t.Fatalf("sample %d of the profile is different: %v", i, err)
		}
		i++
	}
	if i != len(l) {
		t.Fatalf("%d samples, want %d", len(l), i)
	}
}
