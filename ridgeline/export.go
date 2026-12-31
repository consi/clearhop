package ridgeline

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// ExportExt is the usual extension of an export file.
const ExportExt = ".rlef"

const (
	exportMagic   = "RLEF"
	exportVersion = 1
	preambleSize  = 64
	hashSize      = 8
	postContexts  = 17
)

// ExportArea is one area that the user selected for an export.
type ExportArea struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Code string `json:"code"` // TERYT code of a voivodeship, county or municipality; empty for the whole country
}

// ExportInfo is the description at the start of an export file.
type ExportInfo struct {
	Created time.Time    `json:"created"`
	Program string       `json:"program,omitempty"`
	Areas   []ExportArea `json:"areas"`
	Notices []string     `json:"notices,omitempty"` // copyright notices of the sources
}

// ExportUnit is the content of an export file for one municipality.
type ExportUnit struct {
	Code   string // six-digit TERYT code
	Blocks int    // blocks of 64 x 64 m with data
	Total  int    // all blocks of the municipality
}

type segmentHash [hashSize]byte

func hashOf(b []byte) (h segmentHash) {
	s := sha256.Sum256(b)
	copy(h[:], s[:])
	return
}

// exportTile is the frame of a tile: the tables and the sources that all its segments use.
type exportTile struct {
	id     TileID
	length int
	hash   segmentHash
	offset int64
}

// segment has the blocks of one tile that touch the same municipalities.
type segment struct {
	tile   int
	set    []int // indices of the municipalities
	length int
	blocks int
	hash   segmentHash
	offset int64
}

// exportPart is a complete file of the store: the climate or the boundaries.
type exportPart struct {
	name   string
	length int
	hash   segmentHash
	offset int64
}

