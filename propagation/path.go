package propagation

import "math"

// SpeedOfLight in metres for each nanosecond, thus the wavelength in metres is SpeedOfLight / GHz.
const SpeedOfLight = 0.299792458

// MedianEarthRadius is the effective Earth radius in km for the usual atmosphere (k = 4/3).
const MedianEarthRadius = 6371 * 4.0 / 3

// Polarization of the electric field.
type Polarization uint8

const (
	Horizontal Polarization = iota
	Vertical
)

// FreeSpace returns the free-space loss between isotropic antennas.
func FreeSpace(dKm, ghz float64) float64 {
	return 20 * math.Log10(4*math.Pi*dKm*1000*ghz/SpeedOfLight)
}

// freeEdge is the diffraction parameter of an edge that has no effect.
const freeEdge = -.78

// KnifeEdge returns the loss of one knife edge with the diffraction parameter v.
func KnifeEdge(v float64) float64 {
	if v <= freeEdge {
		return 0
	}
	return 6.9 + 20*math.Log10(math.Sqrt((v-.1)*(v-.1)+1)+v-.1)
}

// Path is a profile between two antennas. D has the distances from the transmitter in km. H has the heights of the terrain
// with obstacles in m. The first and the last point are the sites.
type Path struct {
	D, H   []float64
	TX, RX float64 // antenna heights above sea level, m
	GHz    float64
	Radius float64 // effective Earth radius in km, 0 = MedianEarthRadius
	Pol    Polarization
	Sea    float64 // part of the path over the sea, 0 to 1

	bend *float64 // Earth curvature in 1/km if it is not 1/Radius. It can be zero or negative.
}

func (p *Path) curvature() float64 {
	if p.bend != nil {
		return *p.bend
	}
	return 1 / p.radius()
}

func (p *Path) radius() float64 {
	if p.Radius > 0 {
		return p.Radius
	}
	return MedianEarthRadius
}

// Diffraction returns the delta-Bullington loss of a path. A path with fewer than three points has no loss.
func Diffraction(p Path) float64 {
	n := len(p.D)
	if n < 3 || len(p.H) != n || !(p.D[n-1] > p.D[0]) {
		return 0
	}
	hs, hr := smoothSites(&p)
	return deltaBullington(&p, hs, hr)
}

// deltaBullington adds the loss of the smooth Earth to the Bullington loss. The values hs and hr are the heights of the
// smooth surface at the sites.
func deltaBullington(p *Path, hs, hr float64) float64 {
	n := len(p.D)
	d := p.D[n-1] - p.D[0]
	tx, rx := max(0, p.TX-hs), max(0, p.RX-hr) // rounding can give a very small negative height
	rough := bullington(p, p.TX, p.RX, false)
	sphere := sphericalEarth(d, tx, rx, p.radius(), p.GHz, p.Pol, p.Sea)
	if sphere <= 0 { // the smooth Earth adds nothing, because the Bullington loss is never below 0
		return rough
	}
	return rough + max(0, sphere-bullington(p, tx, rx, true))
}

// bullington replaces all obstacles with one equivalent edge.
func bullington(p *Path, tx, rx float64, flat bool) float64 {
	n := len(p.D)
	d, c, lam := p.D[n-1]-p.D[0], p.curvature(), SpeedOfLight/p.GHz
	ds := p.D[:n-1]
	height := func(i int, x float64) float64 {
		h := float64(500 * c * x * (d - x))
		if !flat {
			h += p.H[i]
		}
		return h
	}
	st := math.Inf(-1)
	for i := 1; i < len(ds); i++ {
		if x := ds[i] - ds[0]; x > 0 && x < d {
			st = max(st, (height(i, x)-tx)/x)
		}
	}
	nu := freeEdge
	if st >= (rx-tx)/d { // the path is blocked
		sr := math.Inf(-1)
		for i := 1; i < len(ds); i++ {
			if x := ds[i] - ds[0]; x > 0 && x < d {
				sr = max(sr, (height(i, x)-rx)/(d-x))
			}
		}
		b := (rx - tx + sr*d) / (st + sr)
		nu = (tx + st*b - (tx*(d-b)+rx*b)/d) * math.Sqrt(.002*d/(lam*b*(d-b)))
	} else {
		// All obstacles are below the ray. Most of them are far below it, and a comparison of the squares finds them without a root.
		k := .002 * d / lam
		most := nu * nu * (1 + 1e-9)
		for i := 1; i < len(ds); i++ {
			x := ds[i] - ds[0]
			if x <= 0 || x >= d {
				continue
			}
			v := height(i, x) - (tx*(d-x)+rx*x)/d
			if v*v*k > most*x*(d-x) {
				continue
			}
			if v *= math.Sqrt(.002 * d / (lam * x * (d - x))); v > nu {
				nu, most = v, v*v*(1+1e-9)
			}
		}
	}
	l := KnifeEdge(nu)
	return l + (1-math.Exp(-l/6))*(10+.02*d)
}

