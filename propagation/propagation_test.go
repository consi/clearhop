package propagation

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"os"
	"testing"
)

// The reference values come from ITU-Rpy 0.5.1 and from Py1812 (I. Stevanovic, OFCOM).
type reference struct {
	Gas      [][2]float64 `json:"gas"`
	Rain     [][4]float64 `json:"rain"`
	RainLink [][6]float64 `json:"rainlink"`
	Multi    [][8]float64 `json:"multi"`
	Delta    []struct {
		D, G              []float64
		HTS, HRS          float64
		HST, HSR          float64
		F, AP, Bull, H, V float64
	} `json:"delta"`
}

func load(t *testing.T) (r reference) {
	b, err := os.ReadFile("testdata/itu.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Gas) == 0 || len(r.Rain) == 0 || len(r.RainLink) == 0 || len(r.Multi) == 0 || len(r.Delta) == 0 {
		t.Fatal("reference data is not complete")
	}
	return
}
func near(t *testing.T, what string, got, want, rel float64) {
	t.Helper()
	if !(math.Abs(got-want) <= rel*math.Abs(want)+1e-9) {
		t.Errorf("%s: got %g, want %g", what, got, want)
	}
}

func TestReference(t *testing.T) {
	r := load(t)
	pol := func(tilt float64) Polarization {
		if tilt == 90 {
			return Vertical
		}
		return Horizontal
	}
	for _, v := range r.Gas {
		near(t, "gas", GasAttenuation(v[0], StandardAir), v[1], 1e-3)
	}
	for _, v := range r.Rain {
		if v[2] != 45 {
			g, _ := RainSpecific(v[0], v[1], pol(v[2]))
			near(t, "rain", g, v[3], 1e-6)
		}
	}
	for _, v := range r.RainLink {
		a := RainAttenuation(v[1], v[0], v[3], v[2], pol(v[4]))
		near(t, "rain on a path", a, v[5], 1e-6)
		if p := RainOutage(v[1], v[0], v[3], a*.999999, pol(v[4])); v[2] < 1 {
			near(t, "rain outage", p, v[2], 1e-3)
		}
	}
	for _, v := range r.Multi {
		w, y := MultipathOutage(v[0], v[1], v[2], v[3], v[4], Climate{DN1: v[6]}, 52)
		// The reference uses the detailed method with the roughness of the terrain. Change its occurrence factor.
		tilt := math.Abs(v[2]-v[3]) / v[0]
		detailed := math.Pow(10, -4.4-.0027*v[6]) * math.Pow(10+v[5], -.46) * math.Pow(v[0], 3.4) * math.Pow(1+tilt, -1.03) * math.Pow(v[1], .8) * math.Pow(10, -.00076*math.Min(v[2], v[3]))
		w *= detailed / zeroFade(v[0], tilt, v[1], math.Min(v[2], v[3]), v[6])
		if v[4] >= 40 { // the reference has only the formula for deep fading
			near(t, "multipath", w, v[7], 1e-6)
		}
		if y > w || y < 0 {
			t.Errorf("year %g, worst month %g", y, w)
		}
	}
	for _, v := range r.Delta {
		for i, want := range []float64{v.H, v.V} {
			p := Path{D: v.D, H: v.G, TX: v.HTS, RX: v.HRS, GHz: v.F, Radius: v.AP, Pol: Polarization(i)}
			if got := deltaBullington(&p, v.HST, v.HSR); math.Abs(got-want) > .01 {
				t.Errorf("diffraction %v GHz: got %.3f, want %.3f", v.F, got, want)
			}
		}
	}
}

func TestKnownValues(t *testing.T) {
	near(t, "free space, 1 km at 1 GHz", FreeSpace(1, 1), 92.4478, 1e-5)
	near(t, "edge at line of sight", KnifeEdge(0), 6.03, 2e-3)
	near(t, "noise in 1 MHz", ThermalNoise(1), -114, 1e-9)
	near(t, "noise above 1 GHz", NoiseFactor(5, 6, City), 6, 1e-9)
	near(t, "standard Earth", EarthRadius(-39.25), MedianEarthRadius, 1e-3)
}

