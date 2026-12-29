package web

import (
	"errors"
	"fmt"
	"image/color"
	"math"
)

// paint selects the colours of a coverage picture. The browser has the same rules in ui/src/map/palette.ts.
type paint struct {
	Mode  string `json:"mode"` // nothing or classes; margin, signal or snr for a smooth scale
	Stops []stop `json:"stops"`
}

// stop is one colour of a smooth scale. The colours between two stops are a mix.
type stop struct {
	At    float64 `json:"at"`    // dB, or dBm for the signal
	Color string  `json:"color"` // #rrggbb
}

const (
	mostStops  = 20
	paintSteps = 254 // of a smooth scale; the index 0 is transparent
	paintAlpha = 160
)

// smooth reports whether the picture has a smooth scale.
func (p *paint) smooth() bool { return p.Mode != "" && p.Mode != "classes" }

func (p *paint) check() error {
	switch p.Mode {
	case "", "classes":
		return nil
	case "margin", "signal", "snr":
	default:
		return fmt.Errorf("unknown scale %q", p.Mode)
	}
	if len(p.Stops) < 2 || len(p.Stops) > mostStops {
		return fmt.Errorf("a scale needs 2 to %d colours", mostStops)
	}
	for i, s := range p.Stops {
		if _, err := s.rgb(); err != nil {
			return err
		}
		if !(math.Abs(s.At) <= 1000) || i > 0 && s.At < p.Stops[i-1].At {
			return errors.New("the values of a scale must go from low to high")
		}
	}
	if low, high := p.limits(); !(high > low) {
		return errors.New("the highest value of a scale must be larger than the lowest one")
	}
	return nil
}

func (p *paint) limits() (low, high float64) { return p.Stops[0].At, p.Stops[len(p.Stops)-1].At }

func (s stop) rgb() (c color.NRGBA, err error) {
	c.A = paintAlpha
	if n, err := fmt.Sscanf(s.Color, "#%02x%02x%02x", &c.R, &c.G, &c.B); n != 3 || err != nil || len(s.Color) != 7 {
		return c, fmt.Errorf("%q is not a colour such as #d0417e", s.Color)
	}
	return c, nil
}

// at returns the colour of a value.
func (p *paint) at(v float64) color.NRGBA {
	n := len(p.Stops)
	k := 1
	for k < n-1 && v >= p.Stops[k].At {
		k++
	}
	a, b := p.Stops[k-1], p.Stops[k]
	x, _ := a.rgb()
	y, _ := b.rgb()
	t := 1.
	if b.At > a.At {
		t = math.Max(0, math.Min(1, (v-a.At)/(b.At-a.At)))
	}
	mix := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*t)) }
	return color.NRGBA{mix(x.R, y.R), mix(x.G, y.G), mix(x.B, y.B), paintAlpha}
}

// index returns the colour of a value in the palette. A value above the scale has the last colour, and one below it has none.
func (p *paint) index(v float64) uint8 {
	low, high := p.limits()
	if !(v >= low) {
		return 0
	}
	return uint8(1 + math.Min(paintSteps, math.Floor((v-low)/(high-low)*paintSteps)))
}

func (p *paint) palette() color.Palette {
	low, high := p.limits()
	o := color.Palette{color.NRGBA{}}
	for i := range paintSteps + 1 {
		o = append(o, p.at(low+(float64(i)+.5)/paintSteps*(high-low)))
	}
	return o
}
