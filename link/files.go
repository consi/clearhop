package link

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

const dipole = 2.15 // gain of a half-wave dipole, dBi

// ParsePattern reads an antenna file: MSI Planet (.msi, .pln), which most tools for radio planning use, or the standard format
// NSMA WG16.99.050 / TIA-804-B (.adf).
func ParsePattern(text string) (*Pattern, error) {
	text = strings.TrimPrefix(text, "\ufeff")
	for l := range strings.Lines(text) {
		if l = strings.ToUpper(strings.TrimSpace(l)); l != "" {
			if strings.HasPrefix(l, "REVNUM:") {
				return parseNSMA(text)
			}
			break
		}
	}
	return parseMSI(text)
}

// cut collects the values of one plane and fills the angles between them.
type cut struct{ at, loss []float64 }

func (c *cut) add(angle, loss float64) error {
	if !(angle >= -360 && angle <= 360) || !(math.Abs(loss) < 200) {
		return errors.New("the angle or the value is not possible")
	}
	c.at, c.loss = append(c.at, angle-360*math.Floor(angle/360)), append(c.loss, loss)
	return nil
}

// values returns the loss for each degree. If the cut covers only a part of the circle, the other part gets the largest loss of
// the cut, because there is no better information.
func (c *cut) values(name string) (o [360]float64, err error) {
	if len(c.at) < 8 {
		return o, fmt.Errorf("the %s cut has only %d values", name, len(c.at))
	}
	order := make([]int, len(c.at))
	most := 0.
	for i := range order {
		order[i] = i
		most = math.Max(most, c.loss[i])
	}
	sort.SliceStable(order, func(i, j int) bool { return c.at[order[i]] < c.at[order[j]] })
	n := len(order)
	k := 0
	for d := range o {
		a := float64(d)
		for k < n && c.at[order[k]] < a {
			k++
		}
		// the neighbours on the circle
		hi, lo := order[k%n], order[(k+n-1)%n]
		x, y := c.at[lo], c.at[hi]
		if k == 0 {
			x -= 360
		}
		if k == n {
			y += 360
		}
		switch {
		case y == a:
			o[d] = c.loss[hi]
		case y-x > 20:
			o[d] = most
		default:
			f := (a - x) / (y - x)
			o[d] = c.loss[lo]*(1-f) + c.loss[hi]*f
		}
	}
	return o, nil
}

