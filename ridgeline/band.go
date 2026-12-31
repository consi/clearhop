package ridgeline

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/consi/clearhop/ridgeline/internal/predict"
	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// Tags of the standard bands.
const (
	LandCover   = "clas" // land cover class, see Class
	TreeDensity = "dens" // part of the area that tree crowns cover, in steps of 1/7
)

// Class is a land cover class of the band LandCover.
type Class uint8

const (
	ClassUnknown  Class = iota
	ClassOpen           // fields and grass
	ClassForest         // forest and groups of trees
	ClassShrub          // orchards, shrubs and plantations
	ClassBuilding       // buildings
	ClassUrban          // built-up area between the buildings
	ClassWater          // lakes, rivers and the sea
	ClassBare           // sand, rock, roads and squares
)

// Trees reports whether an object in a place of this class is a tree. In a built-up area it is probably a building.
func (c Class) Trees() bool {
	return c != ClassUnknown && c != ClassBuilding && c != ClassUrban
}

func (c Class) String() string {
	if int(c) < 8 {
		return [...]string{"unknown", "open", "forest", "shrub", "building", "built-up", "water", "bare"}[c]
	}
	return fmt.Sprintf("class %d", uint8(c))
}

// BandCodec selects the prediction of a band.
type BandCodec uint8

const (
	bandDense BandCodec = 1 // the first codec, with a length for each block; only for reading
	// Classes is for values without an order, for example land cover.
	Classes BandCodec = 2
	// Levels is for values with an order, for example a density.
	Levels BandCodec = 3
)

const mixed = 255 // mark in the block map: the block has more than one value

// band is an optional raster next to the heights. A block with one value only is in the block map, so it needs no decoding.
type band struct {
	tag, unit string
	codec     BandCodec
	n         int // values on the side of a block
	t         *rans.DecodeTables
	flat      []byte // value of each block, or mixed; nil for the dense codec
	off       []uint32
	d         []byte
}

// band returns a band. The tile parses each band one time. Coverage calculations read bands many million times from all
// processors, so a band that is ready needs no lock.
func (r *tile) band(tag string) (*band, error) {
	if b := r.parsed(tag); b != nil {
		return b, nil
	}
	return r.parse(tag)
}

// parse is not a part of band, because its defer makes each call slower.
func (r *tile) parse(tag string) (*band, error) {
	for _, s := range r.opt {
		if s.Tag != tag {
			continue
		}
		r.bandMu.Lock()
		defer r.bandMu.Unlock()
		if b := r.parsed(tag); b != nil {
			return b, nil
		}
		b, err := parseBand(s, r.w*r.h)
		if err != nil {
			return nil, err
		}
		l := []*band{b}
		if old := r.bands.Load(); old != nil {
			l = append(l, *old...)
		}
		r.bands.Store(&l)
		return b, nil
	}
	return nil, ErrNoData
}

func (r *tile) parsed(tag string) *band {
	if l := r.bands.Load(); l != nil {
		for _, b := range *l {
			if b.tag == tag {
				return b
			}
		}
	}
	return nil
}

func parseBand(s Section, blocks int) (b *band, err error) {
	defer guard(&err, "band "+s.Tag)
	d := s.Data
	b = &band{tag: s.Tag, codec: BandCodec(d[0]), n: int(d[1]), unit: string(d[3 : 3+int(d[2])])}
	if b.codec < bandDense || b.codec > Levels {
		return nil, fmt.Errorf("%w: band %s uses codec %d", ErrVersion, s.Tag, b.codec)
	}
	if b.n < 1 || b.n > BlockSize {
		return nil, corrupt("band %s has %d values per side", s.Tag, b.n)
	}
	if b.t, d, err = rans.ReadTables(d[3+int(d[2]):]); err != nil {
		return nil, corrupt("%v", err)
	}
	if b.codec == bandDense {
		b.off, b.d, err = directory(d, blocks)
		return b, err
	}
	n := int(binary.LittleEndian.Uint32(d))
	if b.flat, err = inflate(d[4 : 4+n]); err != nil {
		return nil, err
	}
	if len(b.flat) != blocks {
		return nil, corrupt("band %s has a map of %d blocks", s.Tag, len(b.flat))
	}
	count := 0
	for _, v := range b.flat {
		if v == mixed {
			count++
		}
	}
	off, data, err := directory(d[4+n:], count)
	if err != nil {
		return nil, err
	}
	b.d, b.off = data, make([]uint32, blocks+1)
	i := 0
	for k, v := range b.flat {
		b.off[k] = off[i]
		if v == mixed {
			i++
		}
	}
	b.off[blocks] = off[i]
	return b, nil
}

