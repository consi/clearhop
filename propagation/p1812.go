package propagation

import (
	"errors"
	"math"
)

// Zone is a radio-climatic zone of P.1812.
type Zone uint8

const (
	Inland Zone = iota
	Coastal
	Sea
)

// AreaPath is the input of P1812. All profile slices have the same length. The first and the last points are the sites.
type AreaPath struct {
	D       []float64 // distance from the transmitter, km
	Terrain []float64 // terrain height above sea level, m
	Clutter []float64 // height of trees and buildings above the terrain, m; nil = none
	Zones   []Zone    // nil = inland
	TX, RX  float64   // antenna heights above the terrain, m
	GHz     float64
	Pol     Polarization
	Lat     float64 // latitude of the centre of the path, degrees
	DN50    float64 // median refractivity gradient in the lowest 1 km, N/km. It is negative, as in P.453.
	N050    float64 // median surface refractivity at sea level, N-units
	// Coast distances over land along the path from each site, km. A zero value with a Sea zone at the site means a site at sea.
	CoastTX, CoastRX float64
}

// P1812 returns the basic transmission loss of Recommendation ITU-R P.1812 for the given percentage of time (1 to 50) and of
// locations (more than 0, less than 100). The value sigma is the location variability in dB. The model is for 30 MHz to 6 GHz.
func P1812(p AreaPath, time, locations, sigma float64) (float64, error) {
	n := len(p.D)
	switch {
	case n < 5 || len(p.Terrain) != n || p.Clutter != nil && len(p.Clutter) != n || p.Zones != nil && len(p.Zones) != n:
		return 0, errors.New("P.1812 needs a profile with 5 points or more, and slices of the same length")
	case !(p.D[n-1] > p.D[0]):
		return 0, errors.New("P.1812 needs a path with a length")
	case !(p.GHz >= .03 && p.GHz <= 6):
		return 0, errors.New("P.1812 is only for 0.03 to 6 GHz")
	case !(time >= 1 && time <= 50):
		return 0, errors.New("P.1812 is only for 1 to 50 % of the time")
	case !(locations > 0 && locations < 100):
		return 0, errors.New("the percentage of locations must be between 0 and 100")
	}
	d := p.D[n-1] - p.D[0]
	top := func(i int) float64 {
		if p.Clutter == nil || i == 0 || i == n-1 {
			return p.Terrain[i]
		}
		return p.Terrain[i] + p.Clutter[i]
	}
	zone := func(i int) Zone {
		if p.Zones == nil {
			return Inland
		}
		return p.Zones[i]
	}
	beta0, tau := p.ducting()
	ae, ab := EarthRadius(p.DN50), 6371*3.
	ts, rs := p.Terrain[0]+p.TX, p.Terrain[n-1]+p.RX
	g := horizons(&p, ae, true)

	// Line of sight.
	free := 92.4 + 20*math.Log10(p.GHz) + 10*math.Log10(d*d+(ts-rs)*(ts-rs)/1e6)
	multipath := 2.6 * (1 - math.Exp(-.1*(g.dt+g.dr)))
	freeP, freeB := free+multipath*math.Log10(time/50), free+multipath*math.Log10(beta0/50)

	// Diffraction, for the median and for the Earth radius that is exceeded for beta0 percent of the time.
	h := make([]float64, n)
	for i := range h {
		h[i] = top(i)
	}
	q := Path{D: p.D, H: h, TX: ts, RX: rs, GHz: p.GHz, Radius: ae, Pol: p.Pol}
	sea := p.share(Sea)
	q.Sea = sea
	hs, hr := g.diffractionSites(&p, ts, rs)
	d50 := deltaBullington(&q, hs, hr)
	dp := d50
	fi := 1.
	if time > beta0 {
		fi = normalQuantile(time/100) / normalQuantile(beta0/100)
	}
	if time < 50 {
		q.Radius = ab
		dp = d50 + fi*(deltaBullington(&q, hs, hr)-d50)
	}

	// Combination of the mechanisms.
	fj := 1 - .5*(1+math.Tanh(3*.8*(g.angle-.3)/.3))
	fk := 1 - .5*(1+math.Tanh(3*.5*(d-20)/20))
	median, diffracted := free+d50, freeP+dp
	low := freeP + (1-sea)*dp
	if time >= beta0 {
		low = median + (freeB+(1-sea)*dp-median)*fi
	}
	ducted := p.anomalous(&g, d, ts, rs, time, sea, ae, beta0, tau, 1)
	const eta = 2.5
	m := math.Max(ducted, freeP) // a form of the sum that cannot overflow
	duct := m + eta*math.Log(math.Exp((ducted-m)/eta)+math.Exp((freeP-m)/eta))
	if duct <= diffracted {
		diffracted = duct + (diffracted-duct)*fk
	}
	mixed := diffracted + (low-diffracted)*fj
	f := math.Log10(p.GHz / 2)
	scatter := 190.1 + 25*math.Log10(p.GHz) - 2.5*f*f + 20*math.Log10(d) + .573*g.angle - .15*p.N050 - 10.125*math.Pow(math.Log10(50/time), .7)
	loss := powerSum(scatter, mixed)
	if zone(n-1) != Sea {
		loss -= normalQuantile(locations/100) * sigma
	}
	return math.Max(freeP, loss), nil
}

