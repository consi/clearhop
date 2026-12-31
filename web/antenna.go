package web

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"

	"github.com/consi/clearhop/link"
)

// cut has the loss in dB for each degree. In a message it is base64 with 360 numbers of 16 bits in steps of 0.01 dB. Larger steps
// would be visible as steps in the edges of a coverage.
type cut []float64

const (
	cutStep    = .01
	oldCutStep = .2 // browsers can have antennas of versions before 0.0.5, with one byte for each degree
)

func (c cut) MarshalText() ([]byte, error) {
	var b []byte
	for _, v := range c {
		b = binary.LittleEndian.AppendUint16(b, uint16(math.Max(0, math.Min(math.MaxUint16, math.Round(v/cutStep)))))
	}
	return base64.StdEncoding.AppendEncode(nil, b), nil
}

func (c *cut) UnmarshalText(t []byte) error {
	b, err := base64.StdEncoding.AppendDecode(nil, t)
	if err != nil {
		return err
	}
	*c = make(cut, 360)
	for i := range *c {
		switch len(b) {
		case 720:
			(*c)[i] = float64(binary.LittleEndian.Uint16(b[2*i:])) * cutStep
		case 360:
			(*c)[i] = float64(b[i]) * oldCutStep
		default:
			return errors.New("an antenna needs 360 values in each plane")
		}
	}
	return nil
}

// antenna is a pattern for the browser and back. The cuts have one byte for each degree: the loss in steps of 0.2 dB. The graphics
// processor uses the same bytes, so the map and the calculation agree.
type antenna struct {
	Name      string  `json:"name,omitempty"`
	Peak      float64 `json:"peak"`      // dBi
	Width     int     `json:"width"`     // 3 dB width in degrees, 360 = all directions
	Elevation int     `json:"elevation"` // 3 dB width in degrees
	H         cut     `json:"h"`         // positive to the right
	V         cut     `json:"v"`         // positive downward
}

func newAntenna(p *link.Pattern) antenna {
	a := antenna{Name: p.Name, Peak: round(p.Peak, 2)}
	pack := func(c *[360]float64, front bool) (o cut, width int) {
		for i, v := range c {
			o = append(o, v)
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
		p.H[i], p.V[i] = a.H[i], a.V[i]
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
