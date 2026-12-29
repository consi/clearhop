package ridgeline

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// countingReader counts the bytes that an import reads. It can damage some bytes for the first reads.
type countingReader struct {
	b      []byte
	bytes  atomic.Int64
	calls  atomic.Int64
	bad    int64 // position of the damage
	damage atomic.Int32
}

func (r *countingReader) ReadAt(p []byte, at int64) (int, error) {
	n := copy(p, r.b[min(at, int64(len(r.b))):])
	r.bytes.Add(int64(n))
	r.calls.Add(1)
	if r.bad >= at && r.bad < at+int64(n) && r.damage.Add(-1) >= 0 {
		p[r.bad-at] ^= 0x40
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// wideW is the width of the hills in blocks.
const wideW = 20

// wide is a tile of the standard size: hills in the west, and no data in the other part.
type wide struct {
	hills
	add int32 // cm
}

func (w wide) Rows(_ context.Context, y0, y1 int, t, o []int32) error {
	b := w.id.Bounds()
	for i := range t {
		t[i], o[i] = 30000, 0
		if x := i % TileSize; x < wideW*BlockSize {
			t[i], o[i] = w.cell(int(b.MinE)+x, int(b.MaxN)-y0-i/TileSize)
			t[i] += w.add
		}
	}
	return nil
}

// tile encodes the blocks for which in is true, with one source.
func (w wide) tile(t testing.TB, year int, in func(x int) bool) []byte {
	spec := TileSpec{ID: w.id, Sources: []Source{{Kind: NoData}, {Kind: LidarEVRF, Year: year, StepCM: 100, SigmaTerrain: 5, SigmaSurface: 5, ID: "a", License: "l"}}, CellSource: make([]uint8, 64*tileBlocks*tileBlocks)}
	for i := range spec.CellSource {
		if x := i % (tileBlocks * 8); x < wideW*8 && in(x/8) {
			spec.CellSource[i] = 1
		}
	}
	d, _, err := EncodeTile(t.Context(), spec, w)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func testBorders(t testing.TB) *Borders {
	m, err := ParseBorders(bordersFile(t))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// equalBlocks compares the decoded heights and the bands of the blocks in mask.
func equalBlocks(t *testing.T, a, b []byte, mask []bool) {
	t.Helper()
	x, e1 := parseTile(a, true)
	y, e2 := parseTile(b, true)
	if err := errors.Join(e1, e2); err != nil {
		t.Fatal(err)
	}
	var p, q Block
	var s [gridN * gridN]int32
	for k, ok := range mask {
		if !ok {
			continue
		}
		if err := errors.Join(x.decode(k, &p, nil, &s), y.decode(k, &q, nil, &s)); err != nil {
			t.Fatal(err)
		}
		for i := range BlockSize * BlockSize {
			u, v := i%BlockSize, i/BlockSize
			if p.Terrain(u, v) != q.Terrain(u, v) || p.Surface(u, v) != q.Surface(u, v) || *p.Source(u, v) != *q.Source(u, v) {
				t.Fatalf("block %d cell %d,%d is different", k, u, v)
			}
		}
		if p.Sigma() != q.Sigma() || !bytes.Equal(x.pyramid[int(x.ord.pos[k])*pyramidEntry:][:pyramidEntry], y.pyramid[int(y.ord.pos[k])*pyramidEntry:][:pyramidEntry]) {
			t.Fatalf("block %d: other error or pyramid", k)
		}
		for _, o := range x.opt {
			f, e1 := x.band(o.Tag)
			g, e2 := y.band(o.Tag)
			if err := errors.Join(e1, e2); err != nil {
				t.Fatal(err)
			}
			c, d := make([]int32, f.n*f.n), make([]int32, f.n*f.n)
			if err := errors.Join(f.decode(k, c), g.decode(k, d)); err != nil || !slices.Equal(c, d) {
				t.Fatalf("band %s block %d: %v", o.Tag, k, err)
			}
		}
	}
}

func dataMask(t *testing.T, d []byte) []bool {
	r, err := parseTile(d, true)
	if err != nil {
		t.Fatal(err)
	}
	o := make([]bool, r.w*r.h)
	for k := range o {
		o[k] = !r.void(k)
	}
	return o
}

func withBands(t *testing.T, d []byte) []byte {
	cover, e1 := EncodeBand(LandCover, "class", Classes, 16, tileBlocks*tileBlocks, func(k int, d []int32) {
		for i := range d {
			d[i] = int32(k/7+i/(1+k%50)) % 8
		}
	})
	trees, e2 := EncodeBand(TreeDensity, "1/7", Levels, 8, tileBlocks*tileBlocks, func(k int, d []int32) {
		for i := range d {
			d[i] = int32((k + i) % 8 * (k % 3 / 2))
		}
	})
	d, e3 := ReplaceBands(d, cover, trees)
	if err := errors.Join(e1, e2, e3); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestExport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ids := []TileID{{30, 20}, {30, 21}}
	full := map[TileID][]byte{}
	for _, id := range ids {
		full[id] = withBands(t, wide{hills: hills{id}}.tile(t, 2024, func(int) bool { return true }))
		if err := WriteTile(dir, id, full[id]); err != nil {
			t.Fatal(err)
		}
	}
	src, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	m := testBorders(t)
	units := m.TileUnits(ids[0])
	path := filepath.Join(t.TempDir(), "all.rlef")
	info := ExportInfo{Created: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC), Program: "test"}
	x, err := WriteExport(t.Context(), path, src, m, info)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw := len(full[ids[0]]) + len(full[ids[1]])
	t.Logf("%d bytes of tiles, export %d bytes, %d segments", raw, len(b), len(x.segments))
	if len(b) >= raw {
		t.Error("the export is larger than the tiles")
	}
	open := func(r *countingReader) *ExportFile {
		t.Helper()
		x, err := OpenExport(r, int64(len(r.b)))
		if err != nil {
			t.Fatal(err)
		}
		return x
	}

	// everything
	x = open(&countingReader{b: b})
	if !x.Info.Created.Equal(info.Created) || len(x.Units) < 3 {
		t.Errorf("%+v", x.Info)
	}
	all := x.Select([]string{""}, nil)
	if len(all) != 2 {
		t.Fatal(len(all), "tiles")
	}
	for _, p := range all {
		d, err := x.ReadTile(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBytes(t.Context(), d, true); err != nil {
			t.Fatal(err)
		}
		equalBlocks(t, full[p.ID], d, dataMask(t, full[p.ID]))
	}

	// one municipality reads only its part
	var code []string
	for _, u := range x.Units {
		if u.Blocks > 200 && u.Blocks < 2*wideW*tileBlocks/3 && slices.ContainsFunc(x.Select([]string{u.Code}, nil), func(p TilePart) bool { return p.ID == ids[0] }) {
			code = []string{u.Code}
			break
		}
	}
	if code == nil {
		t.Fatalf("no municipality for the test: %+v", x.Units)
	}
	r := &countingReader{b: b}
	x = open(r)
	one := x.Select(code, nil)
	var part []byte
	for _, p := range one {
		d, err := x.ReadTile(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		if p.ID == ids[0] {
			part = d
			mask, have := units.Touch(code[0]), dataMask(t, full[p.ID])
			for k := range mask {
				mask[k] = mask[k] && have[k]
			}
			equalBlocks(t, full[p.ID], d, mask)
			if got := dataMask(t, d); !slices.Equal(got, mask) {
				t.Error("the part has other blocks than the municipality")
			}
		}
	}
	if part == nil {
		t.Fatal("no part of the first tile")
	}
	if r.bytes.Load() > int64(len(b))*3/4 {
		t.Errorf("one municipality of %d needs %d of %d bytes", len(x.Units), r.bytes.Load(), len(b))
	}
	seen := map[string]bool{}
	for _, p := range one {
		for _, s := range p.Segments {
			seen[s] = true
		}
	}
	if l := x.Select(code, func(_ TileID, s string) bool { return seen[s] }); len(l) != 0 {
		t.Error("installed segments are selected again")
	}

	// two parts together are the same as the original
	id0 := slices.IndexFunc(all, func(p TilePart) bool { return p.ID == ids[0] })
	rest, err := x.ReadTile(t.Context(), all[id0])
	if err != nil {
		t.Fatal(err)
	}
	d, n, err := MergeTiles(t.Context(), part, rest)
	if err != nil || n == 0 {
		t.Fatal(n, err)
	}
	if _, err := VerifyBytes(t.Context(), d, true); err != nil {
		t.Fatal(err)
	}
	equalBlocks(t, full[ids[0]], d, dataMask(t, full[ids[0]]))
	if e, n, err := MergeTiles(t.Context(), d, part); err != nil || n != 0 || !bytes.Equal(e, d) {
		t.Error("a merge with equal data changed the tile:", n, err)
	}

	// damage: one bad read is repeated, a damaged file is an error
	g := x.segments[len(x.segments)-1]
	r = &countingReader{b: b, bad: g.offset + 5}
	r.damage.Store(1)
	x = open(r)
	last := x.Select([]string{""}, nil)
	read := func() (err error) {
		for _, p := range last {
			if _, e := x.ReadTile(t.Context(), p); e != nil {
				err = e
			}
		}
		return
	}
	if err := read(); err != nil {
		t.Error("one bad read:", err)
	}
	r.damage.Store(100)
	if err := read(); !errors.Is(err, ErrCorrupt) {
		t.Error("a damaged segment:", err)
	}
	for _, at := range []int{2, 9, 40, 70} {
		c := slices.Clone(b)
		c[at] ^= 1
		if _, err := OpenExport(bytes.NewReader(c), int64(len(c))); err == nil {
			t.Error("no error for damage at byte", at)
		}
	}
	if _, err := OpenExport(bytes.NewReader(b[:len(b)-1]), int64(len(b)-1)); !errors.Is(err, ErrCorrupt) {
		t.Error("a short file:", err)
	}

	// an export of one municipality has the same segments
	small := filepath.Join(t.TempDir(), "one.rlef")
	info.Areas = []ExportArea{{Key: "municipality:" + code[0], Name: "One", Code: code[0]}}
	y, err := WriteExport(t.Context(), small, src, m, info)
	if err != nil {
		t.Fatal(err)
	}
	if len(y.segments) >= len(x.segments) || y.Bytes >= x.Bytes {
		t.Error("a partial export is not smaller")
	}
	info.Areas[0].Code = "99"
	if _, err := WriteExport(t.Context(), small, src, m, info); !errors.Is(err, ErrNoData) {
		t.Error("an export without data:", err)
	}
}

func TestMergeSurveys(t *testing.T) {
	t.Parallel()
	h := hills{TileID{30, 20}}
	a := wide{h, 0}.tile(t, 2024, func(x int) bool { return x < wideW/2 })
	b := wide{h, 150}.tile(t, 2025, func(x int) bool { return x >= wideW/2 })
	d, n, err := MergeTiles(t.Context(), a, b)
	if err != nil || n != wideW*tileBlocks/2 {
		t.Fatal(n, err)
	}
	if _, err := VerifyBytes(t.Context(), d, true); err != nil {
		t.Fatal(err)
	}
	// away from the seam the blocks are exact; at the seam the surface must not be lower than the surface of the source
	west, east, seam := make([]bool, tileBlocks*tileBlocks), make([]bool, tileBlocks*tileBlocks), 0
	r, _ := parseTile(d, true)
	q, _ := parseTile(b, true)
	var x, y Block
	var s [gridN * gridN]int32
	for k := range west {
		c := k % tileBlocks
		west[k], east[k] = c < wideW/2, c > wideW/2 && c < wideW
		if c != wideW/2 {
			continue
		}
		if err := errors.Join(r.decode(k, &x, nil, &s), q.decode(k, &y, nil, &s)); err != nil {
			t.Fatal(err)
		}
		for i := range BlockSize * BlockSize {
			u, v := i%BlockSize, i/BlockSize
			if x.Surface(u, v) < y.Terrain(u, v)+y.Obstacle(u, v) {
				t.Fatalf("block %d cell %d,%d: the surface is too low", k, u, v)
			}
			if x.Terrain(u, v) != y.Terrain(u, v) {
				seam++
			}
		}
	}
	equalBlocks(t, a, d, west)
	equalBlocks(t, b, d, east)
	if seam == 0 {
		t.Error("the surveys have no seam, so the test has no value")
	}
}

// TestMergeSources adds newer surveys many times. The list of sources must have only the sources that the blocks use.
func TestMergeSources(t *testing.T) {
	t.Parallel()
	h := hills{TileID{30, 20}}
	d := wide{h, 0}.tile(t, 2000, func(int) bool { return true })
	for i := range 3 {
		var err error
		if d, _, err = MergeTiles(t.Context(), d, wide{h, 0}.tile(t, 2010+i, func(x int) bool { return x < 4+i })); err != nil {
			t.Fatal(err)
		}
	}
	i, err := VerifyBytes(t.Context(), d, true)
	if err != nil {
		t.Fatal(err)
	}
	var years []int
	for _, s := range i.Sources {
		if s.Kind != NoData {
			years = append(years, s.Year)
		}
	}
	slices.Sort(years)
	if !slices.Equal(years, []int{2000, 2012}) || len(i.Sources) != 3 {
		t.Errorf("%d sources, years %v", len(i.Sources), years)
	}
}

// ramp is a tile with data in a few blocks at the corner. It is fast to encode.
type rampRaster struct{}

var ramp rampRaster

func (rampRaster) Rows(_ context.Context, y0, _ int, t, o []int32) error {
	for i := range t {
		t[i], o[i] = 0, 0
		if x, y := i%TileSize, y0+i/TileSize; x < 400 && y < 400 {
			t[i], o[i] = int32(10000+x*7+y*y%50), int32(x*y%7/6*900)
		}
	}
	return nil
}
func (r rampRaster) tile(t testing.TB) []byte {
	spec := TileSpec{ID: TileID{30, 20}, Sources: []Source{{Kind: NoData}, {Kind: LidarEVRF, Year: 2024, StepCM: 100, SigmaTerrain: 5, SigmaSurface: 5}}, CellSource: make([]uint8, 64*tileBlocks*tileBlocks)}
	for i := range spec.CellSource {
		if i%(tileBlocks*8) < 40 && i/(tileBlocks*8) < 40 {
			spec.CellSource[i] = 1
		}
	}
	d, _, err := EncodeTile(t.Context(), spec, r)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func FuzzImport(f *testing.F) {
	d := ramp.tile(f)
	u := testBorders(f).TileUnits(TileID{30, 20})
	head, _, _, seg, err := packTile(d, u, []string{""})
	if err != nil {
		f.Fatal(err)
	}
	fr, err := parseFrame(head)
	if err != nil {
		f.Fatal(err)
	}
	sort := slices.MinFunc(seg, func(a, b []byte) int { return len(a) - len(b) })
	f.Add(sort, head)
	part := newPartTile(TileID{30, 20}, fr)
	f.Fuzz(func(t *testing.T, s, h []byte) {
		if _, err := parseFrame(h); err != nil && !errors.Is(err, ErrCorrupt) {
			t.Fatal(err)
		}
		if err := part.add(s); err != nil && !errors.Is(err, ErrCorrupt) {
			t.Fatal(err)
		}
	})
}
