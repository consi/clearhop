package web

import (
	"errors"
	"fmt"
	"math"

	"github.com/consi/clearhop/link"
	"github.com/consi/clearhop/propagation"
	"github.com/consi/clearhop/ridgeline"
)

// climateGrid has climate values for the map. The rows go from north to south, and the places are Step metres apart. The source
// has a value each 8 to 14 km, so a finer grid has no more information.
type climateGrid struct {
	West   float64        `json:"west"`
	North  float64        `json:"north"`
	Step   float64        `json:"step"`
	Width  int            `json:"width"`
	Fields []climateField `json:"fields"`
}
type climateField struct {
	ID     string    `json:"id"`
	Unit   string    `json:"unit"`
	Values []float64 `json:"values"`
}

// climate returns the values that change the result of a link: rain, the curve of the ray, and the layers that cause fading.
func (s *Server) climate() (*climateGrid, error) {
	c, err := s.st.Climate()
	if errors.Is(err, ridgeline.ErrNoData) {
		return nil, fmt.Errorf("%w; run \"clearhop doctor climate\"", link.ErrNoClimate)
	}
	if err != nil {
		return nil, err
	}
	g := &climateGrid{West: 160000, North: 790000, Step: 10000, Width: 72}
	const rows = 67
	for _, f := range []struct {
		id, name, unit string
		digits         int
		value          func(float64) float64
	}{
		{"rain", ridgeline.Rain001, "mm/h", 1, nil},
		{"k", ridgeline.DN50, "", 3, func(v float64) float64 { return propagation.EarthRadius(v) / propagation.EarthRadius(0) }},
		{"fading", ridgeline.DN65, "N/km", 0, math.Abs},
	} {
		o := climateField{ID: f.id, Unit: f.unit}
		for i := range g.Width * rows {
			v, ok := c.At(f.name, ridgeline.Point{E: g.West + float64(i%g.Width)*g.Step, N: g.North - float64(i/g.Width)*g.Step})
			if !ok {
				break
			}
			if f.value != nil {
				v = f.value(v)
			}
			o.Values = append(o.Values, round(v, f.digits))
		}
		if len(o.Values) > 0 {
			g.Fields = append(g.Fields, o)
		}
	}
	return g, nil
}
