// Package rans contains the entropy codec that all file formats of this module use.
//
// A stream has a 32-bit state, 16-bit words that go forward, and raw bits that go backward from the end. Frequencies have
// 12 bits. Each symbol uses one of 32 contexts, and each context has its own frequency table.
package rans

import (
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
)

const (
	probBits = 12
	slots    = 1 << probBits
	low      = 1 << 16 // the state never goes below this value between symbols

	// Symbols is the size of the alphabet.
	Symbols = 48
	// Contexts is the number of tables in a set.
	Contexts = 32
	// MaxValue is the largest magnitude that a token can have.
	MaxValue = 1<<19 - 1
)

// ErrTable shows that a frequency table is not correct.
var ErrTable = errors.New("rans: bad frequency table")

// Abs returns the absolute value of x.
func Abs(x int32) int32 {
	if x < 0 {
		return -x
	}
	return x
}

// Zigzag maps a signed value to an unsigned value. Small magnitudes give small results.
func Zigzag(v int32) uint32 { return uint32(v<<1) ^ uint32(v>>31) }

// Unzigzag is the inverse of Zigzag.
func Unzigzag(u uint32) int32 { return int32(u>>1) ^ -int32(u&1) }

// split changes a value into a symbol and nb raw bits.
func split(u uint32) (sym uint8, nb uint, raw uint32) {
	if u < 16 {
		return uint8(u), 0, 0
	}
	e := uint(bits.Len32(u)) - 1
	return uint8(16 + (e-4)*2 + uint(u>>(e-1)&1)), e - 1, u & (1<<(e-1) - 1)
}

// Token is one value and its context. The magnitude of the value must not be more than [MaxValue]. Contexts from 32 to 63 use the second table set of [Append].
type Token struct {
	Value int32
	Ctx   uint8
}

// Histogram counts symbols for each context.
type Histogram [Contexts][Symbols]uint64

// Add counts the tokens with contexts from first to first+31.
func (h *Histogram) Add(t []Token, first uint8) {
	for _, v := range t {
		if c := v.Ctx - first; v.Ctx >= first && c < Contexts {
			s, _, _ := split(Zigzag(v.Value))
			h[c][s]++
		}
	}
}

// Merge adds the counts of o.
func (h *Histogram) Merge(o *Histogram) {
	for c := range h {
		for s, n := range o[c] {
			h[c][s] += n
		}
	}
}

// EncodeTables holds the frequencies that the encoder uses.
type EncodeTables struct{ freq, start [Contexts][Symbols]uint16 }

// Tables scales the counts to frequencies. The encoder can write only symbols that were counted.
func (h *Histogram) Tables() *EncodeTables {
	t := &EncodeTables{}
	for c := range h {
		n, f := h[c], &t.freq[c]
		var total uint64
		for _, x := range n {
			total += x
		}
		if total == 0 {
			n[0], total = 1, 1
		}
		sum, top := 0, 0
		for i, x := range n {
			if x == 0 {
				continue
			}
			v := max(1, int(x*slots/total))
			f[i] = uint16(v)
			sum += v
			if v > int(f[top]) || f[top] == 0 {
				top = i
			}
		}
		f[top] = uint16(int(f[top]) + slots - sum)
		if f[top] == slots { // the decoder table has no space for a frequency of 4096
			f[top]--
			f[(top+1)%Symbols] = 1
		}
		s := uint16(0)
		for i, v := range f {
			t.start[c][i] = s
			s += v
		}
	}
	return t
}

// AppendTo appends the tables in file format. [ReadTables] reads them.
func (t *EncodeTables) AppendTo(dst []byte) []byte {
	for c := range t.freq {
		n := 0
		for i, f := range t.freq[c] {
			if f > 0 {
				n = i + 1
			}
		}
		dst = append(dst, byte(n))
		for _, f := range t.freq[c][:n] {
			dst = binary.AppendUvarint(dst, uint64(f))
		}
	}
	return dst
}

// Append appends one stream. Contexts below 32 use a, the other contexts use b. No tokens give no bytes.
func Append(dst []byte, toks []Token, a, b *EncodeTables) []byte {
	if len(toks) == 0 {
		return dst
	}
	var raw []byte
	var acc uint64
	var na uint
	for _, v := range toks {
		_, nb, ex := split(Zigzag(v.Value))
		acc |= uint64(ex) << na
		for na += nb; na >= 8; na -= 8 {
			raw = append(raw, byte(acc))
			acc >>= 8
		}
	}
	if na > 0 {
		raw = append(raw, byte(acc))
	}
	state := uint32(low)
	var words []uint16
	for i := len(toks) - 1; i >= 0; i-- {
		s, _, _ := split(Zigzag(toks[i].Value))
		t, c := a, toks[i].Ctx
		if c >= Contexts {
			t, c = b, c-Contexts
		}
		f := uint32(t.freq[c][s])
		if uint64(state) >= uint64(f)<<(32-probBits) {
			words = append(words, uint16(state))
			state >>= 16
		}
		state = (state/f)<<probBits + state%f + uint32(t.start[c][s])
	}
	dst = binary.LittleEndian.AppendUint32(dst, state)
	for i := len(words) - 1; i >= 0; i-- {
		dst = binary.LittleEndian.AppendUint16(dst, words[i])
	}
	for i := len(raw) - 1; i >= 0; i-- {
		dst = append(dst, raw[i])
	}
	return dst
}

