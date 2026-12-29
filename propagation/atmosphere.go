package propagation

import "math"

// Climate has the local values that the outage models need. The package does not contain climate data.
type Climate struct {
	Rain001 float64 // rain rate in mm/h, exceeded for 0.01 % of the year
	DN1     float64 // refractivity gradient in N/km, not exceeded for 1 % of the year
}

// EarthRadius returns the effective Earth radius in km for a refractivity gradient in N/km. The usual gradient is about -39.
func EarthRadius(gradient float64) float64 { return 6371 * 157 / (157 + math.Max(-150, gradient)) }

// Air is the state of the atmosphere at the antennas.
type Air struct {
	Pressure float64 // total pressure, hPa
	Vapour   float64 // water vapour density, g/m3
	Kelvin   float64
}

// StandardAir is the mean global atmosphere at sea level.
var StandardAir = Air{1013.25, 7.5, 288.15}

// GasAttenuation returns the loss of oxygen and water vapour in dB for each km.
func GasAttenuation(ghz float64, a Air) float64 {
	th := 300 / a.Kelvin
	e := a.Vapour * a.Kelvin / 216.7
	p := a.Pressure - e
	shape := func(f0, w, d float64) float64 {
		return ghz / f0 * ((w-d*(f0-ghz))/((f0-ghz)*(f0-ghz)+w*w) + (w-d*(f0+ghz))/((f0+ghz)*(f0+ghz)+w*w))
	}
	n := 0.
	for _, l := range oxygenLines {
		s := l[1] * 1e-7 * p * th * th * th * math.Exp(l[2]*(1-th))
		w := l[3] * 1e-4 * (p*math.Pow(th, .8-l[4]) + 1.1*e*th)
		w = math.Sqrt(w*w + 2.25e-6)
		n += s * shape(l[0], w, (l[5]+l[6]*th)*1e-4*(p+e)*math.Pow(th, .8))
	}
	d := 5.6e-4 * (p + e) * math.Pow(th, .8)
	n += ghz * p * th * th * (6.14e-5/(d*(1+ghz*ghz/(d*d))) + 1.4e-12*p*math.Pow(th, 1.5)/(1+1.9e-5*math.Pow(ghz, 1.5)))
	for _, l := range waterLines {
		s := l[1] * .1 * e * math.Pow(th, 3.5) * math.Exp(l[2]*(1-th))
		w := l[3] * 1e-4 * (p*math.Pow(th, l[4]) + l[5]*e*math.Pow(th, l[6]))
		w = .535*w + math.Sqrt(.217*w*w+2.1316e-12*l[0]*l[0]/th)
		n += s * shape(l[0], w, 0)
	}
	return .1820 * ghz * n
}

type curve struct {
	t    [][3]float64
	m, c float64
}

func (c curve) at(ghz float64) float64 {
	x := math.Log10(ghz)
	v := c.m*x + c.c
	for _, t := range c.t {
		z := (x - t[1]) / t[2]
		v += t[0] * math.Exp(-z*z)
	}
	return v
}

// Coefficients of P.838-3, first for horizontal and then for vertical polarization.
var (
	rainK = [2]curve{
		{[][3]float64{{-5.33980, -.10008, 1.13098}, {-.35351, 1.2697, .454}, {-.23789, .86036, .15354}, {-.94158, .64552, .16817}}, -.18961, .71147},
		{[][3]float64{{-3.80595, .56934, .81061}, {-3.44965, -.22911, .51059}, {-.39902, .73042, .11899}, {.50167, 1.07319, .27195}}, -.16398, .63297}}
	rainAlpha = [2]curve{
		{[][3]float64{{-.14318, 1.82442, -.55187}, {.29591, .77564, .19822}, {.32177, .63773, .13164}, {-5.37610, -.96230, 1.47828}, {16.1721, -3.29980, 3.4399}}, .67849, -1.95537},
		{[][3]float64{{-.07771, 2.3384, -.76284}, {.56727, .95545, .54039}, {-.20238, 1.1452, .26809}, {-48.2991, .791669, .116226}, {48.5833, .791459, .116479}}, -.053739, .83433}}
)

// RainSpecific returns the rain attenuation in dB/km for a horizontal path, and the exponent of the rain rate. The model
// starts at 1 GHz. Below that frequency, rain has no effect.
func RainSpecific(ghz, rate float64, pol Polarization) (gamma, alpha float64) {
	if ghz < 1 {
		return 0, 1
	}
	k, alpha := rainCoefficients(ghz, pol)
	return k * math.Pow(rate, alpha), alpha
}

func rainCoefficients(ghz float64, pol Polarization) (k, alpha float64) {
	return math.Pow(10, rainK[pol].at(ghz)), rainAlpha[pol].at(ghz)
}

