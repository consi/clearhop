package ridgeline

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

// ClimateFile is the name of the climate file in a store.
const ClimateFile = "climate.lpb"

var climateSections = []string{"CLIM"}

// Names of the climate fields that a budget needs. FORMAT.md has the names of all fields.
const (
	Rain001 = "rain001" // rain rate exceeded for 0.01 % of the average year, mm/h
	DN65    = "dn65"    // refractivity gradient in the lowest 65 m, not exceeded for 1 % of the year, N/km
	DN50    = "dn50"    // median refractivity gradient in the lowest 1 km, N/km
)

// Field is one climate value on the grid of a [Climate].
type Field struct {
	Name   string
	Unit   string
	Origin string    // where the values come from
	Scale  int       // the file stores the value multiplied by Scale, as an integer
	Values []float64 // rows from north to south, columns from west to east
}

// Climate is a set of climate fields on one grid of latitude and longitude. It does not change after [ParseClimate], so all
// goroutines can use it.
type Climate struct {
	North, West, Step float64 // degrees; the position of the first value and the distance between values
	W, H              int
	Fields            []Field
}

// At returns the value of a field by bilinear interpolation. Outside the grid, it uses the nearest value. The result is false
// if the file does not have the field.
func (c *Climate) At(field string, p Point) (float64, bool) {
	v, x, y := c.find(field, p)
	if v == nil {
		return 0, false
	}
	i0, j0 := int(x), int(y)
	i1, j1 := min(i0+1, c.W-1), min(j0+1, c.H-1)
	x -= float64(i0)
	y -= float64(j0)
	return (v[j0*c.W+i0]*(1-x)+v[j0*c.W+i1]*x)*(1-y) + (v[j1*c.W+i0]*(1-x)+v[j1*c.W+i1]*x)*y, true
}

// Nearest returns the value of the nearest grid point. Use it for fields with class numbers.
func (c *Climate) Nearest(field string, p Point) (float64, bool) {
	v, x, y := c.find(field, p)
	if v == nil {
		return 0, false
	}
	return v[int(y+.5)*c.W+int(x+.5)], true
}

// find returns the values of a field and the position of p on the grid.
func (c *Climate) find(field string, p Point) (v []float64, x, y float64) {
	for i := range c.Fields {
		if c.Fields[i].Name == field {
			lat, lon := p.LatLon()
			x = math.Max(0, math.Min(float64(c.W-1), (lon-c.West)/c.Step))
			y = math.Max(0, math.Min(float64(c.H-1), (c.North-lat)/c.Step))
			return c.Fields[i].Values, x, y
		}
	}
	return nil, 0, 0
}

const microdegrees = 1e6

// ParseClimate reads a climate file.
func ParseClimate(d []byte) (c *Climate, err error) {
	defer guard(&err, "climate")
	_, sec, _, err := parseContainer(d, climateSections, true)
	if err != nil {
		return nil, err
	}
	o, err := inflate(sec["CLIM"])
	if err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	deg := func(i int) float64 { return float64(int32(le.Uint32(o[i:]))) / microdegrees }
	c = &Climate{North: deg(0), West: deg(4), Step: deg(8), W: int(le.Uint16(o[12:])), H: int(le.Uint16(o[14:]))}
	n := int(o[16])
	o = o[17:]
	if c.W < 1 || c.H < 1 || !(c.Step > 0) || c.W*c.H > len(o) {
		return nil, corrupt("climate grid of %d x %d", c.W, c.H)
	}
	uv := func() int { x, q := binary.Uvarint(o); o = o[q:]; return int(x) }
	text := func() string { q := uv(); s := string(o[:q]); o = o[q:]; return s }
	for range n {
		f := Field{Name: text(), Unit: text(), Origin: text(), Scale: uv(), Values: make([]float64, c.W*c.H)}
		if f.Scale < 1 {
			return nil, corrupt("climate field %s has no scale", f.Name)
		}
		v := make([]int32, c.W*c.H)
		for i := range v {
			v[i] = rans.Unzigzag(uint32(uv()))
			if i%c.W > 0 {
				v[i] += v[i-1]
			} else if i > 0 {
				v[i] += v[i-c.W]
			}
			f.Values[i] = float64(v[i]) / float64(f.Scale)
		}
		c.Fields = append(c.Fields, f)
	}
	return c, nil
}

// Bytes returns the climate file. The values are rounded to the scale of their field.
func (c *Climate) Bytes() ([]byte, error) {
	if c.W < 1 || c.H < 1 || c.W > math.MaxUint16 || c.H > math.MaxUint16 || len(c.Fields) > 255 {
		return nil, errors.New("ridgeline: climate grid has a bad size")
	}
	le := binary.LittleEndian
	var o []byte
	for _, v := range []float64{c.North, c.West, c.Step} {
		o = le.AppendUint32(o, uint32(int32(math.Round(v*microdegrees))))
	}
	o = le.AppendUint16(o, uint16(c.W))
	o = le.AppendUint16(o, uint16(c.H))
	o = append(o, byte(len(c.Fields)))
	for _, f := range c.Fields {
		if len(f.Values) != c.W*c.H || f.Scale < 1 {
			return nil, errors.New("ridgeline: climate field " + f.Name + " does not agree with the grid")
		}
		for _, s := range []string{f.Name, f.Unit, f.Origin} {
			o = append(binary.AppendUvarint(o, uint64(len(s))), s...)
		}
		o = binary.AppendUvarint(o, uint64(f.Scale))
		v := make([]int32, len(f.Values))
		for i, x := range f.Values {
			x = math.Round(x * float64(f.Scale))
			if !(math.Abs(x) < 1<<29) {
				return nil, errors.New("ridgeline: climate field " + f.Name + " has a value that is too large")
			}
			v[i] = int32(x)
			p := int32(0)
			if i%c.W > 0 {
				p = v[i-1]
			} else if i > 0 {
				p = v[i-c.W]
			}
			o = binary.AppendUvarint(o, uint64(rans.Zigzag(v[i]-p)))
		}
	}
	return buildContainer(header{}, []Section{{"CLIM", deflated(o)}}), nil
}

// Climate returns the climate of the store, or ErrNoData if the store does not have it.
func (s *Store) Climate() (*Climate, error) {
	return sideFile(s, &s.climate, ClimateFile, ParseClimate)
}

// Borders returns the boundaries of the store, or ErrNoData if the store does not have them.
func (s *Store) Borders() (*Borders, error) {
	return sideFile(s, &s.borders, BordersFile, ParseBorders)
}

// sideFile reads a file that is not a tile, one time, and keeps the result until Refresh.
func sideFile[T any](s *Store, keep **T, name string, parse func([]byte) (*T, error)) (*T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	if *keep == nil {
		d, err := os.ReadFile(filepath.Join(s.dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNoData
		}
		if err != nil {
			return nil, err
		}
		v, err := parse(d)
		if err != nil {
			return nil, err
		}
		*keep = v
	}
	return *keep, nil
}
