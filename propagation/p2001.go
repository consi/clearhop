package propagation

import (
	"errors"
	"math"
)

// Names of the climate values that P2001 asks for. They are the maps of Recommendation ITU-R P.2001-6.
const (
	FieldDN50     = "dn50"     // median refractivity gradient in the lowest 1 km, N/km, negative
	FieldDNSup    = "dnsup"    // slope of the gradient for less than 50 % of the time
	FieldDNSub    = "dnsub"    // slope of the gradient for more than 50 % of the time
	FieldDNDZ     = "dndz"     // gradient in the lowest 65 m, not exceeded for 1 % of the year, N/km. P.530 uses a newer map.
	FieldRain6h   = "rain6h"   // probability of rain in a period of 6 hours, %
	FieldRainYear = "rainyear" // mean rain in a year, mm
	FieldRainConv = "rainconv" // part of the rain that is convective
	FieldIsotherm = "isotherm" // mean height of the 0 degree isotherm, km
	FieldVapour   = "vapour"   // median water vapour density at the surface, g/m3
	FieldFoEs01   = "foes01"   // critical frequency of sporadic E for 0.1, 1, 10 and 50 % of the year, MHz
	FieldFoEs1    = "foes1"
	FieldFoEs10   = "foes10"
	FieldFoEs50   = "foes50"
	FieldTropo    = "tropo" // troposcatter climate zone, 0 = sea, 1 to 6
)

// WidePath is the input of P2001. The profile must have equal steps. Clutter is not used, DN50 and N050 come from Field.
type WidePath struct {
	AreaPath
	GainTX, GainRX float64                               // dBi, in the direction of the horizon or of the other site
	Field          func(name string, km float64) float64 // climate value at a distance from the transmitter
}

// Mechanisms has the loss of each part of P2001.
type Mechanisms struct {
	Surface, Duct, Scatter, SporadicE float64 // dB
	Total                             float64
}

