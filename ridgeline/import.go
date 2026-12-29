package ridgeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// ExportFile is an open export file. It reads only the parts that are necessary, so the source can be on a web server.
type ExportFile struct {
	Info  ExportInfo
	ID    string // identifies the complete content: a part of the SHA-256 of the index, which has the checksums of all parts
	Bytes int64
	Units []ExportUnit // in the sequence of their codes

	r        io.ReaderAt
	tiles    []exportTile
	segments []segment
	files    []exportPart
}

const (
	firstRead = 64 << 10  // the index of a county fits
	maxIndex  = 64 << 20  // protects against damaged files
	joinGap   = 64 << 10  // read a gap of this size with its neighbours, because a new request costs more
	maxRead   = 32 << 20  // one request
	maxPart   = 128 << 20 // one segment or frame
)

// OpenExport reads the index of an export file and examines its checksum.
func OpenExport(r io.ReaderAt, size int64) (x *ExportFile, err error) {
	defer guard(&err, "export index")
	b := make([]byte, min(size, firstRead))
	if _, err := r.ReadAt(b, 0); err != nil && err != io.EOF {
		return nil, err
	}
	if len(b) >= 4 && string(b[:4]) == "LPB1" {
		return nil, fmt.Errorf("%w: it is one tile, boundary or climate file of a store (.lpb)", ErrNotExport)
	}
	if len(b) < 4 || string(b[:4]) != exportMagic {
		return nil, ErrNotExport
	}
	if len(b) < preambleSize {
		return nil, corrupt("the export file has only %d bytes", size)
	}
	le := binary.LittleEndian
	if v := le.Uint16(b[4:]); v != exportVersion {
		return nil, fmt.Errorf("%w: export version %d", ErrVersion, v)
	}
	n := int64(le.Uint32(b[8:]))
	if total := le.Uint64(b[12:]); total != uint64(size) {
		return nil, corrupt("the export file has %d bytes, its header says %d", size, total)
	}
	if n > maxIndex || preambleSize+n > size {
		return nil, corrupt("the index has %d bytes", n)
	}
	if have := int64(len(b)); have < preambleSize+n {
		b = append(b, make([]byte, preambleSize+n-have)...)
		if _, err := r.ReadAt(b[have:], have); err != nil && err != io.EOF {
			return nil, err
		}
	}
	z := b[preambleSize : preambleSize+n]
	h := sha256.New()
	h.Write(b[:20])
	h.Write(z)
	if !bytes.Equal(h.Sum(nil), b[32:64]) {
		return nil, corrupt("export index checksum")
	}
	o, err := inflate(z)
	if err != nil {
		return nil, err
	}
	x = &ExportFile{r: r, Bytes: size, ID: hex.EncodeToString(b[32:48])}
	uv := func() int {
		v, n := binary.Uvarint(o)
		if o = o[n:]; v > 1<<40 {
			panic("large value")
		}
		return int(v)
	}
	k := uv()
	if err := json.Unmarshal(o[:k], &x.Info); err != nil {
		return nil, corrupt("export description: %v", err)
	}
	o = o[k:]
	for range uv() {
		u := ExportUnit{Code: string(o[:6])}
		o = o[6:]
		u.Blocks, u.Total = uv(), uv()
		x.Units = append(x.Units, u)
	}
	for range uv() {
		t := exportTile{id: TileID{uv(), uv()}, length: uv()}
		if t.id.E > 60 || t.id.N > 60 || t.length > maxPart {
			return nil, corrupt("tile %v of %d bytes", t.id, t.length)
		}
		x.tiles = append(x.tiles, t)
	}
	for range uv() {
		g := segment{tile: uv(), set: make([]int, uv())}
		last := 0
		for i := range g.set {
			last += uv()
			g.set[i] = last
			_ = x.Units[last]
		}
		g.blocks, g.length = uv(), uv()
		_ = x.tiles[g.tile]
		if g.length > maxPart || len(g.set) == 0 {
			return nil, corrupt("segment of %d bytes", g.length)
		}
		x.segments = append(x.segments, g)
	}
	for i := range x.tiles {
		o = o[copy(x.tiles[i].hash[:], o[:hashSize]):]
	}
	for i := range x.segments {
		o = o[copy(x.segments[i].hash[:], o[:hashSize]):]
	}
	if len(o) > 0 { // the first files did not have this list
		for range uv() {
			k := uv()
			f := exportPart{name: string(o[:k])}
			o = o[k:]
			if f.length = uv(); f.length > maxPart {
				return nil, corrupt("%s has %d bytes", f.name, f.length)
			}
			o = o[copy(f.hash[:], o[:hashSize]):]
			x.files = append(x.files, f)
		}
	}
	return x, x.place(preambleSize + n)
}

// File reads the climate file or the boundary file. It gives ErrNoData if the export does not have the file.
func (x *ExportFile) File(name string) ([]byte, error) {
	for _, f := range x.files {
		if f.name != name {
			continue
		}
		b := make([]byte, f.length)
		for range 3 {
			if err := x.read(b, f.offset); err != nil {
				return nil, err
			}
			if equalHash(b, f.hash) {
				return b, nil
			}
		}
		return nil, corrupt("%s in the export file: checksum", name)
	}
	return nil, ErrNoData
}

