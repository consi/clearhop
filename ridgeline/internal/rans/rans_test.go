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
			if len(c) != 0 && len(c) != slots {
				t.Fatalf("table has %d slots", len(c))
			}
		}
	})
}