func parseMSI(text string) (*Pattern, error) {
	p := &Pattern{Peak: math.NaN()}
	var h, v cut
	var now *cut
	s := bufio.NewScanner(strings.NewReader(text))
	for n := 1; s.Scan(); n++ {
		f := strings.Fields(strings.ReplaceAll(s.Text(), ",", " "))
		if len(f) == 0 {
			continue
		}
		switch strings.ToUpper(f[0]) {
		case "NAME":
			p.Name = strings.Join(f[1:], " ")
			continue
		case "GAIN":
			g, err := msiGain(strings.Join(f[1:], " "))
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
			p.Peak = g
			continue
		case "HORIZONTAL":
			now = &h
			continue
		case "VERTICAL":
			now = &v
			continue
		}
		if now == nil {
			continue // other header lines
		}
		if len(f) != 2 {
			return nil, fmt.Errorf("line %d: expected an angle and a loss", n)
		}
		a, e1 := strconv.ParseFloat(f[0], 64)
		l, e2 := strconv.ParseFloat(f[1], 64)
		if err := errors.Join(e1, e2); err != nil {
			return nil, fmt.Errorf("line %d: %q is not a pair of numbers", n, s.Text())
		}
		if err := now.add(a, math.Abs(l)); err != nil { // some files have the loss as negative numbers
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if h.at == nil && v.at == nil {
		return nil, errors.New("this is not an antenna file; use MSI Planet (.msi, .pln) or NSMA/TIA-804 (.adf)")
	}
	if math.IsNaN(p.Peak) {
		return nil, errors.New("the file has no gain")
	}
	return p.finish(&h, &v)
}

func (p *Pattern) finish(h, v *cut) (*Pattern, error) {
	var e1, e2 error
	p.H, e1 = h.values("horizontal")
	p.V, e2 = v.values("vertical")
	if err := errors.Join(e1, e2); err != nil {
		return nil, err
	}
	if !(p.Peak >= -50 && p.Peak <= 80) {
		return nil, fmt.Errorf("a gain of %g dBi is not possible", p.Peak)
	}
	return p, nil
}

// msiGain reads "17.5 dBi", "15.35 dBd", "17.5dBi" or "(dBi) 17.5". A gain without a unit is in dBd.
func msiGain(s string) (float64, error) {
	low := strings.ToLower(s)
	add := dipole
	if strings.Contains(low, "dbi") {
		add = 0
	}
	num := strings.TrimSpace(strings.NewReplacer("dbi", " ", "dbd", " ", "(", " ", ")", " ").Replace(low))
	v, err := strconv.ParseFloat(num, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("the gain %q is not a number", s)
	}
	return v + add, nil
}

// parseNSMA reads the format of the recommendation NSMA WG16.99.050, which is also TIA-804-B. Angles of the elevation cut are
// positive upward. If the file has more than one frequency or polarization, the first horizontal and the first vertical cut with
// equal polarizations count.
func parseNSMA(text string) (*Pattern, error) {
	p := &Pattern{Peak: math.NaN()}
	gainUnit, cutUnit := "DBI", "DBR"
	number := func(s string) (float64, error) {
		s, _, _ = strings.Cut(s, ",") // a tolerance can follow
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("%q is not a number", s)
		}
		return v, nil
	}
	cuts := map[string]*cut{}
	var now *cut
	name := ""
	s := bufio.NewScanner(strings.NewReader(text))
	for n := 1; s.Scan(); n++ {
		line := strings.TrimSpace(s.Text())
		if tag, v, ok := strings.Cut(line, ":,"); ok {
			v = strings.TrimSpace(v)
			var err error
			switch strings.ToUpper(tag) {
			case "MODNUM":
				p.Name = v
			case "GUNITS":
				gainUnit, cutUnit, _ = strings.Cut(strings.ToUpper(v), "/")
			case "MDGAIN":
				p.Peak, err = number(v)
			case "LWGAIN", "HGGAIN": // only if there is no gain for the middle of the band
				if math.IsNaN(p.Peak) {
					p.Peak, err = number(v)
				}
			case "PATCUT":
				name, now = strings.ToUpper(v), nil
			case "POLARI":
				test, source, _ := strings.Cut(strings.ToUpper(v), "/")
				if old := cuts[name]; test == source && (old == nil || len(old.at) == 0) {
					now = &cut{}
					cuts[name] = now
				} else {
					now = nil
				}
			}
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
			continue
		}
		if now == nil || line == "" {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) < 2 {
			return nil, fmt.Errorf("line %d: expected an angle and a value", n)
		}
		a, e1 := number(f[0])
		v, e2 := number(f[1])
		if err := errors.Join(e1, e2); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if cutUnit == "LIN" { // part of the largest field strength
			v = 20 * math.Log10(math.Max(v, 1e-5))
		}
		if err := now.add(a, -v); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if math.IsNaN(p.Peak) {
		return nil, errors.New("the file has no gain")
	}
	pick := func(names ...string) *cut {
		for _, x := range names {
			if c := cuts[x]; c != nil {
				return c
			}
		}
		return &cut{}
	}
	h, v := pick("H", "AZ"), pick("V", "EL")
	for i, a := range v.at { // to the direction of this package: positive downward
		v.at[i] = math.Mod(360-a, 360)
	}
	if cutUnit != "DBR" && cutUnit != "LIN" { // absolute values: the largest one is the gain
		for _, c := range []*cut{h, v} {
			low := math.Inf(1)
			for _, x := range c.loss {
				low = math.Min(low, x)
			}
			for i := range c.loss {
				c.loss[i] -= low
			}
		}
	}
	if gainUnit == "DBD" {
		p.Peak += dipole
	}
	return p.finish(h, v)
}

// Shapes are typical antennas for plans without a file. The sectors have the parabolic pattern of 3GPP TR 36.814. The beam width
// of the omnidirectional antennas follows from their gain: G = 101 / (w - 0.0027 w^2).
var Shapes = []Sector{
	{Peak: 16, AzWidth: 120, ElWidth: 7},
	{Peak: 17, AzWidth: 90, ElWidth: 7},
	{Peak: 18, AzWidth: 60, ElWidth: 7},
	{Peak: 16, AzWidth: 30, ElWidth: 30},
	{Peak: 9, AzWidth: 65, ElWidth: 65},
	{Peak: 3, AzWidth: 360, ElWidth: 60.5},
	{Peak: 6, AzWidth: 360, ElWidth: 27},
	{Peak: 9, AzWidth: 360, ElWidth: 13},
	{Peak: 12, AzWidth: 360, ElWidth: 6.5},
	// Yagi antennas with horizontal elements, G = 27000 / (az el). With vertical elements, use a skew of 90 degrees.
	{Peak: 7, AzWidth: 62, ElWidth: 87, Name: "Yagi 7 dBi"},
	{Peak: 10, AzWidth: 48, ElWidth: 56, Name: "Yagi 10 dBi"},
	{Peak: 14, AzWidth: 31, ElWidth: 35, Name: "Yagi 14 dBi"},
}

// Typical returns the patterns of all typical antennas.
func Typical() (o []*Pattern) {
	for _, s := range Shapes {
		o = append(o, s.Pattern(s.String()))
	}
	return append(o, rod("Vertical dipole", dipole), rod("Ground plane", 1.5), &Pattern{Name: "Isotropic"})
}

func (a Sector) String() string {
	switch {
	case a.Name != "":
		return a.Name
	case a.AzWidth >= 360:
		return fmt.Sprintf("Omni %.3g dBi", a.Peak)
	case a.AzWidth == a.ElWidth && a.AzWidth < 50:
		return fmt.Sprintf("Horn %g°", a.AzWidth)
	case a.AzWidth == a.ElWidth:
		return fmt.Sprintf("Panel %g°", a.AzWidth)
	}
	return fmt.Sprintf("Sector %g°", a.AzWidth)
}