// Files returns the names of the files that File can read.
func (x *ExportFile) Files() (o []string) {
	for _, f := range x.files {
		o = append(o, f.name)
	}
	return
}

// TilePart is the part of a tile that an import needs.
type TilePart struct {
	ID       TileID
	Bytes    int64    // to read, without the gaps between the segments
	Segments []string // checksums; equal checksums mean equal content
	tile     int
	list     []int
}

// Select finds the segments that touch the given TERYT codes: two digits for a voivodeship, four for a county, six for a
// municipality, and none for all data. The function have tells which segments of a tile are installed; it can be nil.
func (x *ExportFile) Select(codes []string, have func(id TileID, segment string) bool) []TilePart {
	hit := make([]bool, len(x.Units))
	for i, u := range x.Units {
		hit[i] = slices.ContainsFunc(codes, func(c string) bool { return setTouches(u.Code, c) })
	}
	parts := map[int]*TilePart{}
	for i, g := range x.segments {
		if !slices.ContainsFunc(g.set, func(u int) bool { return hit[u] }) {
			continue
		}
		h, id := hex.EncodeToString(g.hash[:]), x.tiles[g.tile].id
		if have != nil && have(id, h) {
			continue
		}
		p := parts[g.tile]
		if p == nil {
			p = &TilePart{ID: id, tile: g.tile, Bytes: int64(x.tiles[g.tile].length)}
			parts[g.tile] = p
		}
		p.Bytes += int64(g.length)
		p.list = append(p.list, i)
		p.Segments = append(p.Segments, h)
	}
	var o []TilePart
	for _, p := range parts {
		o = append(o, *p)
	}
	sort.Slice(o, func(i, j int) bool { return x.segments[o[i].list[0]].offset < x.segments[o[j].list[0]].offset })
	return o
}

type byteRange struct{ offset, end int64 }

// ReadTile reads the segments and builds a tile that has only their blocks. It examines the checksum of each segment before it
// uses the content, and it reads a damaged segment one more time.
func (x *ExportFile) ReadTile(ctx context.Context, p TilePart) ([]byte, error) {
	t := &x.tiles[p.tile]
	want := []byteRange{{t.offset, t.offset + int64(t.length)}}
	for _, i := range p.list {
		g := &x.segments[i]
		want = append(want, byteRange{g.offset, g.offset + int64(g.length)})
	}
	data := map[int64][]byte{}
	for i := 0; i < len(want); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		j := i + 1
		for j < len(want) && want[j].offset-want[j-1].end <= joinGap && want[j].end-want[i].offset <= maxRead {
			j++
		}
		b := make([]byte, want[j-1].end-want[i].offset)
		if err := x.read(b, want[i].offset); err != nil {
			return nil, err
		}
		for _, s := range want[i:j] {
			data[s.offset] = b[s.offset-want[i].offset : s.end-want[i].offset]
		}
		i = j
	}
	get := func(offset int64, length int, h segmentHash, what string) ([]byte, error) {
		b := data[offset]
		for try := 0; !equalHash(b, h); try++ {
			if try == 2 {
				return nil, corrupt("%s at byte %d of the export file: checksum", what, offset)
			}
			b = make([]byte, length)
			if err := x.read(b, offset); err != nil {
				return nil, err
			}
		}
		return b, nil
	}
	b, err := get(t.offset, t.length, t.hash, "tile frame")
	if err != nil {
		return nil, err
	}
	f, err := parseFrame(b)
	if err != nil {
		return nil, err
	}
	n := newPartTile(p.ID, f)
	for _, i := range p.list {
		g := &x.segments[i]
		if b, err = get(g.offset, g.length, g.hash, "segment"); err != nil {
			return nil, err
		}
		if err := n.add(b); err != nil {
			return nil, err
		}
	}
	return n.finish(ctx)
}