// P2001 returns the basic transmission loss of Recommendation ITU-R P.2001-6 that is not exceeded for the given percentage of
// the average year, from 0 to 100. The model is for 30 MHz to 50 GHz and for paths from 3 km to 1000 km or more.
func P2001(p WidePath, time float64) (o Mechanisms, err error) {
	n := len(p.D)
	switch {
	case n < 3 || len(p.Terrain) != n || p.Zones != nil && len(p.Zones) != n:
		return o, errors.New("P.2001 needs a profile with 3 points or more, and slices of the same length")
	case !(p.D[n-1] > p.D[0]):
		return o, errors.New("P.2001 needs a path with a length")
	case !(p.GHz >= .03 && p.GHz <= 50):
		return o, errors.New("P.2001 is only for 0.03 to 50 GHz")
	case !(time >= 0 && time <= 100):
		return o, errors.New("the percentage of time must be from 0 to 100")
	case p.Field == nil:
		return o, errors.New("P.2001 needs climate data")
	}
	d := p.D[n-1] - p.D[0]
	pc := time + 1e-5*(50-time)/50
	qc := 100 - pc
	at := func(name string, km float64) float64 { return p.Field(name, math.Max(0, math.Min(d, km))) }
	ts, rs := p.Terrain[0]+p.TX, p.Terrain[n-1]+p.RX
	low, high := math.Min(ts, rs), math.Max(ts, rs)
	middle := (p.Terrain[(n-1)/2] + p.Terrain[n/2]) / 2
	sea := p.share(Sea)
	gradient := at(FieldDN50, d/2)
	ae := EarthRadius(gradient)
	if pc < 50 {
		gradient += at(FieldDNSup, d/2) * math.Log10(.02*pc)
	} else {
		gradient -= at(FieldDNSub, d/2) * math.Log10(.02*qc)
	}
	bend := (157 + gradient) / (157 * 6371)
	radius := 1e6
	if bend > 1e-6 {
		radius = 1 / bend
	}
	g := horizons(&p.AreaPath, ae, false)
	free := func(km float64) float64 { return 92.4 + 20*math.Log10(p.GHz) + 20*math.Log10(km) }
	straight := free(math.Hypot(d, (ts-rs)/1000))

	// Sub-model 1: diffraction, fading and rain.
	q := Path{D: p.D, H: p.Terrain, TX: ts, RX: rs, GHz: p.GHz, Radius: radius, Pol: p.Pol, Sea: sea, bend: &bend}
	hs, hr := g.diffractionSites(&p.AreaPath, ts, rs)
	diffraction := deltaBullington(&q, hs, hr)
	dn65 := at(FieldDNDZ, d/2)
	occurrence := func(km, tilt, low float64) float64 {
		if km <= 0 {
			return 0
		}
		return zeroFade(km, tilt, p.GHz, low, dn65) * yearFactor(km, tilt, p.Lat)
	}
	clear := 0.
	if g.los {
		clear = occurrence(d, (high-low)/d, low)
	} else {
		clear = math.Max(occurrence(g.dt, math.Abs(g.at), math.Min(ts, p.Terrain[g.lt])), occurrence(g.dr, math.Abs(g.ar), math.Min(rs, p.Terrain[g.lr])))
	}
	clear = math.Max(clear, 1e-30) // the fading formula uses the logarithm
	rainAt := func(km, lo, hi, length float64) rainPath {
		return newRainPath(at(FieldRain6h, km), at(FieldRainYear, km), at(FieldRainConv, km), at(FieldIsotherm, km), lo, hi, length, p.GHz, p.Pol, qc)
	}
	rain := rainAt(d/2, low, high, d)
	fade := invert(qc, func(a float64) float64 {
		return rain.exceeded(a)*rain.time/100 + clearAir(a, clear)*(1-rain.time/100)
	})
	mean := math.Exp(-(ts + rs) / 2 / 5000)
	oxygen := oxygenSpecific(p.GHz) * d * mean
	dry, wet := vapourSpecific(p.GHz, at(FieldVapour, d/2), middle)
	mean = math.Exp(-(ts + rs) / 2 / 2000)
	dry, wet = dry*d*mean, wet*d*mean
	o.Surface = straight + diffraction + fade + rain.vapour*(wet-dry) + oxygen + dry

	// Sub-model 2: ducts and layer reflection.
	beta0, tau := p.ducting()
	area := p.AreaPath
	area.CoastTX, area.CoastRX = p.Coast()
	o.Duct = area.anomalous(&g, d, ts, rs, pc, sea, ae, beta0, tau, sea) + 50/qc + oxygen + dry

	// Sub-model 3: troposcatter.
	o.Scatter = p.scatter(&g, at, rainAt, d, ae, ts, rs, pc, qc, straight)

	// Sub-model 4: sporadic E.
	o.SporadicE = p.sporadicE(&g, at, free, d, ae, pc)

	m := math.Min(o.Surface, o.Duct)
	near := m - 10*math.Log10(math.Pow(10, -.1*(o.Surface-m))+math.Pow(10, -.1*(o.Duct-m)))
	m = math.Min(near, math.Min(o.Scatter, o.SporadicE))
	o.Total = m - 5*math.Log10(math.Pow(10, -.2*(near-m))+math.Pow(10, -.2*(o.Scatter-m))+math.Pow(10, -.2*(o.SporadicE-m)))
	return o, nil
}

// Coast returns the distance over land from each site to the sea. A path without sea gives infinite distances.
func (p *AreaPath) Coast() (tx, rx float64) {
	tx, rx = math.Inf(1), math.Inf(1)
	n := len(p.Zones)
	for i := range p.Zones {
		if p.Zones[i] == Sea {
			if tx = 0; i > 0 {
				tx = (p.D[i-1]+p.D[i])/2 - p.D[0]
			}
			break
		}
	}
	for i := n - 1; i >= 0; i-- {
		if p.Zones[i] == Sea {
			if rx = 0; i < n-1 {
				rx = p.D[n-1] - (p.D[i]+p.D[i+1])/2
			}
			break
		}
	}
	return
}

// clearAir returns the percentage of the time without rain in which the fade is deeper than a. The value zero is the notional
// zero-fade percentage of the year.
func clearAir(a, zero float64) float64 {
	x := math.Pow(10, -.05*math.Abs(a))
	if a >= 0 {
		q := 2 + (1+.3*x)*math.Pow(10, -.016*a)*(3.576-1.955*math.Log10(zero)+4.3*(x+a/800))
		return -100 * math.Expm1(-math.Pow(10, -.05*q*a)*math.Ln2)
	}
	q := 8 + (1+.3*x)*math.Pow(10, .035*a)*(-4.05-2.35*math.Log10(zero)+12*(x-a/800))
	return 100 * math.Exp(-math.Pow(10, .05*q*a)*math.Ln2) // q is positive and a is negative: enhancements are rare
}