// smoothSites returns the heights at the sites of a straight line that fits the terrain, corrected for obstacles.
func smoothSites(p *Path) (hs, hr float64) {
	hs, hr = smoothLine(p.D, p.H)
	return liftSites(p.D, p.H, p.TX, p.RX, hs, hr)
}

// smoothLine returns the heights at the ends of the straight line that fits a profile best.
func smoothLine(x, h []float64) (hs, hr float64) {
	d := x[len(x)-1] - x[0]
	v1, v2 := 0., 0.
	for i := 1; i < len(x); i++ {
		a, b := x[i-1]-x[0], x[i]-x[0]
		v1 += (b - a) * (h[i] + h[i-1])
		v2 += (b - a) * (h[i]*(2*b+a) + h[i-1]*(b+2*a))
	}
	return (2*v1*d - v2) / (d * d), (v2 - v1*d) / (d * d)
}

// liftSites corrects the ends of the smooth line for obstacles in the line of sight. They are never above the terrain.
func liftSites(x, h []float64, tx, rx, hs, hr float64) (float64, float64) {
	n := len(x)
	d := x[n-1] - x[0]
	top, at, ar := math.Inf(-1), math.Inf(-1), math.Inf(-1)
	for i := 1; i < n-1; i++ {
		a := x[i] - x[0]
		if a <= 0 || a >= d {
			continue
		}
		// Only obstacles above the line have an effect.
		if v := h[i] - (tx*(d-a)+rx*a)/d; v > 0 {
			top, at, ar = max(top, v), max(at, v/a), max(ar, v/(d-a))
		}
	}
	if top > 0 {
		hs -= top * at / (at + ar)
		hr -= top * ar / (at + ar)
	}
	return min(hs, h[0]), min(hr, h[n-1])
}

// sphericalEarth returns the diffraction loss of a smooth Earth. The antenna heights are above the smooth surface.
func sphericalEarth(d, tx, rx, a, ghz float64, pol Polarization, sea float64) float64 {
	if tx+rx <= 0 {
		return firstTerm(d, 0, 0, a, ghz, pol, sea)
	}
	if d >= math.Sqrt(2*a)*(math.Sqrt(.001*tx)+math.Sqrt(.001*rx)) {
		return firstTerm(d, tx, rx, a, ghz, pol, sea)
	}
	c := (tx - rx) / (tx + rx)
	m := 250 * d * d / (a * (tx + rx))
	b := 2 * math.Sqrt((m+1)/(3*m)) * math.Cos(math.Pi/3+math.Acos(max(-1, min(1, 3*c/2*math.Sqrt(3*m/math.Pow(m+1, 3)))))/3)
	d1 := max(0, min(d, d/2*(1+b)))
	d2 := d - d1
	h := ((tx-500*d1*d1/a)*d2 + (rx-500*d2*d2/a)*d1) / d
	need := 17.456 * math.Sqrt(d1*d2*SpeedOfLight/ghz/d)
	if h > need {
		return 0
	}
	free := 0. // an antenna on the ground has no free zone
	if need > 0 {
		free = h / need
	}
	am := 500 * math.Pow(d/(math.Sqrt(tx)+math.Sqrt(rx)), 2)
	return (1 - free) * max(0, firstTerm(d, tx, rx, am, ghz, pol, sea))
}

// firstTerm returns the first term of the residue series for a mixture of land and sea.
func firstTerm(d, tx, rx, a, ghz float64, pol Polarization, sea float64) float64 {
	land := residue(d, tx, rx, a, ghz, pol, 22, .003)
	if sea == 0 {
		return land
	}
	return (1-sea)*land + sea*residue(d, tx, rx, a, ghz, pol, 80, 5)
}
func residue(d, tx, rx, a, ghz float64, pol Polarization, permittivity, conductivity float64) float64 {
	s := 18 * conductivity / ghz
	k := .036 * math.Pow(a*ghz, -1./3) * math.Pow((permittivity-1)*(permittivity-1)+s*s, -.25)
	if pol == Vertical {
		k *= math.Sqrt(permittivity*permittivity + s*s)
	}
	b := (1 + 1.6*k*k + .67*k*k*k*k) / (1 + 4.5*k*k + 1.53*k*k*k*k)
	x := 21.88 * b * math.Cbrt(ghz/(a*a)) * d
	f := -20*math.Log10(x) - 5.6488*math.Pow(x, 1.425)
	if x >= 1.6 {
		f = 11 + 10*math.Log10(x) - 17.6*x
	}
	gain := func(h float64) float64 {
		y := b * .9575 * b * math.Cbrt(ghz*ghz/a) * max(h, 0)
		g := 20 * math.Log10(y+.1*y*y*y)
		if y > 2 {
			g = 17.6*math.Sqrt(y-1.1) - 5*math.Log10(y-1.1) - 8
		}
		return max(g, 2+20*math.Log10(k))
	}
	return -f - gain(tx) - gain(rx)
}
