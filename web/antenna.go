package web

import (
	"context"
	"errors"
	"math"

	"github.com/consi/clearhop/link"
)

const cutStep = .2 // dB for one unit of a cut

// antenna is a pattern for the browser and back. The cuts have one byte for each degree: the loss in steps of 0.2 dB. The graphics
// processor uses the same bytes, so the map and the calculation agree.
type antenna struct {
	Name      string  `json:"name,omitempty"`
	Peak      float64 `json:"peak"`      // dBi
	Width     int     `json:"width"`     // 3 dB width in degrees, 360 = all directions
	Elevation int     `json:"elevation"` // 3 dB width in degrees
	H         []byte  `json:"h"`         // positive to the right
	V         []byte  `json:"v"`         // positive downward
}

func newAntenna(p *link.Pattern) antenna {
	a := antenna{Name: p.Name, Peak: round(p.Peak, 2)}
	pack := func(c *[360]float64, front bool) (b []byte, width int) {
		for i, v := range c {
			b = append(b, byte(math.Max(0, math.Min(255, math.Round(v/cutStep)))))
			if v <= 3.01 && (!front || i <= 90 || i >= 270) {
				width++
			}
		}
		return
	}
	a.H, a.Width = pack(&p.H, false)
	a.V, a.Elevation = pack(&p.V, true)
	return a
}

func (a *antenna) pattern(peak float64) *link.Pattern {
	p := &link.Pattern{Name: a.Name, Peak: peak}
	for i := range 360 {
		p.H[i], p.V[i] = float64(a.H[i])*cutStep, float64(a.V[i])*cutStep
	}
	return p
}

func typicalAntennas() (o []antenna) {
	for _, p := range link.Typical() {
		o = append(o, newAntenna(p))
	}
	return
}

// readAntenna reads the file of a manufacturer.
func readAntenna(_ context.Context, q struct {
	Text string `json:"text"`
	Name string `json:"name"` // of the file
}) (*antenna, error) {
	if len(q.Text) > 200<<10 {
		return nil, errors.New("the file is too large for an antenna")
	}
	p, err := link.ParsePattern(q.Text)
	if err != nil {
		return nil, err
	}
	if p.Name == "" {
		p.Name = q.Name
	}
	a := newAntenna(p)
	return &a, nil
}