// invert finds the attenuation that is exceeded for q percent of the time. The function f must decrease.
func invert(q float64, f func(a float64) float64) float64 {
	hi, lo, step := 5., -5., 10.
	qh, ql := f(hi), f(lo)
	for range 10 {
		if q < qh {
			lo, ql = hi, qh
			step *= 2
			hi += step
			qh = f(hi)
		} else if q > ql {
			hi, qh = lo, ql
			step *= 2
			lo -= step
			ql = f(lo)
		} else {
			break
		}
	}
	for hi-lo > .001 {
		if a := (lo + hi) / 2; f(a) < q {
			hi = a
		} else {
			lo = a
		}
	}
	return (lo + hi) / 2
}

// rainPath has the precipitation parameters of a path, attachment C.
type rainPath struct {
	time     float64 // percent of the year with rain
	vapour   float64 // part of the additional water vapour loss
	a, b, c  float64
	k, alpha float64
	length   float64
	cases    []rainCase
}

// rainCase is one height of the rain with its probability and the mean multiplier for the melting layer.
type rainCase struct{ factor, share float64 }

// rainHeights has the probability of rain heights in steps of 100 m, from the mean height up. The table is symmetrical.
var rainHeights = [25]float64{.049978, .049589, .048439, .046583, .044104, .041110, .037724, .034081, .030312, .026542, .022881, .019419, .016225, .013346, .010808, .008617, .006764, .005227, .003976, .002978, .002196, .001594, .001139, .000802, .000555}

func newRainPath(p6, annual, convective, isotherm, lo, hi, km, ghz float64, pol Polarization, q float64) (r rainPath) {
	mean := 360 + 1000*isotherm
	if p6 <= 0 || annual <= 0 || lo >= mean+2400 {
		return
	}
	r.time = rainTime(p6, annual, convective)
	r.a, r.b = 1.09, annual/(21797*r.time)
	r.c = 26.02 * r.b
	bend := r.time * math.Exp(r.a*(2*r.b-r.c)/(r.c*r.c))
	k, alpha := rainCoefficients(math.Max(1, ghz), pol)
	k *= math.Min(1, ghz)
	r.length = math.Max(.001, math.Min(km, 300))
	l := math.Max(1, r.length)
	r.k = math.Pow(1.763, alpha) * k * (.6546*math.Exp(-.009516*l) + .3499*math.Exp(-.01182*l))
	r.alpha = (.753+.197/l)*alpha + .1572*math.Exp(-.02268*l) - .1594*math.Exp(-.0003617*l)
	below := 0.
	sum := 0.
	for i := -24; i <= 24; i++ {
		top, share := mean+100*float64(i), rainHeights[max(i, -i)]
		switch {
		case lo >= top: // the path is above the rain
		case hi > top-1200:
			f := melting(lo, hi, top)
			r.cases = append(r.cases, rainCase{f, share})
			sum += f * share
		default:
			below += share
		}
	}
	if below > 0 {
		r.cases = append(r.cases, rainCase{1, below})
		sum += below
	}
	r.vapour = .5 * (1 + math.Tanh(6*math.Log10(r.time/q)/math.Log10(r.time/bend)-3)) * sum
	return
}

// exceeded returns the percentage of the time with rain in which the attenuation is more than a.
func (r *rainPath) exceeded(a float64) float64 {
	if a < 0 {
		return 100
	}
	s := 0.
	for _, c := range r.cases {
		if c.factor <= 0 {
			continue
		}
		x := math.Pow(a/(c.factor*r.length*r.k), 1/r.alpha)
		s += c.share * math.Exp(-r.a*x*(r.b*x+1)/(r.c*x+1))
	}
	return 100 * s
}

