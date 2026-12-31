package link

import (
	"context"
	"math"
	"testing"

	"github.com/consi/clearhop/propagation"
	"github.com/consi/clearhop/ridgeline"
)

// These tests compare the fast methods with exact profiles, on objects that make a large difference between them.

// objects is flat ground at 100 m with objects. The function gives their heights in cm at a column and a row.
type objects func(x, y int) int32

func (f objects) Rows(_ context.Context, y0, y1 int, t, o []int32) error {
	for i := range t {
		t[i], o[i] = 10000, f(i%ridgeline.TileSize, y0+i/ridgeline.TileSize)
	}
	return nil
}

// forest makes a store in which all objects are trees.
func forest(t *testing.T, f objects) *ridgeline.Store {
	const blocks = ridgeline.TileSize / ridgeline.BlockSize
	band := func(tag string, codec ridgeline.BandCodec, v int32) ridgeline.Section {
		s, err := ridgeline.EncodeBand(tag, "", codec, 8, blocks*blocks, func(_ int, d []int32) {
			for i := range d {
				d[i] = v
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	return rasterStore(t, f, band(ridgeline.LandCover, ridgeline.Classes, int32(ridgeline.ClassForest)), band(ridgeline.TreeDensity, ridgeline.Levels, 6))
}

// reliefOf makes the relief of the test tile, with the units of an overview.
func reliefOf(t *testing.T, st *ridgeline.Store) func(ridgeline.TileID) (*ridgeline.Relief, bool) {
	t.Helper()
	const n, side = ridgeline.ReliefSize, ridgeline.BlockSize / ridgeline.ReliefStep
	r := &ridgeline.Relief{Terrain: make([]int16, n*n), Solid: make([]uint8, n*n), Crown: make([]uint8, n*n), Trees: make([]uint8, n*n)}
	b, c := tile.Bounds(), st.Cursor()
	defer c.Close()
	for q, err := range c.Blocks(t.Context(), b) {
		if err != nil {
			t.Fatal(err)
		}
		cells, err := c.Relief(q)
		if err != nil {
			t.Fatal(err)
		}
		x, y := int(q.E-b.MinE)/ridgeline.ReliefStep, int(b.MaxN-q.N)/ridgeline.ReliefStep
		for i, v := range cells {
			k := (y+i/side)*n + x + i%side
			r.Terrain[k], r.Trees[k] = int16(v.Terrain/ridgeline.ReliefUnit), uint8(v.Trees*100+.5)
			r.Solid[k], r.Crown[k] = uint8((v.Solid+ridgeline.ReliefTopUnit/2)/ridgeline.ReliefTopUnit), uint8((v.Crown+ridgeline.ReliefTopUnit/2)/ridgeline.ReliefTopUnit)
		}
	}
	return func(id ridgeline.TileID) (*ridgeline.Relief, bool) {
		if id != tile {
			return nil, true
		}
		return r, true
	}
}

// power calculates one place of a map, or an exact one without a relief.
func power(t *testing.T, st *ridgeline.Store, tx Site, p ridgeline.Point, rx float64, a Area) float64 {
	t.Helper()
	a.Center, a.Radius, a.Step, a.Receiver = tx.Point, 1e5, 100, Site{Height: rx}
	if a.Relief == nil {
		a.Samples = 1e6
	}
	w := worker{engine: newEngine(st.Cursor(), Radio{GHz: 5.8, Climate: climate(), Radius: 8500}), tx: tx, a: a}
	defer w.c.Close()
	v, _, err := w.received(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A thin wall across the path has its complete height in the relief, also at 45 degrees.
func TestReliefWall(t *testing.T) {
	t.Parallel()
	st := testStore(t) // a wall of 30 m at the column 8000
	f := reliefOf(t, st)
	for _, d := range []float64{2400, 4000, 6000, 9000} {
		for _, h := range []float64{10, 20, 25} {
			for _, dy := range []float64{0, d} {
				if dy > 6000 {
					continue
				}
				tx, p := Site{Point: at(8002-d/2, 7000-dy/2), Height: h}, at(8002+d/2, 7000+dy/2)
				exact := power(t, st, tx, p, h, Area{})
				for _, rough := range []bool{false, true} {
					if v := power(t, st, tx, p, h, Area{Relief: f, Rough: rough, Samples: 800}); math.Abs(v-exact) > 3 {
						t.Errorf("%.0f m, height %g m, %.0f m to the side, rough %v: %.1f dBm, exact %.1f", d, h, dy, rough, v, exact)
					}
				}
			}
		}
	}
}

// In a rough map, a client in the woods has trees directly at its antenna.
func TestRoughForest(t *testing.T) {
	t.Parallel()
	st := forest(t, func(x, _ int) int32 {
		if x >= 8000 && x < 11000 {
			return 2000
		}
		return 0
	})
	f := reliefOf(t, st)
	tx, sum, n := Site{Point: at(5000, 5000), Height: 30}, 0., 0.
	for x := 8300.; x < 10700; x += 75 {
		p := at(x, 6000)
		sum += power(t, st, tx, p, 10, Area{Relief: f, Rough: true, Samples: 800}) - power(t, st, tx, p, 10, Area{})
		n++
	}
	if m := sum / n; math.Abs(m) > 2 {
		t.Errorf("clients in the woods have %+.1f dB in a rough map", m)
	}
}

// In flat land with houses, the last map has the same places with a signal as exact profiles.
func TestVillage(t *testing.T) {
	t.Parallel()
	st := rasterStore(t, objects(func(x, y int) int32 {
		h := uint32(x/64)*73856093 ^ uint32(y/64)*19349663
		h ^= h >> 13
		h *= 0x5bd1e995
		h ^= h >> 15
		if a, b := int(h>>8%50), int(h>>16%50); h%4 == 0 && x%64 >= a && x%64 < a+10 && y%64 >= b && y%64 < b+10 {
			return 1500
		}
		return 0
	}))
	tx := Site{Point: at(8000, 8000), Height: 30}
	a := Area{Center: tx.Point, Radius: 5000, Step: 250, Receiver: Site{Height: 10}, Samples: 2000, Relief: reliefOf(t, st)}
	rows := func(a Area) (o []float64) {
		for row, err := range Cover(t.Context(), st, tx, Radio{GHz: 5.8, MHz: 1, Climate: climate()}, a) {
			if err != nil {
				t.Fatal(err)
			}
			for i, v := range row.Received {
				if d := math.Hypot(float64(row.East+i), float64(row.North)) * a.Step; d >= 2000 {
					o = append(o, float64(v))
				}
			}
		}
		return o
	}
	fast := rows(a)
	a.Relief, a.Samples = nil, 100000
	exact := rows(a)
	n, sum, on, right := 0., 0., 0., 0.
	for i, v := range fast {
		if math.IsNaN(v) || math.IsNaN(exact[i]) {
			continue
		}
		n++
		sum += v - exact[i]
		if v > -126 {
			on++
		}
		if exact[i] > -126 {
			right++
		}
	}
	if math.Abs(sum/n) > 1 || math.Abs(on-right)/n > .03 {
		t.Errorf("%g places: %+.1f dB, covered %.1f %%, exact %.1f %%", n, sum/n, 100*on/n, 100*right/n)
	}
}

// Some trees at a site must not make another wood on the path cheap, so a higher antenna has never much more loss.
func TestTreesAtSite(t *testing.T) {
	t.Parallel()
	scene := func(site bool) *ridgeline.Store {
		return forest(t, func(x, _ int) int32 {
			switch {
			case site && x >= 1001 && x < 1009:
				return 2000
			case x >= 5450 && x < 5970:
				return 2500
			}
			return 0
		})
	}
	trees, bare := scene(true), scene(false)
	excess := func(st *ridgeline.Store, h, ghz float64, back bool) float64 {
		c := st.Cursor()
		defer c.Close()
		a, b := Site{Point: at(1000, 5000), Height: h}, Site{Point: at(6000, 5000), Height: 10}
		if back {
			a, b = b, a
		}
		v, err := Evaluate(t.Context(), c, a, b, Radio{GHz: ghz, Threshold: -90, Climate: climate()})
		if err != nil {
			t.Fatal(err)
		}
		return v.Loss.Total() - v.Loss.FreeSpace
	}
	for _, ghz := range []float64{.145, .87, 5.8} {
		for _, back := range []bool{false, true} {
			last := math.Inf(1)
			for _, h := range []float64{10, 15, 18, 19, 20, 20.5, 21, 22, 25} {
				v, without := excess(trees, h, ghz, back), excess(bare, h, ghz, back)
				if v > last+1 {
					t.Errorf("%g GHz, back %v: %.1f dB at %g m, but %.1f dB with a lower antenna", ghz, back, v, h, last)
				}
				if v < without-1 {
					t.Errorf("%g GHz, back %v, %g m: %.1f dB, and %.1f dB without the trees at the site", ghz, back, h, v, without)
				}
				if ghz < 1 && v > without+5 {
					t.Errorf("%g GHz, back %v, %g m: %.1f dB, but only %.1f dB without 8 m of trees", ghz, back, h, v, without)
				}
				last = v
			}
		}
	}
}

// No place has a signal that is better than on a free path.
func TestFreeRange(t *testing.T) {
	t.Parallel()
	st := testStore(t)
	r := Radio{GHz: 5.8, MHz: 1, Climate: climate()}
	for row, err := range Cover(t.Context(), st, Site{Point: at(5000, 8000), Height: 30}, r, Area{Center: at(5000, 8000), Radius: 5000, Step: 250, Receiver: Site{Height: 10}, Relief: reliefOf(t, st)}) {
		if err != nil {
			t.Fatal(err)
		}
		for i, v := range row.Received {
			km := math.Hypot(float64(row.East+i), float64(row.North)) * .25
			if best := -propagation.FreeSpace(km, r.GHz); km > .5 && float64(v) > best+.1 {
				t.Fatalf("%.2f km: %.1f dBm, on a free path %.1f", km, v, best)
			}
		}
	}
}

// A map looks for trees only if they can change the loss. The sum must be the same.
func TestTotal(t *testing.T) {
	t.Parallel()
	st := forest(t, func(x, y int) int32 {
		if h := x/90*7 + y/70*13; h%5 == 0 {
			return int32(500 + h%4*500)
		}
		return 0
	})
	c, scans := st.Cursor(), 0
	defer c.Close()
	for _, ghz := range []float64{.145, 5.8} {
		for _, model := range []Model{Budget, P1812, P2001} {
			for _, trees := range []Trees{RealTrees, SolidTrees, NoTrees} {
				r := Radio{GHz: ghz, Climate: climate(), Radius: 8500, Model: model, Trees: trees}
				all, quick := newEngine(c, r), newEngine(c, r)
				quick.total = true
				for i := range 60 {
					p, err := c.AppendProfile(t.Context(), nil, at(3000, 5000), at(3500+float64(i)*37, 4000+float64(i*i%50)*60), 2)
					if err != nil {
						t.Fatal(err)
					}
					h := 5 + float64(i%6)*12
					v, e1 := all.loss(t.Context(), p, h, 10, 0, 0)
					w, e2 := quick.loss(t.Context(), p, h, 10, 0, 0)
					if e1 != nil || e2 != nil || v.Total() != w.Total() {
						t.Fatalf("%g GHz, %v, trees %d, path %d: %g dB, in a map %g dB (%v, %v)", ghz, model, trees, i, v.Total(), w.Total(), e1, e2)
					}
					if v.Foliage > 0 {
						scans++
					}
				}
			}
		}
	}
	if scans == 0 {
		t.Error("no path goes through the trees")
	}
}

// A path from the relief makes no garbage, because a map of 50 km has more than 100 million samples.
func TestReliefAllocs(t *testing.T) {
	st := testStore(t)
	w := worker{engine: newEngine(st.Cursor(), Radio{GHz: 5.8, Climate: climate(), Radius: 8500}), tx: Site{Point: at(2000, 7000), Height: 30}, a: Area{Center: at(2000, 7000), Radius: 1e5, Receiver: Site{Height: 10}, Relief: reliefOf(t, st)}}
	defer w.c.Close()
	for _, rough := range []bool{false, true} {
		w.a.Rough = rough
		for _, p := range []ridgeline.Point{at(7000, 7000), at(12000, 7000)} {
			if n := testing.AllocsPerRun(20, func() {
				if _, _, err := w.received(t.Context(), p); err != nil {
					t.Fatal(err)
				}
			}); n > 2 {
				t.Errorf("rough %v: a path to %v makes %g objects", rough, p, n)
			}
		}
	}
}
