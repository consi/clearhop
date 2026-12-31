package view

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"sync"

	"github.com/consi/clearhop/ridgeline/internal/predict"
	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// models.bin has 64 fixed probability tables in the format of the rans package. A stream selects one table for each context, so
// it does not need its own tables. The browser uses the same file. TestModels makes it.
//
//go:embed models.bin
var modelFile []byte

const modelCount = 2 * rans.Contexts

type modelSet struct {
	enc  [2]*rans.EncodeTables
	bits [2]*rans.Bits
	dec  [2]*rans.DecodeTables
}

func parseModels(b []byte) (*modelSet, error) {
	m, rest := &modelSet{}, b
	var err error
	for i := range m.enc {
		if m.enc[i], _, err = rans.ParseEncodeTables(rest); err != nil {
			return nil, err
		}
		m.bits[i] = m.enc[i].Bits()
		if m.dec[i], rest, err = rans.ReadTables(rest); err != nil {
			return nil, err
		}
	}
	return m, nil
}

var models = func() *modelSet {
	m, err := parseModels(modelFile)
	if err != nil {
		panic(err)
	}
	return m
}()

// ErrCorrupt tells that a stream is damaged.
var ErrCorrupt = errors.New("view: corrupt tile")

// appendTokens writes the contexts in use, their models and one rANS stream.
func appendTokens(dst []byte, t []rans.Token) []byte {
	var h rans.Histogram
	h.Add(t, 0)
	var use uint32
	var table rans.EncodeTables
	var pick []byte
	for c := range h {
		n := uint64(0)
		for _, x := range h[c] {
			n += x
		}
		if n == 0 {
			continue
		}
		best, low := 0, -1.
		for k := range modelCount {
			if v, ok := models.bits[k/rans.Contexts].Cost(k%rans.Contexts, &h[c]); ok && (low < 0 || v < low) {
				best, low = k, v
			}
		}
		use |= 1 << c
		pick = append(pick, byte(best))
		table.Copy(c, models.enc[best/rans.Contexts], best%rans.Contexts)
	}
	dst = append(binary.LittleEndian.AppendUint32(dst, use), pick...)
	return rans.Append(dst, t, &table, nil)
}

func openTokens(d []byte) (r rans.Reader, err error) {
	if len(d) < 4 {
		return r, ErrCorrupt
	}
	use := binary.LittleEndian.Uint32(d)
	d = d[4:]
	if len(d) < bits.OnesCount32(use) {
		return r, ErrCorrupt
	}
	var t rans.DecodeTables
	for c := range t {
		if use>>c&1 == 1 {
			k := int(d[0])
			if d = d[1:]; k >= modelCount {
				return r, ErrCorrupt
			}
			t[c] = models.dec[k/rans.Contexts][k%rans.Contexts]
		}
	}
	r.Reset(d, &t)
	return r, nil
}

// residual contexts: 5 groups of steps with 6 activity classes each, and one context for the first grid.
const (
	firstStep = 64
	firstCtx  = 31
)

// classes has the activity class for the sum of two residuals.
var classes = [10]uint8{0, 1, 2, 3, 3, 4, 4, 4, 4, 5}

func activity(a int32) uint8 { return classes[min(a, int32(len(classes)-1))] }

// group is 4, 3, 2 and 1 for the steps 1, 2, 4 and 8, and 0 for larger steps.
func group(st int) int { return max(0, 5-bits.Len(uint(st))) }

// work is the memory for one plane. The planes come one after the other, so the garbage collector has less to do.
type work struct {
	rec, res []int32
	tokens   []rans.Token
	p, q     []int32 // predictions of one row
	c, d     []int32 // sums of the residuals next to the cells of a row
	ctx      []uint8
}

var works = sync.Pool{New: func() any { return new(work) }}

// newWork returns memory for n x n values. Its contents are not defined.
func newWork(n int) *work {
	w := works.Get().(*work)
	if len(w.res) < n*n {
		w.rec, w.res, w.tokens = make([]int32, n*n), make([]int32, n*n), make([]rans.Token, 0, n*n)
	}
	if m := n/2 + 1; len(w.p) < m {
		w.p, w.q, w.c, w.d, w.ctx = make([]int32, m), make([]int32, m), make([]int32, m), make([]int32, m), make([]uint8, m)
	}
	w.tokens = w.tokens[:0]
	return w
}

