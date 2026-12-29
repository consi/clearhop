package ridgeline

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func bordersFile(t testing.TB) []byte {
	d, err := os.ReadFile("poland/borders.lpb")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestArcsAreConsistent(t *testing.T) {
	m, err := ParseBorders(bordersFile(t))
	if err != nil {
		t.Fatal(err)
	}
	n := map[Rank]int{}
	for a := range m.Arcs(Bounds{MaxE: 1e6, MaxN: 1e6}, District, 8) {
		n[a.Rank]++
		if a.Left == nil && a.Right == nil || a.Rank == Country != (a.Left == nil || a.Right == nil) {
			t.Fatalf("arc of rank %d between %v and %v", a.Rank, a.Left, a.Right)
		}
	}
	if n[Country] == 0 || n[Voivodeship] == 0 || n[County] == 0 {
		t.Fatal(n)
	}
	if len(m.Names()) != 396 || len(m.Units()) != 3227 {
		t.Fatal(len(m.Names()), len(m.Units()))
	}
}

// A square town in a rural municipality, and a second municipality in the east. The town is also an inner ring of the first unit.
func TestEncodeBorders(t *testing.T) {
	ring := func(p ...float64) (o []Point) {
		for i := 0; i < len(p); i += 2 {
			o = append(o, Point{500000 + p[i], 400000 + p[i+1]})
		}
		return append(o, o[0])
	}
	reverse := func(r []Point) []Point { r = slices.Clone(r); slices.Reverse(r); return r }
	town := ring(2000, 2000, 2000, 4000, 4000, 4000, 4000, 2000) // clockwise
	units := []Unit{{"140402_2", "Rural"}, {"140402_4", "Town"}, {"140501_2", "East"}}
	d, err := EncodeBorders(units, []Name{{"14", "Voivodeship"}}, [][][]Point{
		{ring(0, 0, 0, 9000, 8000, 9000, 8000, 5000, 8000, 0), reverse(town)}, {town}, {ring(8000, 0, 8000, 5000, 8000, 9000, 15000, 9000, 15000, 0)}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseBorders(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		x, y float64
		name string
	}{{1000, 1000, "Rural"}, {3000, 3000, "Town"}, {5000, 3000, "Rural"}, {9000, 8000, "East"}, {16000, 3000, ""}, {-10, 3000, ""}} {
		u, name := m.At(Point{500000 + c.x, 400000 + c.y}), ""
		if u != nil {
			name = u.Name
		}
		if name != c.name {
			t.Errorf("(%g, %g): got %q, want %q", c.x, c.y, name, c.name)
		}
	}
	n := map[Rank]int{}
	for a := range m.Arcs(Bounds{MaxE: 1e6, MaxN: 1e6}, District, 22) {
		n[a.Rank]++
	}
	if n[Country] != 2 || n[County] != 1 || n[City] != 1 || len(n) != 3 {
		t.Error("arcs by rank:", n)
	}
	if _, err := EncodeBorders(units, nil, nil); err == nil {
		t.Error("no error without polygons")
	}
}

func TestStoreBorders(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Borders(); !errors.Is(err, ErrNoData) {
		t.Fatal(err)
	}
	d := bordersFile(t)
	if err := WriteFileAtomic(filepath.Join(dir, BordersFile), d); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Borders(); err != nil || m.At(FromLatLon(52.4294, 19.4619)).Name == "" {
		t.Fatal(err)
	}
	if _, err := parseTile(d, true); !errors.Is(err, ErrVersion) {
		t.Fatalf("a tile reader must refuse a boundary file: %v", err)
	}
}

func FuzzParseBorders(f *testing.F) {
	d := bordersFile(f)
	f.Add(uint32(100), []byte{1})
	f.Add(uint32(40000), []byte{255, 0, 255})
	f.Fuzz(func(t *testing.T, at uint32, p []byte) {
		b := append([]byte{}, d...)
		copy(b[int(at)%len(b):], p)
		reseal(b)
		m, err := ParseBorders(b)
		if err != nil {
			if !errors.Is(err, ErrCorrupt) && !errors.Is(err, ErrVersion) {
				t.Fatal(err)
			}
		} else {
			m.At(Point{500000, 500000})
		}
	})
}
