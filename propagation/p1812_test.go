package propagation

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

// The reference values come from Py1812 (I. Stevanovic, OFCOM).
func TestP1812(t *testing.T) {
	b, err := os.ReadFile("testdata/p1812.json")
	if err != nil {
		t.Fatal(err)
	}
	var l []struct {
		D, H, R                    []float64
		Zone                       []int
		F, P, PL, HTG, HRG, DN, N0 float64
		Sigma, DCT, DCR, Lat, L    float64
		Pol                        int
	}
	if err := json.Unmarshal(b, &l); err != nil || len(l) == 0 {
		t.Fatal(err)
	}
	for i, c := range l {
		p := AreaPath{D: c.D, Terrain: c.H, Clutter: c.R, TX: c.HTG, RX: c.HRG, GHz: c.F, Pol: Polarization(c.Pol - 1), Lat: c.Lat, DN50: -c.DN, N050: c.N0, CoastTX: c.DCT, CoastRX: c.DCR}
		for _, z := range c.Zone {
			p.Zones = append(p.Zones, map[int]Zone{1: Sea, 3: Coastal, 4: Inland}[z])
		}
		got, err := P1812(p, c.P, c.PL, c.Sigma)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(got-c.L) > .02 {
			t.Errorf("case %d (%g GHz, %g km, %g %%): got %.3f, want %.3f", i, c.F, c.D[len(c.D)-1], c.P, got, c.L)
		}
	}
}

func TestP1812Limits(t *testing.T) {
	p := AreaPath{D: []float64{0, 1, 2, 3, 4}, Terrain: make([]float64, 5), TX: 20, RX: 10, GHz: 1, Lat: 52, DN50: -39, N050: 325}
	if _, err := P1812(p, 50, 50, 0); err != nil {
		t.Fatal(err)
	}
	last := 0.
	for _, q := range []float64{1, 10, 50} { // less time means a stronger signal
		l, _ := P1812(p, q, 50, 0)
		if l < last {
			t.Error("the loss must increase with the time percentage")
		}
		last = l
	}
	for _, f := range []func(*AreaPath){func(p *AreaPath) { p.GHz = 7 }, func(p *AreaPath) { p.D = p.D[:4] }, func(p *AreaPath) { p.D = make([]float64, 5) }} {
		q := p
		if f(&q); func() error { _, err := P1812(q, 50, 50, 0); return err }() == nil {
			t.Error("no error for bad input")
		}
	}
}

func TestWoodland(t *testing.T) {
	// table 1 of P.833-10: MHz, dB/m, dB
	for _, c := range [][3]float64{{105.9, .04, 9.4}, {466.475, .12, 18}, {949, .17, 26.5}, {1852.2, .30, 29}, {2117.5, .34, 34.1}} {
		h, v, m := WoodlandSpecific(c[0]/1000, Horizontal), WoodlandSpecific(c[0]/1000, Vertical), WoodlandLimit(c[0]/1000)
		if c[1] < h*.7 || c[1] > v*1.3 || math.Abs(m-c[2]) > 3.5 {
			t.Errorf("%g MHz: %.3f to %.3f dB/m, limit %.1f dB; measured %g and %g", c[0], h, v, m, c[1], c[2])
		}
	}
	if a, b := Woodland(5.8, 1e4, Vertical, true), WoodlandLimit(5.8); math.Abs(a-b) > 1e-6 {
		t.Error("no limit for deep forest:", a, b)
	}
	if Woodland(5.8, 10, Vertical, false) != 10*WoodlandSpecific(5.8, Vertical) || Woodland(1, -5, Vertical, true) != 0 {
		t.Error("wrong loss for a short path")
	}
}