// powerSum combines two losses of the troposphere: -5 log(10^(-0.2 a) + 10^(-0.2 b)).
func powerSum(a, b float64) float64 {
	m := math.Min(a, b)
	return m - 5*math.Log10(1+math.Pow(10, -.2*(math.Max(a, b)-m)))
}

// LocationSigma returns the location variability in dB for outdoor receivers, for a square area with the given side in m.
// The clutter is the height of the objects near the receiver.
func LocationSigma(ghz, rx, clutter, side float64) float64 {
	u := math.Max(0, math.Min(1, 1-(rx-clutter)/10))
	if rx < clutter {
		u = 1
	}
	return (.52 + .024*ghz) * math.Pow(side, .28) * u
}

// sections calls f with the length of each continuous part of the path with a zone that ok accepts. A part ends in the middle
// between two points.
func (p *AreaPath) sections(ok func(Zone) bool, f func(km float64)) {
	n := len(p.D)
	if p.Zones == nil {
		if ok(Inland) {
			f(p.D[n-1] - p.D[0])
		}
		return
	}
	for i := 0; i < n; i++ {
		if !ok(p.Zones[i]) {
			continue
		}
		j := i
		for j+1 < n && ok(p.Zones[j+1]) {
			j++
		}
		l := p.D[j] - p.D[i]
		if j < n-1 {
			l += (p.D[j+1] - p.D[j]) / 2
		}
		if i > 0 {
			l += (p.D[i] - p.D[i-1]) / 2
		}
		f(l)
		i = j
	}
}
func (p *AreaPath) longest(ok func(Zone) bool) (m float64) {
	p.sections(ok, func(l float64) { m = math.Max(m, l) })
	return
}
func (p *AreaPath) share(z Zone) (s float64) {
	p.sections(func(q Zone) bool { return q == z }, func(l float64) { s += l })
	return s / (p.D[len(p.D)-1] - p.D[0])
}

// geometry has the horizons and the smooth surface of a path.
type geometry struct {
	dt, dr float64 // distance to the horizon, km
	at, ar float64 // elevation of the horizon, mrad
	angle  float64 // angular distance, mrad
	hs, hr float64 // smooth surface at the sites, without corrections
	et, er float64 // effective antenna heights for ducts, m
	rough  float64 // terrain roughness, m
	lt, lr int     // profile points of the horizons
	los    bool
}

func horizons(p *AreaPath, ae float64, arctan bool) (g geometry) {
	n := len(p.D)
	d := p.D[n-1] - p.D[0]
	h := p.Terrain
	ts, rs := h[0]+p.TX, h[n-1]+p.RX
	g.hs, g.hr = smoothLine(p.D, h)
	up := func(h, from, x float64) float64 { return (h-from)/(1000*x) - x/(2*ae) }
	mrad := func(a float64) float64 { // the largest slope also has the largest angle, so only the result needs it
		if arctan { // P.1812; P.2001 uses the slope
			a = math.Atan(a)
		}
		return 1000 * a
	}
	direct := up(rs, ts, d)
	best, lt, lr := math.Inf(-1), 0, 0
	for i := 1; i < n-1; i++ {
		if a := up(h[i], ts, p.D[i]-p.D[0]); a > best {
			best, lt = a, i
		}
	}
	g.at = mrad(math.Max(best, direct))
	if best > direct { // beyond the horizon
		g.ar = math.Inf(-1)
		for i := 1; i < n-1; i++ {
			if a := up(h[i], rs, p.D[n-1]-p.D[i]); a >= g.ar {
				g.ar, lr = a, i
			}
		}
		g.ar = mrad(g.ar)
	} else {
		g.ar = mrad(up(ts, rs, d))
		nu := math.Inf(-1)
		for i := 1; i < n-1; i++ {
			x := p.D[i] - p.D[0]
			v := (h[i] + 500/ae*x*(d-x) - (ts*(d-x)+rs*x)/d) * math.Sqrt(.002*d/(SpeedOfLight/p.GHz*x*(d-x)))
			if v >= nu {
				nu, lt = v, i
			}
		}
		lr = lt
	}
	g.dt, g.dr = p.D[lt]-p.D[0], p.D[n-1]-p.D[lr]
	g.angle = 1000*d/ae + g.at + g.ar
	g.lt, g.lr, g.los = lt, lr, best <= direct
	s, r := math.Min(g.hs, h[0]), math.Min(g.hr, h[n-1])
	g.et, g.er = p.TX+h[0]-s, p.RX+h[n-1]-r
	g.rough = math.Inf(-1)
	for i := lt; i <= lr; i++ {
		g.rough = math.Max(g.rough, h[i]-(s+(r-s)/d*(p.D[i]-p.D[0])))
	}
	return
}