// decode writes the n x n values of block k to dst.
func (b *band) decode(k int, dst []int32) (err error) {
	defer guard(&err, "band block")
	dst = dst[:b.n*b.n]
	d := b.d[b.off[k]:b.off[k+1]]
	if len(d) == 0 {
		v := int32(0)
		if b.flat != nil {
			v = int32(b.flat[k])
		}
		for i := range dst {
			dst[i] = v
		}
		return nil
	}
	var r rans.Reader
	r.Reset(d, b.t)
	for y := range b.n {
		for x := range b.n {
			if b.codec == Classes {
				p, q, c := predict.Class(dst, b.n, x, y)
				switch u := rans.Zigzag(r.Next(c)); u {
				case 0:
					dst[y*b.n+x] = p
				case 1:
					dst[y*b.n+x] = q
				default:
					dst[y*b.n+x] = int32(u - 2)
				}
				continue
			}
			p, c := predict.Median(dst, b.n, x, y)
			dst[y*b.n+x] = p + r.Next(c)
		}
	}
	return complete(&r, "band block")
}

// EncodeBand makes the section of a band for [TileSpec].Bands. The function blocks writes the n x n values of a block, from 0 to
// 254, to dst. The blocks are in raster order.
func EncodeBand(tag, unit string, codec BandCodec, n, blocks int, values func(k int, dst []int32)) (Section, error) {
	if len(tag) != 4 || tag[0] < 'a' || tag[0] > 'z' {
		return Section{}, fmt.Errorf("ridgeline: band tag %q must have four characters and start with a lower-case letter", tag)
	}
	if n < 1 || n > BlockSize || len(unit) > 255 || codec != Classes && codec != Levels {
		return Section{}, errors.New("ridgeline: band has a bad size, unit or codec")
	}
	var h rans.Histogram
	var toks [][]rans.Token
	flat := make([]byte, blocks)
	g := make([]int32, n*n)
	for k := range blocks {
		values(k, g)
		same := true
		for _, v := range g {
			if v < 0 || v >= mixed {
				return Section{}, fmt.Errorf("ridgeline: band %s has the value %d", tag, v)
			}
			same = same && v == g[0]
		}
		if same {
			flat[k] = byte(g[0])
			continue
		}
		flat[k] = mixed
		t := make([]rans.Token, 0, n*n)
		for y := range n {
			for x := range n {
				v := g[y*n+x]
				if codec == Levels {
					p, c := predict.Median(g, n, x, y)
					t = append(t, rans.Token{Value: v - p, Ctx: uint8(c)})
					continue
				}
				p, q, c := predict.Class(g, n, x, y)
				u := uint32(v) + 2
				if v == p {
					u = 0
				} else if v == q {
					u = 1
				}
				t = append(t, rans.Token{Value: rans.Unzigzag(u), Ctx: uint8(c)})
			}
		}
		h.Add(t, 0)
		toks = append(toks, t)
	}
	t := h.Tables()
	o := append([]byte{byte(codec), byte(n), byte(len(unit))}, unit...)
	o = t.AppendTo(o)
	m := deflated(flat)
	o = append(binary.LittleEndian.AppendUint32(o, uint32(len(m))), m...)
	var d []byte
	for _, q := range toks {
		p := len(d)
		d = rans.Append(d, q, t, nil)
		if len(d)-p > 65535 {
			return Section{}, fmt.Errorf("ridgeline: band %s has a block that is too large", tag)
		}
		o = binary.LittleEndian.AppendUint16(o, uint16(len(d)-p))
	}
	return Section{tag, append(o, d...)}, nil
}

// BandAt returns the value of a band at p. It gives ErrNoData if the tile or the band does not exist.
func (c *Cursor) BandAt(tag string, p Point) (int32, error) {
	r, k, x, y, err := c.locate(p)
	if err != nil {
		return 0, err
	}
	q, err := c.bandBlock(r, k, tag)
	if err != nil {
		return 0, err
	}
	return q.at(x, y), nil
}

// bandCells has the values of a band in one block.
type bandCells struct {
	same int32 // the value of all cells, or -1
	n    int   // values on the side of the block
	v    []uint8
}

func (q *bandCells) at(x, y int) int32 {
	if q.same >= 0 {
		return q.same
	}
	return int32(q.v[y*q.n/BlockSize*q.n+x*q.n/BlockSize])
}

// bandBlock returns the values of a band in block k. They stay valid until the cursor reads the band of another block. It gives
// ErrNoData if the tile does not have the band.
func (c *Cursor) bandBlock(r *tile, k int, tag string) (bandCells, error) {
	// A path reads some samples of the same block one after the other.
	var l *lastBand
	switch tag {
	case LandCover:
		l = &c.last[0]
	case TreeDensity:
		l = &c.last[1]
	default: // it can use the buffer of the land cover
		c.last[0] = lastBand{}
		return c.readBand(r, k, tag)
	}
	if l.of != (cacheKey{r, int32(k)}) {
		q, err := c.readBand(r, k, tag)
		if err != nil {
			l.of = cacheKey{}
			return q, err
		}
		l.of, l.cells = cacheKey{r, int32(k)}, q
	}
	return l.cells, nil
}

// lastBand has the result of the last call of bandBlock for a band.
type lastBand struct {
	of    cacheKey
	cells bandCells
}