// melting returns the mean attenuation multiplier between two heights. The melting layer goes 1200 m down from top.
func melting(lo, hi, top float64) float64 {
	layer := func(h float64) float64 {
		switch {
		case h > 0:
			return 0
		case h < -1200:
			return 1
		}
		x := 4 * math.Pow(1-math.Exp(h/70), 2)
		return x / (1 + math.Pow(1-math.Exp(-h*h/360000), 2)*(x-1))
	}
	sl, sh := 1+int(math.Floor((top-lo)/100)), 1+int(math.Floor((top-hi)/100))
	switch {
	case sl < 1:
		return 0
	case sh > 12:
		return 1
	case sl == sh:
		return layer((lo+hi)/2 - top)
	}
	g := 0.
	for s := max(sh, 1); s <= min(sl, 12); s++ {
		x := float64(s)
		h, part := 100*(.5-x), 100.
		if s == sl {
			h, part = .5*(lo-top-100*(x-1)), top-100*(x-1)-lo
		} else if s == sh {
			h, part = .5*(hi-top-100*x), hi-(top-100*x)
		}
		g += part / (hi - lo) * layer(h)
	}
	if sl > 12 {
		g += (top - 1200 - lo) / (hi - lo)
	}
	return g
}

func oxygenSpecific(f float64) float64 {
	return (7.2/(f*f+.34) + .62/(math.Pow(54-f, 1.16)+.83)) * f * f * 1e-3
}

// vapourSpecific returns the loss of water vapour at sea level in dB/km without rain and with rain, for the vapour density at
// a surface with the height h.
func vapourSpecific(f, density, h float64) (dry, wet float64) {
	loss := func(r float64) float64 {
		r *= math.Exp(h / 2000)
		e := .955 + .006*r
		x := (f - 22) / (f + 22)
		return (.046 + .0019*r + 3.98*e/((f-22.235)*(f-22.235)+9.42*e*e)*(1+x*x)) * f * f * r * 1e-4
	}
	more := .4 + .0003*h
	if h > 2600 {
		more = 5 * math.Exp(-h/1800)
	}
	return loss(density), loss(density + more)
}

func (p *WidePath) scatter(g *geometry, at func(string, float64) float64, rainAt func(km, lo, hi, length float64) rainPath, d, ae, ts, rs, pc, qc, free float64) float64 {
	up, down := math.Max(g.at, 0)/1000, math.Max(g.ar, 0)/1000
	half := d / ae / 2
	dt := (d*math.Tan(down+half) - (ts-rs)/1000) / (math.Tan(up+half) + math.Tan(down+half))
	dt = math.Max(0, math.Min(d, dt))
	dr := d - dt
	height := ts + 1000*dt*math.Tan(up) + 1000*dt*dt/(2*ae)
	zone := int(at(FieldTropo, dt) + .5)
	if zone == 0 {
		a, b := int(at(FieldTropo, 0)+.5), int(at(FieldTropo, d)+.5)
		if zone = min(a, b); zone == 0 {
			zone = max(a, b)
		}
	}
	zone = max(0, min(6, zone))
	m := [7]float64{116, 129.6, 119.73, 109.3, 128.5, 119.73, 123.2}[zone]
	// Table E.1 in P.2001-6 has 30.33, 20.27 and 10.32 for gamma. This is a printing error: the loss would be more than 100 dB too
	// high. P.617 and the versions before have these values.
	gamma := [7]float64{.27, .33, .27, .32, .27, .27, .27}[zone]
	angle := math.Max(1e-6, g.angle)
	h := .125e-6 * angle * angle * ae
	ds := .001 * angle * ae
	y := 0.
	poly := func(c3, c2, c1, c0 float64) float64 { return ((c3*ds+c2)*ds+c1)*ds + c0 }
	switch zone {
	case 0:
		y = -9.5 - 3*math.Exp(-.137*h)
	case 1:
		if y = -3.4; ds < 100 {
			y = -8.2
		} else if ds < 1000 {
			y = poly(1.006e-8, -2.569e-5, .02242, -10.2)
		}
	case 3:
		if y = -8.4; ds < 100 {
			y = -10.845
		} else if ds < 465 {
			y = poly(-4.5e-7, 4.45e-4, -.122, -2.645)
		}
	case 4:
		if y = -4; ds < 100 {
			y = -11.5
		} else if ds < 550 {
			y = poly(-8.519e-8, 7.444e-5, -4.18e-4, -12.1)
		}
	default:
		y = -2.2 - (8.1-.23*math.Min(p.GHz, 4))*math.Exp(-.137*h)
	}
	c := -1.26 * math.Pow(math.Max(0, -math.Log10(pc/50)), .63)
	if pc >= 50 {
		c = 1.26 * math.Pow(math.Max(0, -math.Log10((100-pc)/50)), .63)
	}
	ln := 20*math.Log10(5+gamma*.25e-3*angle*d) + 4.34*gamma*h
	dist := math.Max(10*math.Log10(d)+30*math.Log10(angle)+ln, 20*math.Log10(d)+.573*angle+20)
	x := math.Log10(.5 * p.GHz)
	loss := m + 25*math.Log10(p.GHz) - 2.5*x*x + dist + .07*math.Exp(.055*(p.GainTX+p.GainRX)) - c*y
	loss = math.Max(loss, free)

	one := func(km, from, length float64) (fade, vapour float64) {
		r := rainAt(km, from, height, length)
		return invert(qc, func(a float64) float64 {
			clear := 0.
			if a < 0 {
				clear = 100
			}
			return r.exceeded(a)*r.time/100 + clear*(1-r.time/100)
		}), r.vapour
	}
	ft, vt := one(dt/2, ts, dt)
	fr, vr := one(d-dr/2, rs, dr)
	fade := (ft*(1+.018*dt) + fr*(1+.018*dr)) / (1 + .018*d)
	gas := func(km, surface, elevation, length float64) (o, dry, wet float64) {
		s := math.Sin(elevation)
		reach := func(l, c float64) float64 {
			l /= .65*s + .35*math.Sqrt(s*s+c)
			return l * -math.Expm1(-length/l)
		}
		dry, wet = vapourSpecific(p.GHz, at(FieldVapour, km), surface)
		w := reach(2, .00122) * math.Exp(-surface/2000)
		return oxygenSpecific(p.GHz) * reach(5, .00304) * math.Exp(-surface/5000), dry * w, wet * w
	}
	o1, d1, w1 := gas(0, p.Terrain[0], up, dt)
	o2, d2, w2 := gas(d, p.Terrain[len(p.Terrain)-1], down, dr)
	return loss + fade + .5*(vt+vr)*(w1+w2-d1-d2) + o1 + o2 + d1 + d2
}

