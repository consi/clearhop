package ridgeline

import (
	"errors"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// A sketch must have the exact values of a cell near the point, with and without the caches.
func TestSketch(t *testing.T) {
	for _, mb := range []int{0, -1} {
		st := testStore(t, Options{CacheMB: mb})
		a, b := st.Cursor(), st.Cursor()
		defer a.Close()
		defer b.Close()
		rnd := rand.New(rand.NewSource(1))
		objects := 0
		for range 3000 {
			p := Point{math.Round(testArea.MinE + rnd.Float64()*(testArea.MaxE-testArea.MinE)), math.Round(testArea.MinN + rnd.Float64()*(testArea.MaxN-testArea.MinN))}
			s, err := a.Sketch(p)
			if err != nil {
				t.Fatal(err)
			}
			// the tile starts at its north-west cell, so the row counts from there
			north := float64((int(p.N)>>14+1)*TileSize - 1)
			q := Point{math.Floor(p.E/SketchStep)*SketchStep + SketchStep/2, north - math.Floor((north-p.N)/SketchStep)*SketchStep - SketchStep/2}
			w, err := b.At(q)
			if err != nil {
				t.Fatal(err)
			}
			if s.Kind != w.Kind || math.Abs(s.Terrain-w.Terrain) > 1e-9 || math.Abs(s.Surface-w.Surface) > 1e-9 || math.Abs(s.Object-w.Object) > 1e-9 {
				t.Fatalf("%v: %+v, not %+v", p, s.Sample, w)
			}
			if v, err := a.At(q); err != nil || v != w { // a sketch does not decode all cells of its block
				t.Fatalf("%v after a sketch: %+v %v, not %+v", q, v, err, w)
			}
			class, err := b.BandAt(LandCover, q)
			if errors.Is(err, ErrNoData) || !w.HasData() {
				class = -1
			} else if err != nil {
				t.Fatal(err)
			}
			if s.Class != class {
				t.Fatalf("%v: class %d, not %d", p, s.Class, class)
			}
			if s.Object > 0 {
				objects++
				if d, err := b.Density(q); err == nil && math.Abs(d-s.Density) > .003 {
					t.Fatalf("%v: density %g, not %g", p, s.Density, d)
				}
			}
		}
		if objects == 0 {
			t.Error("no objects")
		}
	}
}

// A cursor remembers the tiles that do not exist, but only until Refresh.
func TestNewTile(t *testing.T) {
	st := testStore(t, Options{})
	id := (TileID{int(testArea.MinE) >> 14, int(testArea.MinN) >> 14})
	old := id.Path(st.Dir())
	d, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := s.Cursor()
	defer c.Close()
	p := Point{testArea.MinE + 100, testArea.MinN + 100}
	for range 2 {
		if v, err := c.At(p); err != nil || v.HasData() {
			t.Fatal(v, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(id.Path(dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(id.Path(dir), d, 0o644); err != nil {
		t.Fatal(err)
	}
	s.Refresh()
	if v, err := c.At(p); err != nil || !v.HasData() {
		t.Error("the cursor does not find the new tile", v, err)
	}
}