// smooth goes through a raster of n x n heights from coarse to fine. The function next gets the predictions and the contexts of
// one row. It writes the heights to v and the residuals to w.res, from the position i with the distance st. The cells of a row do
// not need each other, so the predictions of the complete row can come first. The decoder and the encoder thus use the same
// predictions. The cells at offset origin modulo 64 are the first grid, so the grids of all tiles and of the store agree.
func smooth(n, origin int, v []int32, w *work, next func(i, st int, p []int32, ctx []uint8)) {
	first := origin % firstStep
	w.p[0], w.ctx[0] = 0, firstCtx
	for y := first; y < n; y += firstStep {
		if y > first {
			w.p[0] = v[(y-firstStep)*n+first]
		}
		for x := first; x < n; x += firstStep {
			i := y*n + x
			next(i, 1, w.p[:1], w.ctx[:1])
			w.res[i], w.p[0] = 0, v[i]
		}
	}
	for st := firstStep / 2; st >= 1; st /= 2 {
		a, b := origin%(2*st), (origin+st)%(2*st) // the first known position and the first new position
		g := uint8(group(st) * 6)
		row := func(y, x int, p, c []int32) {
			ctx := w.ctx[:len(p)]
			for i, r := range c[:len(p)] {
				ctx[i] = g + activity(r)
			}
			next(y*n+x, 2*st, p, ctx)
		}
		count := func(x int) int { return max(0, (n-x+2*st-1)/(2*st)) }
		for y := a; y < n; y += 2 * st {
			p, c := w.p[:count(b)], w.c[:count(b)]
			along(v[y*n:y*n+n], w.res[y*n:y*n+n], b, st, p, c)
			row(y, b, p, c)
		}
		for y := b; y < n; y += 2 * st {
			p, c := w.p[:count(a)], w.c[:count(a)]
			across(v, w.res, n, y, a, st, p, c)
			row(y, a, p, c)
			p, c = w.p[:count(b)], w.c[:count(b)]
			q, d := w.q[:len(p)], w.d[:len(p)]
			across(v, w.res, n, y, b, st, p, c)
			along(v[y*n:y*n+n], w.res[y*n:y*n+n], b, st, q, d)
			for i := range p {
				p[i], c[i] = (p[i]+q[i])>>1, max(c[i], d[i])
			}
			row(y, b, p, c)
		}
	}
}

// along predicts the cells x, x+2*st, ... of a row from the cells at the distance st in the same row.
func along(v, res []int32, x, st int, p, act []int32) {
	n := len(v)
	act = act[:len(p)]
	for i := range p {
		switch {
		case x < st:
			p[i], act[i] = v[x+st], 2*rans.Abs(res[x+st])
		case x+st >= n:
			p[i], act[i] = v[x-st], 2*rans.Abs(res[x-st])
		default:
			s := v[x-st] + v[x+st]
			act[i] = rans.Abs(res[x-st]) + rans.Abs(res[x+st])
			if x >= 3*st && x+3*st < n {
				p[i] = (9*s - v[x-3*st] - v[x+3*st] + 8) >> 4
			} else {
				p[i] = s >> 1
			}
		}
		x += 2 * st
	}
}

// across predicts the cells x, x+2*st, ... of row y from the rows at the distance st.
func across(v, res []int32, n, y, x, st int, p, act []int32) {
	row := func(l []int32, y int) []int32 { return l[y*n+x : y*n+n] }
	act = act[:len(p)]
	if y < st || y+st >= n {
		if y < st {
			y += st
		} else {
			y -= st
		}
		u, r := row(v, y), row(res, y)
		for i := range p {
			p[i], act[i] = u[i*2*st], 2*rans.Abs(r[i*2*st])
		}
		return
	}
	a, b := row(v, y-st), row(v, y+st)
	ra, rb := row(res, y-st), row(res, y+st)
	cubic := y >= 3*st && y+3*st < n
	c, d := a, b
	if cubic {
		c, d = row(v, y-3*st), row(v, y+3*st)
	}
	b, c, d, ra, rb = b[:len(a)], c[:len(a)], d[:len(a)], ra[:len(a)], rb[:len(a)]
	for i := range p {
		j := i * 2 * st
		s := a[j] + b[j]
		if cubic {
			s = (9*s - c[j] - d[j] + 8) >> 4
		} else {
			s >>= 1
		}
		p[i], act[i] = s, rans.Abs(ra[j])+rans.Abs(rb[j])
	}
}