func (p *WidePath) sporadicE(g *geometry, at func(string, float64) float64, free func(km float64) float64, d, ae, pc float64) float64 {
	critical := func(km float64) float64 {
		n1, n2, p1, p2 := FieldFoEs01, FieldFoEs1, .1, 1.
		if pc > 10 {
			n1, n2, p1, p2 = FieldFoEs10, FieldFoEs50, 10, 50
		} else if pc >= 1 {
			n1, n2, p1, p2 = FieldFoEs1, FieldFoEs10, 1, 10
		}
		a, b := at(n1, km), at(n2, km)
		return math.Max(.01, a+(b-a)*math.Log10(pc/p1)/math.Log10(p2/p1))
	}
	const layer = 120 // km
	hops := func(n, fo float64) float64 {
		x := d / n
		f := 1000 * p.GHz / fo
		loss := (40/(1+x/130+x*x/62500)+.2*(x/2600)*(x/2600))*f*f + math.Exp((d-[3]float64{0, 1660, 3220}[int(n)])/(280*n))
		a := x / 2 / ae
		slope := 2 * n * math.Sqrt(ae*ae+(ae+layer)*(ae+layer)-2*ae*(ae+layer)*math.Cos(a))
		elevation := math.Pi/2 - math.Atan(ae*math.Sin(a)/(layer+ae*(1-math.Cos(a)))) - a
		edge := func(horizon, km float64) float64 {
			h := math.Max(-1.5, math.Min(1.5, horizon/1000)) // the slope is not an angle for very steep terrain
			z := h - elevation
			return KnifeEdge(math.Copysign(3.651*math.Sqrt(1000*p.GHz*km*(1-math.Cos(z))/math.Cos(h)), z))
		}
		return free(slope) + loss + edge(g.at, g.dt) + edge(g.ar, g.dr)
	}
	a, b := hops(1, critical(d/2)), hops(2, math.Min(critical(d/4), critical(d*3/4)))
	m := math.Min(a, b)
	if math.Abs(a-b) > 20 {
		return m
	}
	return m - 10*math.Log10(math.Pow(10, -.1*(a-m))+math.Pow(10, -.1*(b-m)))
}