func (c *Cursor) readBand(r *tile, k int, tag string) (bandCells, error) {
	b, err := r.band(tag)
	if err != nil {
		return bandCells{}, err
	}
	if b.flat != nil && b.flat[k] != mixed {
		return bandCells{same: int32(b.flat[k])}, nil
	}
	// Paths from one site read almost the same blocks again and again, and models read land cover and density in turn. So there
	// is space for 32 x 32 blocks of two bands. A path of some kilometres fits into it.
	i := k%r.w&31 | k/r.w&31<<5
	if tag == TreeDensity {
		i |= 1 << 10
	}
	q := c.bandBuf[i]
	if q == nil {
		q = new(bandBuffer)
		c.bandBuf[i] = q
	}
	if q.b != b || q.k != k {
		q.b = nil
		v := c.scratch[:b.n*b.n]
		if err := b.decode(k, v); err != nil {
			return bandCells{}, err
		}
		if len(q.v) != len(v) {
			q.v = make([]uint8, len(v))
		}
		for i, x := range v {
			if uint32(x) > 255 {
				return bandCells{}, corrupt("band %s has the value %d", tag, x)
			}
			q.v[i] = uint8(x)
		}
		q.b, q.k = b, k
	}
	return bandCells{-1, b.n, q.v}, nil
}

// bandBuffer is a band block that a cursor decoded.
type bandBuffer struct {
	b *band
	k int
	v []uint8 // n x n
}

// ReadBand returns a function that decodes the blocks of a band from a tile in memory, and the number of values on the side of
// a block. The function writes to a slice that has space for n x n values.
func ReadBand(tile []byte, tag string) (decode func(k int, dst []int32) error, n int, err error) {
	r, err := parseTile(tile, false)
	if err != nil {
		return nil, 0, err
	}
	b, err := r.band(tag)
	if err != nil {
		return nil, 0, err
	}
	return b.decode, b.n, nil
}

// ReplaceBands returns a copy of a tile with new bands. A new band replaces the band with the same tag. All other sections stay
// as they are, so this is much faster than a new encoding.
func ReplaceBands(tile []byte, bands ...Section) ([]byte, error) {
	r, err := parseTile(tile, true)
	if err != nil {
		return nil, err
	}
	var o []Section
	for _, s := range r.crcs {
		if !slices.ContainsFunc(bands, func(b Section) bool { return b.Tag == s.Tag }) {
			o = append(o, s.Section)
		}
	}
	return buildContainer(header{r.w, r.h, int(r.om), int(r.e0), int(r.n0), r.cellMM}, append(o, bands...)), nil
}

// DensityFromObstacles is the value of TreeDensity in blocks with 2 m obstacle cells. There, the obstacles give the density with
// a typical error of 0.12, so the band does not store it a second time.
const DensityFromObstacles = 8

const densityLevels = 7

// coverOf changes the number of 2 m cells with an obstacle, of 16, to the part of the area that crowns cover. The numbers are
// not in proportion, because an obstacle cell keeps the highest of its four 1 m cells. Measured on the tile 32/30.
var coverOf = [17]float64{0, 0, .014, .049, .079, .109, .15, .186, .237, .264, .31, .363, .423, .46, .529, .621, .86}

// TreeHeight is the lowest object in cm that TreeDensity counts.
const TreeHeight = 200

// Density returns the part of the 8 x 8 m square at p that objects of 2 m or more cover, from 0 to 1. LandCover tells if the
// objects are trees or buildings.
func (c *Cursor) Density(p Point) (float64, error) {
	r, k, x, y, err := c.locate(p)
	if err != nil {
		return 0, err
	}
	q, err := c.bandBlock(r, k, TreeDensity)
	if err != nil {
		return 0, err
	}
	v := q.at(x, y)
	if v != DensityFromObstacles {
		return float64(v) / densityLevels, nil
	}
	b, err := c.load(r, k)
	if err != nil {
		return 0, err
	}
	if of, cell := (cacheKey{r, int32(k)}), y>>3<<16|x>>3; of != c.denseOf || cell != c.denseCell {
		c.dense, c.denseOf, c.denseCell = b.density(x, y), of, cell
	}
	return c.dense, nil
}

// density calculates the tree density at a cell from the obstacles, see DensityFromObstacles.
func (b *Block) density(x, y int) float64 {
	if b.mode == 0 {
		return coverOf[0]
	}
	n, side := 0, BlockSize>>b.oshift
	for j := y &^ 7; j < y&^7+8; j += 2 {
		row := b.obj[(j>>b.oshift)*side:][:side]
		for i := x &^ 7; i < x&^7+8; i += 2 {
			if row[i>>b.oshift]*b.oq >= TreeHeight {
				n++
			}
		}
	}
	return coverOf[n]
}

// ObstacleCells returns the side of the obstacle cells in m for each block of a tile, in raster order. 0 = no obstacles.
func ObstacleCells(tile []byte) ([]uint8, error) {
	r, err := parseTile(tile, false)
	if err != nil {
		return nil, err
	}
	o := make([]uint8, r.w*r.h)
	for k := range o {
		p := r.ord.pos[k]
		if r.blkO[p] == r.blkO[p+1] {
			return nil, corrupt("block %d is empty", k)
		}
		if m := r.blkD[r.blkO[p]] >> 4 & 3; m > 0 {
			o[k] = 1 << objShift[m]
		}
	}
	return o, nil
}