// rainTime returns the percentage of the year with rain.
func rainTime(p6, annual, convective float64) float64 {
	return p6 * -math.Expm1(-.0079*(1-convective)*annual/p6)
}

// rain001 returns the rain attenuation that is exceeded for 0.01 % of the year.
func rain001(dKm, ghz, rate float64, pol Polarization) float64 {
	if dKm <= 0 || rate <= 0 {
		return 0
	}
	g, a := RainSpecific(ghz, rate, pol)
	q := .477*math.Pow(dKm, .633)*math.Pow(rate, .073*a)*math.Pow(ghz, .123) - 10.579*(1-math.Exp(-.024*dKm))
	r := 2.5
	if q >= .4 {
		r = 1 / q
	}
	return g * r * dKm
}
func rainCurve(ghz float64) (c1, c2, c3 float64) {
	c0 := .12
	if ghz >= 10 {
		c0 += .4 * math.Log10(math.Pow(ghz/10, .8))
	}
	return math.Pow(.07, c0) * math.Pow(.12, 1-c0), .855*c0 + .546*(1-c0), .139*c0 + .043*(1-c0)
}

// RainAttenuation returns the rain attenuation of a path that is exceeded for the given percentage of the year. The model is
// valid from 0.001 % to 1 %, and the function limits the percentage to this range.
func RainAttenuation(dKm, ghz, rain001mm, percent float64, pol Polarization) float64 {
	c1, c2, c3 := rainCurve(ghz)
	p := math.Max(.001, math.Min(1, percent))
	return rain001(dKm, ghz, rain001mm, pol) * c1 * math.Pow(p, -(c2+c3*math.Log10(p)))
}

// RainOutage returns the percentage of the year in which rain causes more attenuation than margin. It is the inverse of
// RainAttenuation. The result is 0 if the margin is larger than the attenuation at 0.001 %.
func RainOutage(dKm, ghz, rain001mm, margin float64, pol Polarization) float64 {
	a := rain001(dKm, ghz, rain001mm, pol)
	if margin <= 0 {
		return 100
	}
	if a <= 0 || margin > RainAttenuation(dKm, ghz, rain001mm, .001, pol) {
		return 0
	}
	c1, c2, c3 := rainCurve(ghz)
	x := (-c2 + math.Sqrt(math.Max(0, c2*c2-4*c3*math.Log10(margin/(a*c1))))) / (2 * c3)
	return math.Min(1, math.Pow(10, x)) // more than 1 % is outside the model
}

// MultipathOutage returns the percentage of time in which clear-air fading is deeper than margin, for the average worst month
// and for the average year. The heights are above sea level.
func MultipathOutage(dKm, ghz, tx, rx, margin float64, c Climate, lat float64) (worstMonth, year float64) {
	if dKm <= 0 {
		return 0, 0
	}
	if margin <= 0 {
		return 100, 100
	}
	tilt := math.Abs(rx-tx) / dKm // mrad
	p0 := zeroFade(dKm, tilt, ghz, math.Min(tx, rx), c.DN1)
	at := 25 + 1.2*math.Log10(p0)
	if margin >= at {
		worstMonth = p0 * math.Pow(10, -margin/10)
	} else {
		pt := math.Min(p0*math.Pow(10, -at/10), 99.9999)
		qa := -20 * math.Log10(-math.Log1p(-pt/100)) / at
		shape := func(a float64) (f, g float64) {
			return (1 + .3*math.Pow(10, -a/20)) * math.Pow(10, -.016*a), 4.3 * (math.Pow(10, -a/20) + a/800)
		}
		f, g := shape(at)
		qt := (qa-2)/f - g
		f, g = shape(margin)
		worstMonth = -100 * math.Expm1(-math.Pow(10, -(2+f*(qt+g))*margin/20))
	}
	worstMonth = math.Max(0, math.Min(100, worstMonth))
	return worstMonth, worstMonth * yearFactor(dKm, tilt, lat)
}

// zeroFade returns the multipath occurrence factor in percent of the worst month, with the method for quick planning in P.530.
// P.2001 uses the same formula.
func zeroFade(dKm, tilt, ghz, low, dn1 float64) float64 {
	return math.Pow(10, -4.6-.0027*dn1) * math.Pow(dKm, 3.1) * math.Pow(1+tilt, -1.29) * math.Pow(ghz, .8) * math.Pow(10, -.00089*low)
}

// yearFactor changes a percentage of the worst month into a percentage of the year.
func yearFactor(dKm, tilt, lat float64) float64 {
	sign := 1.
	if math.Abs(lat) > 45 {
		sign = -1
	}
	g := 10.5 - 5.6*math.Log10(1.1+sign*math.Pow(math.Abs(math.Cos(2*lat*math.Pi/180)), .7)) - 2.7*math.Log10(dKm) + 1.7*math.Log10(1+tilt)
	return math.Pow(10, -math.Min(10.8, g)/10)
}