func (x *ExportFile) read(b []byte, at int64) error {
	n, err := x.r.ReadAt(b, at)
	if n == len(b) {
		return nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// partTile builds a tile from segments.
type partTile struct {
	*frame
	id     TileID
	src    *sourceMap
	blocks [][]byte
	posts  []int32
	flat   [][]byte   // for each band
	bodies [][][]byte // for each band and block
}

func newPartTile(id TileID, f *frame) *partTile {
	const n = tileBlocks * tileBlocks
	p := &partTile{frame: f, id: id, blocks: make([][]byte, n), posts: make([]int32, (tileBlocks*8+1)*(tileBlocks*8+1))}
	z := &sourceMap{src: slices.Clone(f.sources), a: make([]uint8, n), b: make([]uint8, n), mask: map[int]uint64{}, errCode: make([]uint8, n)}
	void := slices.IndexFunc(z.src, func(s Source) bool { return s.Kind == NoData })
	if void < 0 {
		void = len(z.src)
		z.src = append(z.src, Source{Kind: NoData})
	}
	for k := range n {
		z.a[k], z.b[k], z.errCode[k] = uint8(void), noSecond, 255
	}
	p.src = z
	for _, b := range f.bands {
		var m []byte
		if b.flat {
			m = make([]byte, n)
		}
		p.flat, p.bodies = append(p.flat, m), append(p.bodies, make([][]byte, n))
	}
	return p
}

func (p *partTile) add(d []byte) (err error) {
	defer guard(&err, "export segment")
	z, n := binary.Uvarint(d)
	m, err := inflate(d[n : n+int(z)])
	if err != nil {
		return err
	}
	d = d[n+int(z):]
	uv := func() int { v, n := binary.Uvarint(m); m = m[n:]; return int(v) }
	take := func(n int) []byte { b := d[:n:n]; d = d[n:]; return b }
	count := uv()
	if count < 1 || count > len(p.blocks) {
		return corrupt("export segment with %d blocks", count)
	}
	l := make([]int, 0, count)
	for at := 0; len(l) < count; {
		at += uv()
		n := uv()
		if n < 1 || n > count-len(l) || at+n > len(p.blocks) {
			return corrupt("export segment has bad block numbers")
		}
		for range n {
			l = append(l, at)
			at++
		}
	}
	for _, c := range [][]uint8{p.src.a, p.src.b, p.src.errCode} {
		for i, k := range l {
			c[k] = m[i]
		}
		m = m[count:]
	}
	for _, k := range l {
		if int(p.src.a[k]) >= len(p.sources) || p.src.b[k] != noSecond && int(p.src.b[k]) >= len(p.sources) {
			return corrupt("export segment uses a source that does not exist")
		}
		if p.src.b[k] != noSecond {
			p.src.mask[k] = binary.LittleEndian.Uint64(m)
			m = m[8:]
		}
	}
	var r rans.Reader
	r.Reset(take(uv()), p.frame.posts)
	walkPosts(l, tileBlocks, func(x, y int, q int32, ctx uint8) int32 {
		v := q + r.Next(int(ctx))
		p.posts[y*(tileBlocks*8+1)+x] = v
		return v
	})
	if err := complete(&r, "export segment"); err != nil {
		return err
	}
	for _, k := range l {
		p.blocks[k] = take(uv())
	}
	for i, b := range p.frame.bands {
		if b.flat {
			for j, k := range l {
				p.flat[i][k] = m[j]
			}
			m = m[count:]
		}
		for _, k := range l {
			if !b.flat || p.flat[i][k] == mixed {
				p.bodies[i][k] = take(uv())
			}
		}
	}
	if len(d) != 0 || len(m) != 0 {
		return corrupt("export segment has %d bytes too many", len(d)+len(m))
	}
	return nil
}

// finish builds the file. The pyramid is not in the export, because the decoded blocks give it exactly.
func (p *partTile) finish(ctx context.Context) ([]byte, error) {
	const w = tileBlocks
	e := &encoder{nx: w*8 + 1, ny: w*8 + 1, posts: p.posts}
	e.ntx = (e.nx + postChunk - 1) / postChunk
	posts, table := e.postSection()
	le := binary.LittleEndian
	var dir, dat []byte
	ord := orderFor(w, w)
	for _, k := range ord.raster {
		b := p.blocks[k]
		if b == nil {
			b = []byte{0} // a block of posts only
		}
		if len(b) > 65535 {
			return nil, corrupt("block of %d bytes", len(b))
		}
		dir = le.AppendUint16(dir, uint16(len(b)))
		dat = append(dat, b...)
	}
	pyramid := make([]byte, w*w*pyramidEntry)
	sec := []Section{{"PROF", p.prof}, {"TABS", append(table, p.tables...)}, {"SRCE", p.src.bytes(w)}, {"INDX", pyramid}, {"NODE", posts}, {"BLKS", append(dir, dat...)}}
	for i, b := range p.bands {
		o := slices.Clone(b.head)
		if b.flat {
			m := deflated(p.flat[i])
			o = append(le.AppendUint32(o, uint32(len(m))), m...)
		}
		var s []byte
		for k, q := range p.bodies[i] {
			if !b.flat || p.flat[i][k] == mixed {
				if len(q) > 65535 {
					return nil, corrupt("band block of %d bytes", len(q))
				}
				o = le.AppendUint16(o, uint16(len(q)))
				s = append(s, q...)
			}
		}
		sec = append(sec, Section{b.tag, append(o, s...)})
	}
	h := header{w, w, p.om, p.id.E * TileSize, (p.id.N+1)*TileSize - 1, p.cellMM}
	r, err := parseTile(buildContainer(h, sec), true)
	if err != nil {
		return nil, err
	}
	for _, b := range p.bands { // a damaged band must not reach the store
		if _, err := r.band(b.tag); err != nil {
			return nil, err
		}
	}
	err = r.each(ctx, nil, func(b *Block, k int, _, _ []int32) error {
		var tops [BlockSize * BlockSize]int32
		for y := range BlockSize {
			for x := range BlockSize {
				tops[y*BlockSize+x] = b.Surface(x, y)
			}
		}
		putPyramid(pyramid[int(ord.pos[k])*pyramidEntry:], &tops)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return buildContainer(h, sec), nil
}
