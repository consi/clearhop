package rans

import (
	"bytes"
	"math"
	"math/rand/v2"
	"testing"
)

func roundTrip(t testing.TB, toks []Token) {
	var a, b Histogram
	a.Add(toks, 0)
	b.Add(toks, Contexts)
	ta, tb := a.Tables(), b.Tables()
	d := Append(nil, toks, ta, tb)
	da, rest, err := ReadTables(tb.AppendTo(ta.AppendTo(nil)))
	if err != nil {
		t.Fatal(err)
	}
	db, rest, err := ReadTables(rest)
	if err != nil || len(rest) != 0 {
		t.Fatal(err, len(rest))
	}
	var r Reader
	var rec []Token
	r.Record = &rec
	r.Reset(d, da)
	for i, v := range toks {
		if v.Ctx < Contexts {
			r.Use(da, 0)
		} else {
			r.Use(db, Contexts)
		}
		if g := r.Next(int(v.Ctx % Contexts)); g != v.Value {
			t.Fatalf("token %d: got %d, want %d", i, g, v.Value)
		}
		if rec[i] != v {
			t.Fatalf("token %d: recorded %v, want %v", i, rec[i], v)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	roundTrip(t, nil)
	roundTrip(t, []Token{{0, 0}})
	roundTrip(t, []Token{{MaxValue, 3}, {-MaxValue, 40}, {0, 3}})
	var s []Token
	for i := range 5000 {
		s = append(s, Token{0, uint8(i % 64)})
	}
	roundTrip(t, s)
	r := rand.New(rand.NewPCG(1, 1))
	for i := range s {
		s[i] = Token{int32(r.NormFloat64() * math.Exp2(float64(r.IntN(15)))), uint8(r.IntN(64))}
	}
	roundTrip(t, s)
}

func TestZigzag(t *testing.T) {
	for _, v := range []int32{0, 1, -1, 2, math.MaxInt32, math.MinInt32} {
		if g := Unzigzag(Zigzag(v)); g != v {
			t.Errorf("got %d, want %d", g, v)
		}
	}
}

func FuzzRoundTrip(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	f.Add(bytes.Repeat([]byte{0}, 64))
	f.Fuzz(func(t *testing.T, b []byte) {
		var s []Token
		for ; len(b) >= 4; b = b[4:] {
			v := int32(b[0]) | int32(b[1])<<8 | int32(int8(b[2]))<<16
			v = min(max(v>>(b[3]&15), -MaxValue), MaxValue)
			s = append(s, Token{v, b[3] >> 2})
		}
		roundTrip(t, s)
	})
}

func FuzzReadTables(f *testing.F) {
	var h Histogram
	h.Add([]Token{{1, 0}, {5, 0}, {900, 1}}, 0)
	f.Add(h.Tables().AppendTo(nil))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, _, err := ReadTables(b)
		if err != nil {
			return
		}
		for _, c := range d {
			n := uint32(0)
			for i := 0; c.slot != nil && i < slots && c.slot[i]&255 == 0; i++ {
				n++
			}
			if n != c.zero && n != slots { // the file cannot have a frequency of 4096
				t.Fatalf("symbol 0 has %d slots, not %d", n, c.zero)
			}
		}
	})
}

// Row and Zeros must give the same values as Next.
func TestRow(t *testing.T) {
	r := rand.New(rand.NewPCG(2, 3))
	var toks []Token
	for i := range 20000 {
		v := int32(0)
		if c := i / 40 % 4; c > 0 && r.IntN(4) < c {
			v = int32(r.NormFloat64() * math.Exp2(float64(r.IntN(4*c))))
		}
		toks = append(toks, Token{v, uint8(i / 40 % 4)})
	}
	var h Histogram
	h.Add(toks, 0)
	et := h.Tables()
	dt, _, err := ReadTables(et.AppendTo(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, all := range [][]Token{toks, toks[:1], toks[80:90]} {
		var b Reader
		b.Reset(Append(nil, all, et, nil), dt)
		for i := 0; i < len(all); {
			n := min(1+r.IntN(30), len(all)-i)
			for n > 1 && all[i+n-1].Ctx != all[i].Ctx {
				n--
			}
			if r.IntN(2) == 0 {
				k := b.Zeros(int(all[i].Ctx), n)
				for j := range k {
					if all[i+j].Value != 0 {
						t.Fatalf("token %d is not 0", i+j)
					}
				}
				if i += k; k < n && all[i].Value == 0 {
					t.Fatalf("token %d is 0", i)
				}
				continue
			}
			ctx, v := make([]uint8, 2*n), make([]int32, n)
			for j := range n {
				ctx[2*j] = all[i+j].Ctx - 1
			}
			b.Row(1, ctx, 2, v)
			for j, g := range v {
				if g != all[i+j].Value {
					t.Fatalf("token %d: got %d, want %d", i+j, g, all[i+j].Value)
				}
			}
			i += n
		}
		if !b.Complete() {
			t.Fatal("the stream is not complete")
		}
	}
}
