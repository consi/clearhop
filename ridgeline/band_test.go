package ridgeline

import (
	"errors"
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
