package view

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"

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
	enc [2]*rans.EncodeTables
	dec [2]*rans.DecodeTables
}

func parseModels(b []byte) (*modelSet, error) {
	m, rest := &modelSet{}, b
	var err error
	for i := range m.enc {
		if m.enc[i], _, err = rans.ParseEncodeTables(rest); err != nil {
			return nil, err
		}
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
			if v, ok := models.enc[k/rans.Contexts].Cost(k%rans.Contexts, &h[c]); ok && (low < 0 || v < low) {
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

func activity(a int32) int {
	switch {
	case a < 3:
		return int(a)
	case a < 5:
		return 3
	case a < 9:
		return 4
	}
	return 5
}

// group is 4, 3, 2 and 1 for the steps 1, 2, 4 and 8, and 0 for larger steps.
func group(st int) int { return max(0, 5-bits.Len(uint(st))) }

// smooth goes through a raster of n x n heights from coarse to fine. The function next gets the prediction, the position and the
// context, and it returns the height and the residual. The decoder and the encoder thus use the same predictions. The cells at
// offset origin modulo 64 are the first grid, so the grids of all tiles and of the store agree.
func smooth(n, origin int, v, res []int32, next func(i int, p int32, ctx int) (h, k int32)) {
	first := origin % firstStep
	last := int32(0)
	for y := first; y < n; y += firstStep {
		if y > first {
			last = v[(y-firstStep)*n+first]
		}
		for x := first; x < n; x += firstStep {
			i := y*n + x
			v[i], _ = next(i, last, firstCtx)
			last = v[i]
		}
	}
	for st := firstStep / 2; st >= 1; st /= 2 {
		a, b := origin%(2*st), (origin+st)%(2*st) // the first known position and the first new position
		g := group(st) * 6
		for y := a; y < n; y += 2 * st {
			for x := b; x < n; x += 2 * st {
				p, c := between(v, res, y*n+x, x, st, n, 1)
				v[y*n+x], res[y*n+x] = next(y*n+x, p, g+activity(c))
			}
		}
		for y := b; y < n; y += 2 * st {
			for x := a; x < n; x += 2 * st {
				p, c := between(v, res, y*n+x, y, st, n, n)
				v[y*n+x], res[y*n+x] = next(y*n+x, p, g+activity(c))
			}
			for x := b; x < n; x += 2 * st {
				p, c := between(v, res, y*n+x, y, st, n, n)
				q, d := between(v, res, y*n+x, x, st, n, 1)
				v[y*n+x], res[y*n+x] = next(y*n+x, (p+q)>>1, g+activity(max(c, d)))
			}
		}
	}
}

// between predicts a cell from the cells at the distance st along one axis. The position on the axis is c.
func between(v, res []int32, i, c, st, n, stride int) (p, act int32) {
	d := st * stride
	switch {
	case c < st:
		return v[i+d], 2 * rans.Abs(res[i+d])
	case c+st >= n:
		return v[i-d], 2 * rans.Abs(res[i-d])
	}
	p, act = v[i-d]+v[i+d], rans.Abs(res[i-d])+rans.Abs(res[i+d])
	if c >= 3*st && c+3*st < n {
		return (9*p - v[i-3*d] - v[i+3*d] + 8) >> 4, act
	}
	return p >> 1, act
}

// appendSmooth encodes heights. No height changes by more than limit.
func appendSmooth(dst []byte, v []int32, n, origin int, limit int32) []byte {
	q := 2*limit + 1
	t := make([]rans.Token, 0, n*n)
	rec, res := make([]int32, n*n), make([]int32, n*n)
	smooth(n, origin, rec, res, func(i int, p int32, ctx int) (int32, int32) {
		d := v[i] - p
		k := (rans.Abs(d) + limit) / q
		if d < 0 {
			k = -k
		}
		t = append(t, rans.Token{Value: k, Ctx: uint8(ctx)})
		return p + k*q, k
	})
	return appendTokens(binary.AppendUvarint(dst, uint64(limit)), t)
}

func decodeSmooth(d []byte, n, origin int) (v []int32, err error) {
	defer guard(&err)
	limit, k := binary.Uvarint(d)
	q := 2*int32(limit) + 1
	r, err := openTokens(d[k:])
	if err != nil {
		return nil, err
	}
	v = make([]int32, n*n)
	smooth(n, origin, v, make([]int32, n*n), func(_ int, p int32, ctx int) (int32, int32) {
		k := r.Next(ctx)
		return p + k*q, k
	})
	return v, complete(&r)
}

// appendClasses encodes values without an order.
func appendClasses(dst []byte, v []int32, n int) []byte {
	t := make([]rans.Token, 0, n*n)
	for i := range v {
		p, q, c := predict.Class(v, n, i%n, i/n)
		u := uint32(v[i]) + 2
		if v[i] == p {
			u = 0
		} else if v[i] == q {
			u = 1
		}
		t = append(t, rans.Token{Value: rans.Unzigzag(u), Ctx: uint8(c)})
	}
	return appendTokens(dst, t)
}

func decodeClasses(d []byte, n int) (v []int32, err error) {
	defer guard(&err)
	r, err := openTokens(d)
	if err != nil {
		return nil, err
	}
	v = make([]int32, n*n)
	for i := range v {
		p, q, c := predict.Class(v, n, i%n, i/n)
		switch u := rans.Zigzag(r.Next(c)); u {
		case 0:
			v[i] = p
		case 1:
			v[i] = q
		default:
			v[i] = int32(u - 2)
		}
	}
	return v, complete(&r)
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
