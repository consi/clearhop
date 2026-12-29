package ridgeline

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
)

func climateFile(t testing.TB) []byte {
	c := Climate{North: 55, West: 14, Step: .5, W: 21, H: 13}
	for _, f := range []Field{{Name: Rain001, Unit: "mm/h", Origin: "test", Scale: 100}, {Name: DN65, Unit: "N/km", Scale: 10}, {Name: "tropo", Scale: 1}} {
		for i := range c.W * c.H {
			x, y := float64(i%c.W), float64(i/c.W)
			f.Values = append(f.Values, map[string]float64{Rain001: 25 + x/4 + y/8, DN65: -160 - x, "tropo": 5 + math.Floor(x/10)}[f.Name])
		}
		c.Fields = append(c.Fields, f)
	}
	d, err := c.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestClimate(t *testing.T) {
	d := climateFile(t)
	c, err := ParseClimate(d)
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := c.Nearest("tropo", FromLatLon(52, 18.74)); a != 5 {
		t.Error("nearest value:", a)
	}
	for name, want := range map[string]float64{Rain001: 25 + 10.5/4 + 6./8, DN65: -170.5} {
		if v, ok := c.At(name, FromLatLon(52, 19.25)); !ok || math.Abs(v-want) > .06 {
			t.Errorf("%s: got %g, want %g", name, v, want)
		}
	}
	if _, ok := c.At("snow", Point{500000, 500000}); ok {
		t.Error("a field that does not exist has a value")
	}
	for _, p := range []Point{{0, 0}, {1e6, 1e6}} { // outside the grid
		if v, _ := c.At(Rain001, p); v < 20 || v > 40 {
			t.Error(p, v)
		}
	}
	b, err := c.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if q, err := ParseClimate(b); err != nil || q.Fields[1].Values[77] != c.Fields[1].Values[77] || q.Step != c.Step {
		t.Fatal("round trip:", err)
	}
	c.Fields[0].Values = c.Fields[0].Values[1:]
	if _, err := c.Bytes(); err == nil {
		t.Error("no error for a field with a wrong size")
	}
}

func TestStoreClimate(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Climate(); !errors.Is(err, ErrNoData) {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(filepath.Join(dir, ClimateFile), climateFile(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Climate(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := s.Climate(); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func FuzzParseClimate(f *testing.F) {
	c, err := ParseClimate(climateFile(f))
	if err != nil {
		f.Fatal(err)
	}
	c.W, c.H = 3, 2
	for i := range c.Fields {
		c.Fields[i].Values = c.Fields[i].Values[:6]
	}
	d, _ := c.Bytes()
	raw, _ := inflate(d[headerFixed+16:])
	f.Add(raw)
	f.Fuzz(func(t *testing.T, raw []byte) {
		c, err := ParseClimate(buildContainer(header{}, []Section{{"CLIM", deflated(raw)}}))
		if err != nil {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatal(err)
			}
			return
		}
		c.At(Rain001, Point{500000, 500000})
	})
}
