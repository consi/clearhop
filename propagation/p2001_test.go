package propagation

import (
	"math"
	"testing"
)

// typical has values for the centre of Poland.
func typical(name string, _ float64) float64 {
	return map[string]float64{FieldDN50: -40, FieldDNSup: 60, FieldDNSub: 20, FieldDNDZ: -300, FieldRain6h: 30, FieldRainYear: 580, FieldRainConv: .2, FieldIsotherm: 2.4, FieldVapour: 7, FieldFoEs01: 9, FieldFoEs1: 6, FieldFoEs10: 4, FieldFoEs50: 2, FieldTropo: 6}[name]
}
func hilly(km, amplitude, ghz float64) WidePath {
	const n = 201
	p := WidePath{AreaPath: AreaPath{TX: 40, RX: 40, GHz: ghz, Lat: 52}, Field: typical}
	for i := range n {
		x := float64(i) / (n - 1)
		p.D, p.Terrain = append(p.D, km*x), append(p.Terrain, 120+amplitude*math.Sin(x*9))
	}
	return p
}

// No reference program is available for P.2001-6, so these tests examine limits and trends that the text gives.
func TestP2001(t *testing.T) {
	near2 := func(what string, got, want, tol float64) {
		t.Helper()
		if !(math.Abs(got-want) <= tol) {
			t.Errorf("%s: got %.2f, want %.2f", what, got, want)
		}
	}
	p := hilly(5, 0, 2)
	v, err := P2001(p, 50)
	if err != nil {
		t.Fatal(err)
	}
	near2("a short free path at the median", v.Total, FreeSpace(5, 2), 1)
	for _, c := range []struct{ km, amplitude, ghz float64 }{{5, 0, 2}, {30, 20, .4}, {80, 60, 6}, {150, 30, .1}, {300, 80, 2}, {600, 50, .05}, {40, 5, 38}} {
		p := hilly(c.km, c.amplitude, c.ghz)
		last := math.Inf(-1)
		for _, q := range []float64{0, .01, .1, 1, 5, 10, 30, 50, 70, 90, 99, 99.9, 99.999, 100} {
			v, err := P2001(p, q)
			if err != nil || math.IsNaN(v.Total) || math.IsInf(v.Total, 0) {
				t.Fatalf("%+v at %g %%: %+v, %v", c, q, v, err)
			}
			if v.Total < last-.05 {
				t.Errorf("%+v: the loss decreases from %.2f to %.2f at %g %%", c, last, v.Total, q)
			}
			last = v.Total
			if m := math.Min(math.Min(v.Surface, v.Duct), math.Min(v.Scatter, v.SporadicE)); v.Total > m+1e-9 || v.Total < m-6 {
				t.Errorf("%+v: total %.2f with the lowest mechanism %.2f", c, v.Total, m)
			}
		}
	}
	// P.1812 and P.2001 describe the same path; for the median they must agree approximately.
	for _, km := range []float64{20, 60, 150} {
		p := hilly(km, 40, .9)
		a, err := P1812(withAir(p.AreaPath), 50, 50, 0)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := P2001(p, 50)
		near2("P.1812 and P.2001", b.Total, a, 6)
	}
	// a rain fade at 38 GHz must be near the P.530 value for the same climate
	p = hilly(5, 0, 38)
	p.TX, p.RX = 60, 60
	a, _ := P2001(p, 99.99)
	b, _ := P2001(p, 50)
	near2("rain fade", a.Total-b.Total, RainAttenuation(5, 38, 31, .01, Horizontal), 8)
	p.Field = nil
	if _, err := P2001(p, 50); err == nil {
		t.Error("no error without climate data")
	}
}
func withAir(p AreaPath) AreaPath { p.DN50, p.N050 = -40, 325; return p }

func TestP2001Parts(t *testing.T) {
	if q := clearAir(0, .01); math.Abs(q-50) > 1e-9 {
		t.Error("the median must be exceeded for half of the time:", q)
	}
	s := 0.
	for i := -24; i <= 24; i++ {
		s += rainHeights[max(i, -i)]
	}
	if math.Abs(s-1) > 1e-3 {
		t.Error("the rain heights have the sum", s)
	}
	if g := melting(0, 100, 5000); g != 1 {
		t.Error("below the melting layer:", g)
	}
	if g := melting(3000, 3100, 2000); g != 0 {
		t.Error("above the rain:", g)
	}
	if g := melting(1700, 1701, 2000); g < 2 || g > 4 { // the peak in figure C.1 is approximately 3.6
		t.Error("in the melting layer:", g)
	}
	if a := invert(20, func(a float64) float64 { return 50 - a }); math.Abs(a-30) > .01 {
		t.Error("inversion:", a)
	}
	near(t, "oxygen", oxygenSpecific(10), 7.2/100.34*.1+.62/(math.Pow(44, 1.16)+.83)*.1, 1e-9)
}

func FuzzP2001(f *testing.F) {
	f.Add([]byte{10, 50, 200, 3}, 20., 30., 5.8, 10., 1.)
	f.Fuzz(func(t *testing.T, h []byte, tx, rx, ghz, km, time float64) {
		if len(h) < 5 || !(ghz >= .03 && ghz <= 50) || !(km >= .1 && km <= 900) || !(tx >= 1 && tx < 1000) || !(rx >= 1 && rx < 1000) || !(time >= 0 && time <= 100) {
			t.Skip()
		}
		p := WidePath{AreaPath: AreaPath{GHz: ghz, TX: tx, RX: rx, Lat: 52}, Field: typical}
		for i, v := range h {
			p.D, p.Terrain = append(p.D, km*float64(i)/float64(len(h)-1)), append(p.Terrain, float64(v)*4)
			p.Zones = append(p.Zones, Zone(v%3))
		}
		if v, err := P2001(p, time); err != nil || math.IsNaN(v.Total) || math.IsInf(v.Total, 0) {
			t.Fatalf("%+v, %v", v, err)
		}
		if ghz <= 6 && time >= 1 && time <= 50 {
			if v, err := P1812(withAir(p.AreaPath), time, 50, 0); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("P.1812: %g, %v", v, err)
			}
		}
	})
}