func TestOutageDecreasesWithMargin(t *testing.T) {
	c := Climate{27, -163}
	lastR, lastM := 101., 101.
	for m := 0.; m < 60; m += .5 {
		r := RainOutage(10, 18, c.Rain001, m, Horizontal)
		w, _ := MultipathOutage(30, 7, 150, 160, m, c, 52)
		if r > lastR || w > lastM*1.0001 {
			t.Fatalf("margin %g: rain %g after %g, multipath %g after %g", m, r, lastR, w, lastM)
		}
		lastR, lastM = r, w
	}
}

func FuzzDiffraction(f *testing.F) {
	f.Add([]byte{10, 50, 200, 3}, 20., 30., 5.8, 10.)
	f.Fuzz(func(t *testing.T, h []byte, tx, rx, ghz, km float64) {
		if len(h) < 2 || !(ghz >= .03 && ghz <= 100) || !(km >= .01 && km <= 500) || !(tx >= 0 && tx < 1000) || !(rx >= 0 && rx < 1000) {
			t.Skip()
		}
		p := Path{GHz: ghz, TX: float64(h[0]) + tx, RX: float64(h[len(h)-1]) + rx}
		for i, v := range h {
			p.D, p.H = append(p.D, km*float64(i)/float64(len(h)-1)), append(p.H, float64(v))
		}
		for _, p.Pol = range []Polarization{Horizontal, Vertical} {
			if l := Diffraction(p); !(l >= 0) || math.IsInf(l, 0) {
				t.Fatalf("loss %g for %+v", l, p)
			}
		}
	})
}

// The fast search for the edge gives the same loss as the formulas of P.526 at each point.
func TestBullington(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	blocked, free, partly := 0, 0, 0
	for range 5000 {
		n := 3 + r.IntN(300)
		p := Path{D: make([]float64, n), H: make([]float64, n), GHz: math.Pow(10, -1.5+3*r.Float64()), Radius: 8500}
		step, rough := math.Pow(10, -3+2*r.Float64()), math.Pow(10, 3*r.Float64())
		for i := range n {
			p.D[i], p.H[i] = float64(i)*step, 200+rough*r.Float64()
		}
		p.TX, p.RX = p.H[0]+200*r.Float64(), p.H[n-1]+200*r.Float64()
		for _, flat := range []bool{false, true} {
			d, lam := p.D[n-1], SpeedOfLight/p.GHz
			st, sr, nu := math.Inf(-1), math.Inf(-1), math.Inf(-1)
			for i := 1; i < n-1; i++ {
				x := p.D[i]
				h := 500 / p.Radius * x * (d - x)
				if !flat {
					h += p.H[i]
				}
				st, sr = max(st, (h-p.TX)/x), max(sr, (h-p.RX)/(d-x))
				nu = max(nu, (h-(p.TX*(d-x)+p.RX*x)/d)*math.Sqrt(.002*d/(lam*x*(d-x))))
			}
			if st >= (p.RX-p.TX)/d {
				b := (p.RX - p.TX + sr*d) / (st + sr)
				nu = (p.TX + st*b - (p.TX*(d-b)+p.RX*b)/d) * math.Sqrt(.002*d/(lam*b*(d-b)))
				blocked++
			} else if nu <= -.78 {
				free++
			} else {
				partly++
			}
			l := KnifeEdge(nu)
			want := l + (1-math.Exp(-l/6))*(10+.02*d)
			if got := bullington(&p, p.TX, p.RX, flat); math.Abs(got-want) > 1e-9 {
				t.Fatalf("%d points, %g GHz, flat %v: %g dB, want %g", n, p.GHz, flat, got, want)
			}
		}
	}
	if min(blocked, free, partly) < 100 {
		t.Errorf("only %d blocked, %d free and %d other paths", blocked, free, partly)
	}
}