// appendSmooth encodes heights. No height changes by more than limit.
func appendSmooth(dst []byte, v []int32, n, origin int, limit int32) []byte {
	q := 2*limit + 1
	w := newWork(n)
	defer works.Put(w)
	smooth(n, origin, w.rec, w, func(i, st int, p []int32, ctx []uint8) {
		ctx = ctx[:len(p)]
		for j, p := range p {
			d := v[i] - p
			k := (rans.Abs(d) + limit) / q
			if d < 0 {
				k = -k
			}
			w.tokens = append(w.tokens, rans.Token{Value: k, Ctx: ctx[j]})
			w.rec[i], w.res[i] = p+k*q, k
			i += st
		}
	})
	return appendTokens(binary.AppendUvarint(dst, uint64(limit)), w.tokens)
}

func decodeSmooth(d []byte, n, origin int) ([]int32, error) {
	v := make([]int32, n*n)
	if err := readSmooth(d, v, n, origin); err != nil {
		return nil, err
	}
	return v, nil
}

// readSmooth is decodeSmooth with memory for the heights. It writes all n x n values.
func readSmooth(d []byte, v []int32, n, origin int) (err error) {
	defer guard(&err)
	limit, k := binary.Uvarint(d)
	q := 2*int32(limit) + 1
	r, err := openTokens(d[k:])
	if err != nil {
		return err
	}
	w := newWork(n)
	defer works.Put(w)
	smooth(n, origin, v, w, func(i, st int, p []int32, ctx []uint8) {
		row := w.d[:len(p)] // smooth does not need it any more at this time
		r.Row(0, ctx, 1, row)
		for j, p := range p {
			v[i], w.res[i] = p+row[j]*q, row[j]
			i += st
		}
	})
	return complete(&r)
}

// class is predict.Class with a short way for the most frequent case: all neighbours are equal.
func class(v []int32, n, i int) (p, q int32, c int) {
	if x := i % n; i > n && x > 0 && x < n-1 {
		if u := v[i-n-1 : i-n+2]; v[i-1] == u[0] && u[0] == u[1] && u[1] == u[2] {
			return u[0], u[0], 4
		}
	}
	return predict.Class(v, n, i%n, i/n)
}

// appendClasses encodes values without an order.
func appendClasses(dst []byte, v []int32, n int) []byte {
	w := newWork(n)
	defer works.Put(w)
	t := w.tokens[:n*n]
	for i := range v {
		p, q, c := class(v, n, i)
		u := uint32(v[i]) + 2
		if v[i] == p {
			u = 0
		} else if v[i] == q {
			u = 1
		}
		t[i] = rans.Token{Value: rans.Unzigzag(u), Ctx: uint8(c)}
	}
	return appendTokens(dst, t)
}

func decodeClasses(d []byte, n int) ([]int32, error) {
	v := make([]int32, n*n)
	if err := readClasses(d, v, n); err != nil {
		return nil, err
	}
	return v, nil
}

// readClasses is decodeClasses with memory for the values. It writes all n x n values.
func readClasses(d []byte, v []int32, n int) (err error) {
	defer guard(&err)
	r, err := openTokens(d)
	if err != nil {
		return err
	}
	for i := 0; i < len(v); i++ {
		x := i % n
		if i > n && x > 0 {
			// In an area with one class, the first candidate and the context are the same for all cells of a row.
			w, north, m := v[i-1], v[i-n:i-x], 0
			if v[i-n-1] == w {
				for m < len(north) && north[m] == w {
					m++
				}
			}
			if m < len(north) {
				m-- // this cell has another class to the north-east
			}
			if m > 0 {
				k := r.Zeros(4, m)
				for j := range k {
					v[i+j] = w
				}
				if i += k; k == m {
					i--
					continue
				}
				x += k
			}
		}
		p, q, c := predict.Class(v, n, x, i/n)
		switch u := rans.Zigzag(r.Next(c)); u {
		case 0:
			v[i] = p
		case 1:
			v[i] = q
		default:
			v[i] = int32(u - 2)
		}
	}
	return complete(&r)
}

func complete(r *rans.Reader) error {
	if !r.Complete() {
		return ErrCorrupt
	}
	return nil
}
func guard(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%w: %v", ErrCorrupt, r)
	}
}
