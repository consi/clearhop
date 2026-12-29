package ridgeline

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"testing"
)

// readAll reads everything in a tile. It accepts errors, but not panics or unlimited work.
func readAll(t *testing.T, r *tile) {
	var b Block
	var sc [gridN * gridN]int32
	if r.w*r.h > 64 {
		return
	}
	for k := range r.w * r.h {
		if err := r.decode(k, &b, nil, &sc); err != nil {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("block %d: %v is not ErrCorrupt", k, err)
			}
			continue
		}
		for _, c := range [][2]int{{0, 0}, {63, 63}, {31, 8}} {
			_, _, _, _ = b.Terrain(c[0], c[1]), b.Surface(c[0], c[1]), b.Source(c[0], c[1]), b.Sigma()
		}
	}
	for _, s := range r.opt {
		if l, err := r.band(s.Tag); err == nil {
			g := make([]int32, l.n*l.n)
			for k := range r.w * r.h {
				_ = l.decode(k, g)
			}
		}
	}
}

// reseal corrects all checksums and lengths. Thus the fuzzer can go past them into the parsers.
func reseal(d []byte) {
	le := binary.LittleEndian
	if len(d) < headerFixed {
		return
	}
	le.PutUint32(d[20:], uint32(len(d)))
	hn := headerFixed + 16*int(d[27])
	if hn > len(d) {
		return
	}
	for i := headerFixed; i < hn; i += 16 {
		o, n := uint64(le.Uint32(d[i+4:])), uint64(le.Uint32(d[i+8:]))
		if o+n <= uint64(len(d)) {
			le.PutUint32(d[i+12:], crc32.ChecksumIEEE(d[o:o+n]))
		}
	}
	le.PutUint32(d[28:], headerCRC(d[:hn]))
}

func FuzzParseTile(f *testing.F) {
	d, err := os.ReadFile("testdata/v1.lpb")
	if err != nil {
		f.Fatal(err)
	}
	f.Add(d, uint32(0), []byte{0})
	f.Add(d, uint32(27), []byte{9})
	f.Add(d, uint32(200), []byte{255, 255, 255})
	f.Add(d[:100], uint32(0), []byte{})
	f.Fuzz(func(t *testing.T, d []byte, at uint32, patch []byte) {
		if len(d) == 0 || len(d) > 1<<16 {
			return
		}
		d = bytes.Clone(d)
		copy(d[int(at)%len(d):], patch)
		for _, seal := range []bool{false, true} {
			if seal {
				reseal(d)
			}
			r, err := parseTile(d, true)
			if err != nil {
				if !errors.Is(err, ErrCorrupt) && !errors.Is(err, ErrVersion) {
					t.Fatalf("%v is not a format error", err)
				}
				continue
			}
			readAll(t, r)
		}
	})
}

// FuzzEncode makes terrain from fuzz bytes. For all input, the file must obey the error limits.
func FuzzEncode(f *testing.F) {
	f.Add([]byte{0}, uint8(0), int32(0))
	f.Add([]byte{0, 255, 3, 90, 17}, uint8(1), int32(-200))
	f.Add([]byte("cliffs and masts"), uint8(2), int32(249900))
	f.Add([]byte{1, 0, 0, 0, 200, 0, 0, 0, 0}, uint8(3), int32(30000))
	f.Fuzz(func(t *testing.T, b []byte, mode uint8, base int32) {
		if len(b) == 0 || base < minGround || base > maxSurface {
			return
		}
		const w, h = 2 * BlockSize, 2 * BlockSize
		m := &memRaster{w, h, make([]int32, w*h), make([]int32, w*h)}
		for i := range m.t {
			x, y := i%w, i/w
			var a, c byte
			switch mode & 3 {
			case 0: // steps
				a, c = b[(x/16+y/16*8)%len(b)], b[(x/8+y/8*3)%len(b)]
			case 1: // noise
				a, c = b[(i*7+y)%len(b)], b[(i*3+x)%len(b)]
			case 2: // cliffs
				a, c = b[(x+y)/40%len(b)], b[i%len(b)]
			case 3: // slope with masts
				a, c = byte(x), b[(x*y)%len(b)]
			}
			m.t[i], m.o[i] = base+int32(a)*[]int32{10, 1, 40, 200}[mode>>2&3], int32(c)*[]int32{1, 10, 100}[int(mode>>4)%3]
		}
		s := TileSpec{w: 2, h: 2, Sources: []Source{{Kind: LidarEVRF, SigmaTerrain: 5, SigmaSurface: 5}, {Kind: Photo, SigmaTerrain: 50, SigmaSurface: 50}, {Kind: GlobalModel, SigmaTerrain: 400, SigmaSurface: 400}}, CellSource: make([]uint8, 256)}
		for i := range s.CellSource {
			s.CellSource[i] = uint8(i/8%2+i/128) % 3
		}
		ok := true
		for i, g := range m.t {
			ok = ok && g+m.o[i] <= maxSurface && m.o[i] <= maxObstacle
		}
		d, _, err := EncodeTile(t.Context(), s, m)
		if (err == nil) != ok {
			t.Fatalf("in range: %v, error: %v", ok, err)
		}
		if err != nil {
			return
		}
		if err := CompareRaster(t.Context(), d, m, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBytes(t.Context(), d, true); err != nil {
			t.Fatal(err)
		}
	})
}
