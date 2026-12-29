package ridgeline

import (
	"context"
	"fmt"
	"math"
	"os"
	"runtime"
	"sync"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// TileInfo describes a tile file.
type TileInfo struct {
	Version     string
	Bytes       int
	W, H        int   // blocks
	Origin      Point // centre of the north-west cell
	Sections    []SectionInfo
	Sources     []Source
	Cells       []int     // 8 m cells of each source
	Covered     float64   // part of the 8 m cells that has data
	Precision   []Profile // Cells is not stored in the file and is always zero here
	PrecisionN  []int     // blocks that use each precision
	ObstacleN   [4]int    // blocks without obstacles, and with 2 m, 4 m and 16 m obstacle cells
	MeanSigma   float64   // cm, for the blocks that have data everywhere
	BlockSource []uint8   // main source of each block, from north-west, row by row
}

// SectionInfo describes one section of a file.
type SectionInfo struct {
	Tag   string
	Bytes int
	CRC   uint32
}

// VerifyFile checks all checksums of a tile file and describes it. With deep set, it also decodes each block and makes sure
// that the maximum pyramid is never lower than the surface.
func VerifyFile(ctx context.Context, path string, deep bool) (TileInfo, error) {
	d, err := os.ReadFile(path)
	if err != nil {
		return TileInfo{}, err
	}
	return VerifyBytes(ctx, d, deep)
}

// VerifyBytes does the same as VerifyFile for a tile in memory.
func VerifyBytes(ctx context.Context, d []byte, deep bool) (o TileInfo, err error) {
	r, err := parseTile(d, true)
	if err != nil {
		return o, err
	}
	nb := r.w * r.h
	o = TileInfo{Version: fmt.Sprintf("%d.%d", d[4], d[5]), Bytes: len(d), W: r.w, H: r.h, Origin: Point{float64(r.e0), float64(r.n0)}, Sources: r.src.src, Cells: make([]int, len(r.src.src)), PrecisionN: make([]int, len(r.prof)), BlockSource: r.src.a}
	for _, s := range r.crcs {
		o.Sections = append(o.Sections, SectionInfo{s.Tag, len(s.Data), s.sum})
	}
	for _, p := range r.prof {
		o.Precision = append(o.Precision, Profile{int(p.e), int(p.eo), int(p.ot), int(p.oq[1]), int(p.oq[2]), int(p.oq[3]), 0})
	}
	have, n, sum := 0, 0, 0.0
	for k := range nb {
		for i := range 64 {
			s := r.src.id(k, i%8*8, i/8*8)
			o.Cells[s]++
			if r.src.src[s].Kind != NoData {
				have++
			}
		}
		if s := decodeSigma(r.src.errCode[k]); !math.IsInf(s, 1) {
			sum += s
			n++
		}
		p := r.ord.pos[k]
		if r.blkO[p] == r.blkO[p+1] || int(r.blkD[r.blkO[p]]>>6) >= len(r.prof) {
			return o, corrupt("block %d has no valid header", k)
		}
		fl := r.blkD[r.blkO[p]]
		o.PrecisionN[fl>>6]++
		o.ObstacleN[fl>>4&3]++
	}
	o.Covered = float64(have) / float64(64*nb)
	if n > 0 {
		o.MeanSigma = sum / float64(n)
	}
	if !deep {
		return o, nil
	}
	return o, r.each(ctx, nil, func(b *Block, k int, _, _ []int32) error {
		e := r.maxCell(k)
		for y := range int32(BlockSize) {
			for x := range int32(BlockSize) {
				u := b.Surface(int(x), int(y))
				p := min(e.gx*x, e.gx*(x+1)) + min(e.gy*y, e.gy*(y+1))
				if lim := e.mx - int32(e.q>>(4*(y/16*4+x/16))&15)*e.st + p; u > lim {
					return corrupt("block %d: pyramid allows %d cm, surface reaches %d cm", k, lim, u)
				}
				if m := min(r.max256[k/r.w/4*r.w256+k%r.w/4], r.max1024[k/r.w/16*r.w1024+k%r.w/16]); u > m {
					return corrupt("block %d: coarse pyramid level too low", k)
				}
			}
		}
		return nil
	})
}

// CompareRaster decodes a tile and compares it with the source raster. The terrain error must be in the limits, and the
// surface must not be too low. It ignores the blocks with skip set and the cells without data.
func CompareRaster(ctx context.Context, d []byte, src Raster, skip []bool) error {
	r, err := parseTile(d, true)
	if err != nil {
		return err
	}
	return r.each(ctx, src, func(b *Block, k int, t, o []int32) error {
		if skip != nil && skip[k] {
			return nil
		}
		p := &r.prof[r.blkD[r.blkO[r.ord.pos[k]]]>>6]
		for y := range BlockSize {
			for x := range BlockSize {
				if b.Source(x, y).Kind == NoData { // these heights are only filler
					continue
				}
				j := y*r.w*BlockSize + k%r.w*BlockSize + x
				lim := p.e
				if o[j] >= p.ot {
					lim = max(p.e, p.eo)
				}
				if d := rans.Abs(b.Terrain(x, y) - t[j]); d > lim {
					return fmt.Errorf("ridgeline: block %d cell %d,%d: ground off by %d cm, limit %d", k, x, y, d, lim)
				}
				if u := b.Surface(x, y); u < t[j]+o[j] {
					return fmt.Errorf("ridgeline: block %d cell %d,%d: top %d cm below source", k, x, y, t[j]+o[j]-u)
				}
			}
		}
		return nil
	})
}

// each decodes all blocks on several goroutines and calls f. If src is set, f also gets the source rows.
func (r *tile) each(ctx context.Context, src Raster, f func(b *Block, k int, t, o []int32) error) error {
	n := min(runtime.GOMAXPROCS(0), 8, r.h)
	errs := make([]error, n)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	for g := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var b Block
			var sc [gridN * gridN]int32
			var t, o []int32
			if src != nil {
				t, o = make([]int32, r.w*BlockSize*BlockSize), make([]int32, r.w*BlockSize*BlockSize)
			}
			for by := g; by < r.h; by += n {
				if errs[g] = ctx.Err(); errs[g] != nil {
					return
				}
				if src != nil {
					if errs[g] = src.Rows(ctx, by*BlockSize, (by+1)*BlockSize, t, o); errs[g] != nil {
						cancel()
						return
					}
				}
				for bx := range r.w {
					k := by*r.w + bx
					err := r.decode(k, &b, nil, &sc)
					if err == nil {
						err = f(&b, k, t, o)
					}
					if err != nil {
						errs[g] = err
						cancel()
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil && e != context.Canceled {
			return e
		}
	}
	return ctx.Err()
}