// diffractionSites corrects the smooth surface for obstacles. It uses the terrain without clutter.
func (g *geometry) diffractionSites(p *AreaPath, ts, rs float64) (hs, hr float64) {
	return liftSites(p.D, p.Terrain, ts, rs, g.hs, g.hr)
}

// ducting returns the percentage of time with ducts at the centre of the path, and a value that depends on the longest inland
// section.
func (p *AreaPath) ducting() (beta0, tau float64) {
	land := p.longest(func(z Zone) bool { return z != Sea })
	inland := p.longest(func(z Zone) bool { return z == Inland })
	tau = 1 - math.Exp(-4.12e-4*math.Pow(inland, 2.41))
	mu1 := math.Min(1, math.Pow(math.Pow(10, -land/(16-6.6*tau))+math.Pow(10, -(2.48+1.77*tau)), .2))
	if lat := math.Abs(p.Lat); lat <= 70 {
		return math.Pow(10, -.015*lat+1.67) * mu1 * math.Pow(mu1, -.935+.0176*lat), tau
	}
	return 4.17 * mu1 * math.Pow(mu1, .3), tau
}

// anomalous returns the loss in ducts and by layer reflection. The factor low applies to the correction below 0.5 GHz.
func (p *AreaPath) anomalous(g *geometry, d, ts, rs, time, sea, ae, beta0, tau, low float64) float64 {
	f, root := p.GHz, math.Cbrt(p.GHz)
	if f < .5 {
		low *= 45.375 - 137*f + 92.5*f*f
	} else {
		low = 0
	}
	shield := func(a, l float64) float64 {
		if a -= .1 * l; a > 0 {
			return 20*math.Log10(1+.361*a*math.Sqrt(f*l)) + .264*a*root
		}
		return 0
	}
	coast := func(c, l, h float64) float64 {
		if sea >= .75 && c <= 5 && c <= l {
			return -3 * math.Exp(-.25*c*c) * (1 + math.Tanh(.07*(50-h)))
		}
		return 0
	}
	ct, cr := p.CoastTX, p.CoastRX
	if p.Zones == nil {
		ct, cr = math.Inf(1), math.Inf(1)
	} else {
		if p.Zones[0] == Sea {
			ct = 0
		}
		if p.Zones[len(p.Zones)-1] == Sea {
			cr = 0
		}
	}
	a := 102.45 + 20*math.Log10(f) + 20*math.Log10(g.dt+g.dr) + low + shield(g.at, g.dt) + shield(g.ar, g.dr) + coast(ct, g.dt, ts) + coast(cr, g.dr, rs)
	angle := 1000*d/ae + math.Min(g.at, .1*g.dt) + math.Min(g.ar, .1*g.dr)
	mu3 := 1.
	if g.rough > 10 {
		mu3 = math.Exp(-4.6e-5 * (g.rough - 10) * (43 + 6*math.Min(d-g.dt-g.dr, 40)))
	}
	alpha := math.Max(-3.4, -.6-3.5e-9*math.Pow(d, 3.1)*tau)
	mu2 := math.Min(1, math.Pow(500/ae*d*d/math.Pow(math.Sqrt(g.et)+math.Sqrt(g.er), 2), alpha))
	beta := math.Max(1e-30, beta0*mu2*mu3) // the logarithm needs a positive value
	lb := math.Log10(beta)
	gamma := 1.076 / math.Pow(2.0058-lb, 1.012) * math.Exp(-(9.51-4.8*lb+.198*lb*lb)*1e-6*math.Pow(d, 1.13))
	return a + 5e-5*ae*root*math.Max(0, angle) - 12 + (1.2+3.7e-3*d)*math.Log10(time/beta) + 12*math.Pow(time/beta, gamma)
}

// normalQuantile is the approximation of the inverse normal distribution in P.1812. It is positive for x less than 0.5.
func normalQuantile(x float64) float64 {
	x = math.Max(1e-6, math.Min(1-1e-6, x))
	if x > .5 {
		return -normalQuantile(1 - x)
	}
	t := math.Sqrt(-2 * math.Log(x))
	return t - ((.010328*t+.802853)*t+2.515516698)/(((.001308*t+.189269)*t+1.432788)*t+1)
}
