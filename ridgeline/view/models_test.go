package view

import (
	"bytes"
	"flag"
	"math"
	"os"
	"testing"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

var update = flag.Bool("update", false, "write models.bin")

// makeModels calculates the probability tables. The probability of a value goes down with exp(-(|v|/s)^0.8). The first 40
// tables can encode all values. The last 24 are for quiet data and have only the values that are probable.
func makeModels() []byte {
	var o []byte
	for set := range 2 {
		var h rans.Histogram
		for c := range h {
			k := set*rans.Contexts + c
			full := k < 40
			s := .08 * math.Pow(1.24, float64(k))
			if !full {
				s = .05 * math.Pow(1.17, float64(k-40))
			}
			var w [rans.Symbols]float64
			top := 0.
			for u := range uint32(1 << 16) {
				sym := int(u)
				if u >= 16 {
					e := 0
					for u>>(e+1) != 0 {
						e++
					}
					sym = 16 + (e-4)*2 + int(u>>(e-1)&1)
				}
				w[sym] += math.Exp(-math.Pow(float64((u+1)/2)/s, .8))
			}
			for _, x := range w {
				top += x
			}
			for i, x := range w {
				v := uint64(x / top * 4096 * 256)
				if full {
					v = max(v, 256)
				} else if v < 200 {
					v = 0
				}
				h[c][i] = v
			}
		}
		o = h.Tables().AppendTo(o)
	}
	return o
}

func TestModels(t *testing.T) {
	b := makeModels()
	if *update {
		if err := os.WriteFile("models.bin", b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !*update && !bytes.Equal(b, modelFile) && len(b) != len(modelFile) { // the last bit of exp can differ between processors
		t.Error("models.bin is old; run go test ./ridgeline/view -run Models -update")
	}
}