// WriteExport writes the blocks of a store that touch the given areas to one file. Without areas, it writes all blocks. The
// blocks keep their exact values. The climate file and the boundary file of the store are always in the export.
func WriteExport(ctx context.Context, path string, s *Store, m *Borders, info ExportInfo) (*ExportFile, error) {
	ids, err := s.List()
	if err != nil {
		return nil, err
	}
	codes := []string{""}
	if len(info.Areas) > 0 {
		codes = codes[:0]
		for _, a := range info.Areas {
			codes = append(codes, a.Code)
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	body, err := os.CreateTemp(dir, ".export-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(body.Name())
	defer body.Close()

	type part struct {
		set    string
		blocks int
		data   []byte
	}
	type result struct {
		frame []byte
		parts []part
		err   error
	}
	// The tiles go through several goroutines, but the results come in the sequence of ids.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := make([]chan result, len(ids))
	for i := range out {
		out[i] = make(chan result, 1)
	}
	room := make(chan struct{}, max(1, min(8, runtime.GOMAXPROCS(0))))
	go func() {
		for i, id := range ids {
			select {
			case room <- struct{}{}:
			case <-ctx.Done():
				out[i] <- result{err: ctx.Err()}
				return
			}
			go func() {
				var r result
				d, err := os.ReadFile(id.Path(s.dir))
				if err == nil {
					u := m.TileUnits(id)
					var sets []string
					var blocks []int
					var data [][]byte
					r.frame, sets, blocks, data, err = packTile(d, u, codes)
					for j := range sets {
						r.parts = append(r.parts, part{sets[j], blocks[j], data[j]})
					}
				}
				if err != nil && !errors.Is(err, os.ErrNotExist) { // another process can remove a tile during the export
					r.err = fmt.Errorf("tile %v: %w", id, err)
				}
				out[i] <- r
			}()
		}
	}()
	x := &ExportFile{Info: info}
	var frames [][]byte
	names := map[string]int{}
	var sets []string // of each segment
	at := int64(0)
	notices := map[string]bool{}
	for i := range ids {
		var r result
		select {
		case r = <-out[i]:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		<-room
		if r.err != nil {
			return nil, r.err
		}
		if len(r.parts) == 0 {
			continue
		}
		for _, p := range r.parts {
			if _, err := body.Write(p.data); err != nil {
				return nil, err
			}
			x.segments = append(x.segments, segment{tile: len(x.tiles), length: len(p.data), blocks: p.blocks, hash: hashOf(p.data), offset: at})
			at += int64(len(p.data))
			sets = append(sets, p.set)
			for _, c := range strings.Split(p.set, ",") {
				names[c] += p.blocks
			}
		}
		x.tiles = append(x.tiles, exportTile{id: ids[i], length: len(r.frame), hash: hashOf(r.frame)})
		frames = append(frames, r.frame)
		f, err := parseFrame(r.frame)
		if err != nil {
			return nil, err
		}
		for _, q := range f.sources {
			if q.License != "" {
				notices[q.License] = true
			}
		}
	}
	if len(x.segments) == 0 {
		return nil, fmt.Errorf("%w: nothing to export", ErrNoData)
	}
	x.Info.Notices = x.Info.Notices[:0:0]
	for n := range notices {
		x.Info.Notices = append(x.Info.Notices, n)
	}
	sort.Strings(x.Info.Notices)
	number := map[string]int{}
	total := m.blockCounts(names)
	for c, n := range names {
		x.Units = append(x.Units, ExportUnit{c, n, max(n, total[c])})
	}
	slices.SortFunc(x.Units, func(a, b ExportUnit) int { return strings.Compare(a.Code, b.Code) })
	for i, u := range x.Units {
		number[u.Code] = i
	}
	for i := range x.segments {
		for _, c := range strings.Split(sets[i], ",") {
			x.segments[i].set = append(x.segments[i].set, number[c])
		}
	}
	// A county is one continuous part of the file, and in the county each tile is continuous. Thus an import needs few requests.
	county := func(g *segment) string { return x.Units[g.set[0]].Code[:4] }
	slices.SortStableFunc(x.segments, func(a, b segment) int {
		t, u := x.tiles[a.tile].id, x.tiles[b.tile].id
		return cmp.Or(strings.Compare(county(&a), county(&b)), cmp.Compare(hilbert(t.E, t.N, 256), hilbert(u.E, u.N, 256)), slices.Compare(a.set, b.set))
	})
	var files [][]byte
	for _, name := range []string{ClimateFile, BordersFile} {
		b, err := os.ReadFile(filepath.Join(s.dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, b)
		x.files = append(x.files, exportPart{name: name, length: len(b), hash: hashOf(b)})
	}
	index, err := x.index()
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, ".export-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	w := bufio.NewWriterSize(f, 1<<20)
	w.Write(index)
	for _, b := range frames {
		w.Write(b)
	}
	for i := range x.segments {
		if _, err := io.Copy(w, io.NewSectionReader(body, x.segments[i].offset, int64(x.segments[i].length))); err != nil {
			return nil, err
		}
	}
	for _, b := range files {
		w.Write(b)
	}
	if err := errors.Join(w.Flush(), f.Chmod(0o644), f.Sync(), f.Close(), ctx.Err()); err != nil {
		return nil, err
	}
	if err := x.place(int64(len(index))); err != nil {
		return nil, err
	}
	return x, os.Rename(f.Name(), path)
}

// blockCounts counts all blocks of the given municipalities, also of the tiles that are not installed.
func (m *Borders) blockCounts(codes map[string]int) map[string]int {
	box := map[string]Bounds{}
	for a := range m.Arcs(Bounds{MaxE: 1e6, MaxN: 1e6}, Municipality, 14) {
		for _, u := range []*Unit{a.Left, a.Right} {
			if u == nil || codes[u.Municipality()] == 0 {
				continue
			}
			c := u.Municipality()
			b, ok := box[c]
			for _, p := range a.Points {
				if q := (Bounds{p.E, p.N, p.E, p.N}); ok {
					b = b.Union(q)
				} else {
					b, ok = q, true
				}
			}
			box[c] = b
		}
	}
	tiles := map[TileID]bool{}
	for _, b := range box {
		for _, id := range TilesIn(b) {
			tiles[id] = true
		}
	}
	o := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	room := make(chan struct{}, runtime.GOMAXPROCS(0))
	for id := range tiles {
		wg.Add(1)
		room <- struct{}{}
		go func() {
			defer func() { <-room; wg.Done() }()
			u := m.inside(id)
			n := make([]int, len(u.Sets))
			for _, i := range u.Block {
				n[i]++
			}
			mu.Lock()
			defer mu.Unlock()
			for i, s := range u.Sets {
				if s != "" {
					for _, c := range strings.Split(s, ",") {
						o[c] += n[i]
					}
				}
			}
		}()
	}
	wg.Wait()
	return o
}

// frame has the data that all segments of a tile use.
type frame struct {
	om, cellMM   int
	prof         []byte
	posts        *rans.DecodeTables
	tables       []byte // of the terrain and the obstacles
	sources      []Source
	bands        []frameBand
	postTableRaw []byte
}
type frameBand struct {
	tag  string
	head []byte // codec, size, unit and tables, as in the band section
	flat bool   // the band has a block map
}

func (f *frame) bytes() []byte {
	var o []byte
	put := func(b []byte) { o = append(binary.AppendUvarint(o, uint64(len(b))), b...) }
	o = binary.AppendUvarint(binary.AppendUvarint(o, uint64(f.om)), uint64(f.cellMM))
	put(f.prof)
	put(f.postTableRaw)
	put(f.tables)
	o = append(o, byte(len(f.sources)))
	for _, s := range f.sources {
		o = appendSource(o, s)
	}
	o = append(o, byte(len(f.bands)))
	for _, b := range f.bands {
		o = append(o, b.tag...)
		put(b.head)
	}
	return deflated(o)
}

func parseFrame(d []byte) (f *frame, err error) {
	defer guard(&err, "export frame")
	o, err := inflate(d)
	if err != nil {
		return nil, err
	}
	uv := func() int { x, n := binary.Uvarint(o); o = o[n:]; return int(x) }
	get := func() []byte { n := uv(); b := o[:n:n]; o = o[n:]; return b }
	f = &frame{om: uv(), cellMM: uv(), prof: get(), postTableRaw: get(), tables: get()}
	if f.posts, _, err = rans.ReadTables(f.postTableRaw); err != nil {
		return nil, corrupt("%v", err)
	}
	rest := f.tables
	for range 2 { // damaged tables must not reach a tile
		if _, rest, err = rans.ReadTables(rest); err != nil {
			return nil, corrupt("%v", err)
		}
	}
	n := int(o[0])
	o = o[1:]
	for range n {
		var s Source
		s, o = readSource(o)
		f.sources = append(f.sources, s)
	}
	n = int(o[0])
	o = o[1:]
	for range n {
		b := frameBand{tag: string(o[:4])}
		o = o[4:]
		b.head = get()
		b.flat = BandCodec(b.head[0]) != bandDense
		f.bands = append(f.bands, b)
	}
	return f, nil
}

// packTile splits a tile into a frame and one segment for each set of municipalities.
func packTile(d []byte, u *TileUnits, codes []string) (head []byte, sets []string, blocks []int, segments [][]byte, err error) {
	r, err := parseTile(d, true)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	defer guard(&err, "tile")
	if len(u.Block) != r.w*r.h {
		return nil, nil, nil, nil, errors.New("ridgeline: the tile does not have the standard size")
	}
	list := make([][]int, len(u.Sets))
	for k, i := range u.Block {
		if !r.void(k) {
			list[i] = append(list[i], k)
		}
	}
	f := &frame{om: int(r.om), cellMM: r.cellMM, sources: r.src.src}
	for _, s := range r.crcs {
		switch s.Tag {
		case "PROF":
			f.prof = s.Data
		case "TABS":
			_, rest, err := rans.ReadTables(s.Data)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			f.tables = rest
		}
	}
	var bands []*band
	for _, s := range r.opt {
		b, err := r.band(s.Tag)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		n := 3 + int(s.Data[2])
		_, rest, _ := rans.ReadTables(s.Data[n:])
		bands = append(bands, b)
		f.bands = append(f.bands, frameBand{s.Tag, s.Data[:len(s.Data)-len(rest)], b.flat != nil})
	}
	var h rans.Histogram
	tokens := make([][]rans.Token, len(list))
	for i, l := range list {
		if len(l) == 0 || !slices.ContainsFunc(codes, func(c string) bool { return setTouches(u.Sets[i], c) }) {
			list[i] = nil
			continue
		}
		walkPosts(l, r.w, func(x, y int, p int32, ctx uint8) int32 {
			v := r.post(x, y) / postUnit
			tokens[i] = append(tokens[i], rans.Token{Value: v - p, Ctx: ctx})
			return v
		})
		h.Add(tokens[i], 0)
	}
	table := h.Tables()
	f.postTableRaw = table.AppendTo(nil)
	for i, l := range list {
		if l == nil {
			continue
		}
		var m, data []byte // the small values, and the streams
		m = binary.AppendUvarint(m, uint64(len(l)))
		for j, last := 0, 0; j < len(l); {
			n := 1
			for j+n < len(l) && l[j+n] == l[j]+n {
				n++
			}
			m = binary.AppendUvarint(binary.AppendUvarint(m, uint64(l[j]-last)), uint64(n))
			last = l[j] + n
			j += n
		}
		for _, c := range [][]uint8{r.src.a, r.src.b, r.src.errCode} {
			for _, k := range l {
				m = append(m, c[k])
			}
		}
		for _, k := range l {
			if r.src.b[k] != noSecond {
				m = binary.LittleEndian.AppendUint64(m, r.src.mask[k])
			}
		}
		data = rans.Append(data, tokens[i], table, nil)
		m = binary.AppendUvarint(m, uint64(len(data)))
		for _, k := range l {
			p := r.ord.pos[k]
			b := r.blkD[r.blkO[p]:r.blkO[p+1]]
			m = binary.AppendUvarint(m, uint64(len(b)))
			data = append(data, b...)
		}
		for _, b := range bands {
			for _, k := range l {
				if b.flat != nil {
					m = append(m, b.flat[k])
				}
			}
			for _, k := range l {
				if b.flat == nil || b.flat[k] == mixed {
					s := b.d[b.off[k]:b.off[k+1]]
					m = binary.AppendUvarint(m, uint64(len(s)))
					data = append(data, s...)
				}
			}
		}
		m = deflated(m)
		sets, blocks = append(sets, u.Sets[i]), append(blocks, len(l))
		segments = append(segments, append(append(binary.AppendUvarint(nil, uint64(len(m))), m...), data...))
	}
	return f.bytes(), sets, blocks, segments, nil
}

// walkPosts calls f for each terrain post that the blocks use, from the north-west. It gives f a prediction from the posts that
// f returned before, and the context of the prediction.
func walkPosts(blocks []int, w int, f func(x, y int, p int32, ctx uint8) int32) {
	x0, y0, x1, y1 := w, 1<<30, 0, 0
	for _, k := range blocks {
		x0, y0, x1, y1 = min(x0, k%w), min(y0, k/w), max(x1, k%w), max(y1, k/w)
	}
	nx, ny := (x1-x0+1)*8+1, (y1-y0+1)*8+1
	have, v := make([]bool, nx*ny), make([]int32, nx*ny)
	for _, k := range blocks {
		for j := range 81 {
			have[((k/w-y0)*8+j/9)*nx+(k%w-x0)*8+j%9] = true
		}
	}
	last := int32(0)
	for i := range have {
		if !have[i] {
			continue
		}
		x, y := i%nx, i/nx
		west, north := x > 0 && have[i-1], y > 0 && have[i-nx]
		p, c := last, uint8(postContexts-1)
		switch {
		case west && north && have[i-nx-1]:
			a, b, d := v[i-1], v[i-nx], v[i-nx-1]
			p = max(min(a, b), min(max(a, b), a+b-d))
			c = uint8(min(postContexts-4, bits.Len32(uint32(rans.Abs(a-d)+rans.Abs(b-d)))))
		case west:
			p, c = v[i-1], postContexts-3
		case north:
			p, c = v[i-nx], postContexts-2
		}
		last = f(x+x0*8, y+y0*8, p, c)
		v[i] = last
	}
}

// index builds the start of the file: the preamble and the table of contents.
func (x *ExportFile) index() ([]byte, error) {
	info, err := json.Marshal(x.Info)
	if err != nil {
		return nil, err
	}
	o := append(binary.AppendUvarint(nil, uint64(len(info))), info...)
	uv := func(v int) { o = binary.AppendUvarint(o, uint64(v)) }
	uv(len(x.Units))
	for _, u := range x.Units {
		if len(u.Code) != 6 {
			return nil, errors.New("ridgeline: bad municipality code " + u.Code)
		}
		o = append(o, u.Code...)
		uv(u.Blocks)
		uv(u.Total)
	}
	uv(len(x.tiles))
	size := int64(0)
	for _, t := range x.tiles {
		uv(t.id.E)
		uv(t.id.N)
		uv(t.length)
		size += int64(t.length)
	}
	uv(len(x.segments))
	for _, g := range x.segments {
		uv(g.tile)
		uv(len(g.set))
		last := 0
		for _, i := range g.set {
			uv(i - last)
			last = i
		}
		uv(g.blocks)
		uv(g.length)
		size += int64(g.length)
	}
	for _, t := range x.tiles {
		o = append(o, t.hash[:]...)
	}
	for _, g := range x.segments {
		o = append(o, g.hash[:]...)
	}
	uv(len(x.files))
	for _, f := range x.files {
		uv(len(f.name))
		o = append(o, f.name...)
		uv(f.length)
		o = append(o, f.hash[:]...)
		size += int64(f.length)
	}
	z := deflated(o)
	p := make([]byte, preambleSize, preambleSize+len(z))
	copy(p, exportMagic)
	le := binary.LittleEndian
	le.PutUint16(p[4:], exportVersion)
	le.PutUint32(p[8:], uint32(len(z)))
	le.PutUint64(p[12:], uint64(size+int64(preambleSize+len(z))))
	h := sha256.New()
	h.Write(p[:20])
	h.Write(z)
	copy(p[32:], h.Sum(nil))
	x.ID = fmt.Sprintf("%x", p[32:48])
	return append(p, z...), nil
}

// place calculates the offsets from the lengths.
func (x *ExportFile) place(at int64) error {
	for i := range x.tiles {
		x.tiles[i].offset = at
		at += int64(x.tiles[i].length)
	}
	for i := range x.segments {
		x.segments[i].offset = at
		at += int64(x.segments[i].length)
	}
	for i := range x.files {
		x.files[i].offset = at
		at += int64(x.files[i].length)
	}
	if x.Bytes != 0 && at != x.Bytes {
		return corrupt("the index covers %d of %d bytes", at, x.Bytes)
	}
	x.Bytes = at
	return nil
}

func equalHash(b []byte, h segmentHash) bool { g := hashOf(b); return bytes.Equal(g[:], h[:]) }