// DecodeTables has one entry for each state slot: frequency<<20 | (slot-start)<<8 | symbol.
type DecodeTables [Contexts][]uint32

// ReadTables reads one table set and returns the bytes that follow it.
func ReadTables(b []byte) (*DecodeTables, []byte, error) {
	t := &DecodeTables{}
	for c := range t {
		if len(b) == 0 || int(b[0]) > Symbols {
			return nil, nil, ErrTable
		}
		n := int(b[0])
		if b = b[1:]; n == 0 {
			continue
		}
		d := make([]uint32, 0, slots)
		for s := range n {
			f, m := binary.Uvarint(b)
			if m <= 0 || f > uint64(slots-len(d)) {
				return nil, nil, ErrTable
			}
			b = b[m:]
			for q := range uint32(f) {
				d = append(d, uint32(f)<<20|q<<8|uint32(s))
			}
		}
		if len(d) != slots {
			return nil, nil, ErrTable
		}
		t[c] = d
	}
	return t, b, nil
}

// Reader decodes one stream. Damaged input can cause a run-time panic. The caller must recover from it.
type Reader struct {
	d      []byte
	state  uint32
	ip, rp int
	acc    uint64
	na     uint
	t      *DecodeTables

	// Record, when set, gets each decoded token. First is added to the context of the tokens.
	Record *[]Token
	First  uint8
}

// Reset starts a new stream.
func (r *Reader) Reset(d []byte, t *DecodeTables) {
	*r = Reader{d: d, t: t, Record: r.Record, First: r.First}
	if len(d) >= 4 {
		r.state, r.ip, r.rp = binary.LittleEndian.Uint32(d), 4, len(d)-1
	}
}

// Use changes the table set in the middle of a stream.
func (r *Reader) Use(t *DecodeTables, first uint8) { r.t, r.First = t, first }

// Complete reports whether the decoder used the stream exactly. A correct stream always ends in the start state of the encoder
// with no bytes left. Thus this finds nearly all damage, without a checksum for each stream.
func (r *Reader) Complete() bool {
	return len(r.d) == 0 || r.state == low && r.ip == r.rp+1
}

func (r *Reader) long(sym uint32) uint32 {
	z := uint(sym-16)/2 + 4
	nb := z - 1
	for r.na < nb {
		r.acc |= uint64(r.d[r.rp]) << r.na
		r.rp--
		r.na += 8
	}
	ex := uint32(r.acc) & (1<<nb - 1)
	r.acc >>= nb
	r.na -= nb
	return 1<<z | (sym&1)<<(z-1) | ex
}

// Next returns the next value. The context c must be the context that the encoder used.
func (r *Reader) Next(c int) int32 {
	e := r.t[c&(Contexts-1)][r.state&(slots-1)]
	r.state = (e>>20)*(r.state>>probBits) + (e>>8)&(slots-1)
	if r.state < low {
		r.state = r.state<<16 | uint32(r.d[r.ip]) | uint32(r.d[r.ip+1])<<8
		r.ip += 2
	}
	u := e & 255
	if u >= 16 {
		u = r.long(u)
	}
	v := Unzigzag(u)
	if r.Record != nil {
		*r.Record = append(*r.Record, Token{v, uint8(c) + r.First})
	}
	return v
}

// Cost returns the approximate size in bits if table k encodes the given counts, without the raw bits, and false if the table
// does not have all symbols.
func (t *EncodeTables) Cost(k int, n *[Symbols]uint64) (bits float64, ok bool) {
	for s, x := range n {
		if x == 0 {
			continue
		}
		f := t.freq[k][s]
		if f == 0 {
			return 0, false
		}
		bits += float64(x) * (probBits - math.Log2(float64(f)))
	}
	return bits, true
}

// Copy sets the table of a context to table k of another set.
func (t *EncodeTables) Copy(ctx int, from *EncodeTables, k int) {
	t.freq[ctx], t.start[ctx] = from.freq[k], from.start[k]
}

// ParseEncodeTables reads the tables that AppendTo wrote.
func ParseEncodeTables(b []byte) (*EncodeTables, []byte, error) {
	d, rest, err := ReadTables(b)
	if err != nil {
		return nil, nil, err
	}
	t := &EncodeTables{}
	for c := range d {
		for i, e := range d[c] {
			if e>>8&(slots-1) == 0 {
				t.freq[c][e&255], t.start[c][e&255] = uint16(e>>20), uint16(i)
			}
		}
	}
	return t, rest, nil
}
