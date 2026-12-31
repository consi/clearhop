package link

import (
	"math"
)

// Antenna gives the gain in dBi. The angles are in degrees from the main direction: az is positive to the right and el is
// positive upward.
type Antenna interface{ Gain(az, el float64) float64 }

// Isotropic is an antenna with the same gain in all directions.
type Isotropic float64

// Gain implements Antenna.
func (a Isotropic) Gain(_, _ float64) float64 { return float64(a) }

// Sector is a sector antenna with a parabolic main lobe in both planes, as in 3GPP TR 36.814. A Pattern of it adds
// both cuts, as for antenna files, so it has less gain at the back and far below.
type Sector struct {
	Peak    float64 // dBi
	AzWidth float64 // 3 dB width in degrees; 360 = the same gain in all directions
	ElWidth float64
	Name    string // nothing = a name from the widths
}

// Gain implements Antenna.
func (a Sector) Gain(az, el float64) float64 {
	const m = 25 // front to back, dB
	h := 0.
	if a.AzWidth < 360 {
		h = math.Min(m, 12*math.Pow(wrap(az)/a.AzWidth, 2))
	}
	v := math.Min(m, 12*math.Pow(el/a.ElWidth, 2))
	return a.Peak - math.Min(m, h+v)
}

// wrap changes an angle to the range from -180 to 180 degrees.
func wrap(a float64) float64 { return a - 360*math.Floor((a+180)/360) }

// Pattern is an antenna with one cut in each plane, at 1 degree steps. The loss of both cuts adds up. This is the usual method for
// antennas that have only these two cuts, and it is good near the main lobe.
type Pattern struct {
	Name string
	Peak float64      // dBi
	H, V [360]float64 // loss in dB relative to Peak; H is positive to the right, V is positive downward, as in MSI Planet files
}

// Gain implements Antenna.
func (a *Pattern) Gain(az, el float64) float64 {
	at := func(c *[360]float64, x float64) float64 {
		x -= 360 * math.Floor(x/360)
		i := int(x)
		f := x - float64(i)
		return c[i%360]*(1-f) + c[(i+1)%360]*f
	}
	return a.Peak - at(&a.H, az) - at(&a.V, -el)
}

// Pattern returns the two cuts of a sector antenna.
func (a Sector) Pattern(name string) *Pattern {
	p := &Pattern{Name: name, Peak: a.Peak}
	for i := range 360 {
		x := wrap(float64(i))
		p.H[i], p.V[i] = a.Peak-a.Gain(x, 0), a.Peak-a.Gain(0, -x)
	}
	if a.AzWidth >= 360 {
		p.mirror()
	}
	return p
}

// mirror makes the back of the vertical cut equal to the front, for antennas without a main direction.
func (a *Pattern) mirror() {
	for i := 91; i < 270; i++ {
		a.V[i] = a.V[(540-i)%360]
	}
}

// rod is a vertical rod: a dipole, or a quarter wave with radials, which has almost the same pattern on a mast. Its field is
// cos(90° sin el) / cos el.
func rod(name string, peak float64) *Pattern {
	p := &Pattern{Name: name, Peak: peak}
	for i := range 360 {
		s, c := math.Sincos(float64(i) * math.Pi / 180)
		p.V[i] = 25 // near the ends of the rod
		if math.Abs(c) > .02 {
			p.V[i] = math.Min(25, -20*math.Log10(math.Abs(math.Cos(math.Pi/2*s)/c)))
		}
	}
	return p
}

// Mounted is an antenna that is turned on its mast.
type Mounted struct {
	Antenna
	Down float64 // mechanical tilt, degrees downward
	Skew float64 // rotation around the main direction, degrees clockwise if you look from behind the antenna
}

// Gain implements Antenna. It turns the direction into the frame of the antenna.
func (a Mounted) Gain(az, el float64) float64 {
	const deg = math.Pi / 180
	sa, ca := math.Sincos(az * deg)
	se, ce := math.Sincos(el * deg)
	st, ct := math.Sincos(a.Down * deg)
	ss, cs := math.Sincos(a.Skew * deg)
	x, y, z := ce*ca, ce*sa, se // forward, right, up
	forward, up := x*ct-z*st, x*st+z*ct
	right := y*cs - up*ss
	up = up*cs + y*ss
	return a.Antenna.Gain(math.Atan2(right, forward)/deg, math.Asin(math.Max(-1, math.Min(1, up)))/deg)
}
