package link

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/consi/clearhop/propagation"
	"github.com/consi/clearhop/ridgeline"
)

// plain is flat ground at 100 m with a wall 30 m high in the columns 8000 to 8003.
type plain struct{}

func (plain) Rows(_ context.Context, y0, y1 int, t, o []int32) error {
	for i := range t {
		t[i], o[i] = 10000, 0
		if x := i % ridgeline.TileSize; x >= 8000 && x < 8004 {
			o[i] = 3000
		}
	}
	return nil
}

var tile = ridgeline.TileID{E: 30, N: 32}

// climate has the same values everywhere.
func climate() *ridgeline.Climate {
	c := &ridgeline.Climate{North: 55, West: 14, Step: 11, W: 2, H: 2}
	for name, v := range map[string]float64{"rain001": 27, "dn65": -163, "dndz": -300, "dn50": -39, "dnsup": 60, "dnsub": 20, "rain6h": 35, "rainyear": 580, "rainconv": .25, "isotherm": 2.4, "vapour": 7, "foes01": 9, "foes1": 6, "foes10": 4, "foes50": 2, "tropo": 6} {
		c.Fields = append(c.Fields, ridgeline.Field{Name: name, Scale: 100, Values: []float64{v, v, v, v}})
	}
	return c
}

func testStore(t testing.TB) *ridgeline.Store { return rasterStore(t, plain{}) }

// rasterStore builds one tile. The bands are optional.
func rasterStore(t testing.TB, r ridgeline.Raster, bands ...ridgeline.Section) *ridgeline.Store {
	n := ridgeline.TileSize / 8
	c := make([]uint8, n*n)
	d, _, err := ridgeline.EncodeTile(t.Context(), ridgeline.TileSpec{ID: tile, Sources: []ridgeline.Source{{Kind: ridgeline.LidarEVRF, Year: 2025, StepCM: 100, SigmaTerrain: 3, SigmaSurface: 3}}, CellSource: c}, r)
	if err != nil {
		t.Fatal(err)
	}
	if d, err = ridgeline.ReplaceBands(d, bands...); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := ridgeline.WriteTile(dir, tile, d); err != nil {
		t.Fatal(err)
	}
	st, err := ridgeline.Open(dir, ridgeline.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}
func at(x, y float64) ridgeline.Point {
	b := tile.Bounds()
	return ridgeline.Point{E: b.MinE + x, N: b.MinN + y}
}

func TestLinks(t *testing.T) {
	st := testStore(t)
	c := st.Cursor()
	defer c.Close()
	site := func(x, h float64) Site {
		return Site{Point: at(x, 5000), Height: h, Antenna: Isotropic(38.5), Aimed: true, Power: 20, Feeder: 1}
	}
	r := Radio{GHz: 18, MHz: 28, SNR: 20, Climate: climate()}
	t.Run("clear", func(t *testing.T) {
		v, err := Evaluate(t.Context(), c, site(1000, 40), site(6000, 40), r)
		if err != nil {
			t.Fatal(err)
		}
		if v.Clearance != 1 || v.Loss.Diffraction > .01 || math.Abs(v.Distance-5) > 1e-9 || math.Abs(v.AzimuthAB-90) > 1e-9 || math.Abs(v.AzimuthBA-270) > 1e-9 {
			t.Errorf("%+v", v.AB)
		}
		want := 20 - 1 + 2*38.5 - propagation.FreeSpace(5, 18) - v.Loss.Gas - 1
		if math.Abs(v.AB.Received-want) > .01 || v.AB != v.BA {
			t.Errorf("received %g, want %g", v.AB.Received, want)
		}
		if v.Availability < 99.99 || v.Availability > 100 || v.Unknown != 0 {
			t.Errorf("availability %g", v.Availability)
		}
	})
	t.Run("blocked", func(t *testing.T) {
		v, err := Evaluate(t.Context(), c, site(6000, 10), site(10000, 10), r)
		if err != nil {
			t.Fatal(err)
		}
		if v.Clearance >= 0 || v.Loss.Diffraction < 20 || math.Abs(v.Worst.E-at(8000, 0).E) > 5 {
			t.Errorf("clearance %g, loss %g, worst point %v", v.Clearance, v.Loss.Diffraction, v.Worst.Point)
		}
	})
	t.Run("no data", func(t *testing.T) {
		if _, err := Evaluate(t.Context(), c, site(1000, 10), site(20000, 10), r); err == nil {
			t.Error("no error for a site outside the data")
		}
	})
	t.Run("coverage", func(t *testing.T) {
		tx := Site{Point: at(7000, 5000), Height: 20, Antenna: Sector{Peak: 17, AzWidth: 90, ElWidth: 10}, Azimuth: 90, Power: 30}
		a := Area{Center: tx.Point, Radius: 3000, Step: 100, Receiver: Site{Height: 5}}
		before := runtime.NumGoroutine()
		var mid []float32
		n := 0
		for row, err := range Cover(t.Context(), st, tx, Radio{GHz: 3.5, Threshold: -80, Climate: climate()}, a) {
			if err != nil {
				t.Fatal(err)
			}
			if row.Index != n {
				t.Fatalf("row %d after %d", row.Index, n)
			}
			if n++; row.Index == 30 {
				mid = row.Received
			}
		}
		if n != 61 {
			t.Fatal(n, "rows")
		}
		// east before the wall, east behind the wall, west behind the antenna
		if front, behind, back := mid[39], mid[42], mid[21]; !(front > behind+10 && front > back+20) {
			t.Error(front, behind, back)
		}
		for range Cover(t.Context(), st, tx, Radio{GHz: 3.5, Threshold: -80, Climate: climate()}, a) {
			break
		}
		time.Sleep(10 * time.Millisecond)
		if g := runtime.NumGoroutine(); g > before {
			t.Errorf("%d goroutines, %d before", g, before)
		}
	})
}

// woods is flat ground at 100 m with trees of 20 m in the columns 4000 to 4039 (a belt) and 8000 to 10999 (a forest).
type woods struct{}

func (woods) Rows(_ context.Context, y0, y1 int, t, o []int32) error {
	for i := range t {
		t[i], o[i] = 10000, 0
		if x := i % ridgeline.TileSize; x >= 4000 && x < 4040 || x >= 8000 && x < 11000 {
			o[i] = 2000
		}
	}
	return nil
}

func TestWoods(t *testing.T) {
	t.Parallel()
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
	stores := map[ridgeline.Class]*ridgeline.Store{}
	eval := func(class ridgeline.Class, x0, x1, h float64, r Radio) *Result {
		t.Helper()
		if stores[class] == nil {
			stores[class] = rasterStore(t, woods{}, band(ridgeline.LandCover, ridgeline.Classes, int32(class)), band(ridgeline.TreeDensity, ridgeline.Levels, 7))
		}
		c := stores[class].Cursor()
		defer c.Close()
		site := func(x float64) Site { return Site{Point: at(x, 5000), Height: h, Power: 30} }
		r.Climate, r.Threshold = climate(), -90
		v, err := Evaluate(t.Context(), c, site(x0), site(x1), r)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	low := Radio{GHz: .45, Pol: propagation.Vertical}
	belt := eval(ridgeline.ClassForest, 3700, 4400, 6, low)
	if math.Abs(belt.Loss.Trees-40) > 2 || math.Abs(belt.Loss.Foliage-propagation.Woodland(.45, 40, propagation.Vertical, false)) > 1 {
		t.Errorf("a belt of trees: %+v", belt.Loss)
	}
	if wall := eval(ridgeline.ClassBuilding, 3700, 4400, 6, low); wall.Loss.Foliage != 0 || wall.Loss.Diffraction < belt.Loss.Total()-belt.Loss.FreeSpace+3 {
		t.Errorf("buildings: %+v, trees: %+v", wall.Loss, belt.Loss)
	}
	// 3 km of forest at 5.8 GHz: the wave goes over the trees
	if deep := eval(ridgeline.ClassForest, 7000, 12000, 6, Radio{GHz: 5.8}); deep.Loss.Foliage != 0 || deep.Loss.Diffraction < 15 || deep.Loss.Trees < 2500 {
		t.Errorf("a large forest: %+v", deep.Loss)
	}
	if in := eval(ridgeline.ClassForest, 8500, 10500, 6, low); in.Loss.Foliage > propagation.WoodlandLimit(.45) {
		t.Errorf("a site in the forest: %+v", in.Loss)
	}
	if high := eval(ridgeline.ClassForest, 7000, 12000, 80, Radio{GHz: 5.8}); high.Loss.Trees != 0 || high.Loss.Diffraction > .1 {
		t.Errorf("high above the forest: %+v", high.Loss)
	}
	// the trees as solid objects, and without them
	solid, none := low, low
	solid.Trees, none.Trees = SolidTrees, NoTrees
	hard, open := eval(ridgeline.ClassForest, 3700, 4400, 6, solid), eval(ridgeline.ClassForest, 3700, 4400, 6, none)
	if wall := eval(ridgeline.ClassBuilding, 3700, 4400, 6, low); hard.Loss != wall.Loss || hard.Clearance != belt.Clearance {
		t.Errorf("solid trees: %+v, buildings: %+v", hard.Loss, wall.Loss)
	}
	if open.Loss.Foliage != 0 || open.Loss.Total() >= belt.Loss.Total() || belt.Clearance >= 0 || belt.Bare <= 0 || open.Clearance != belt.Bare {
		t.Errorf("no trees: %+v, clearance %g; with trees: %+v, clearance %g and %g", open.Loss, open.Clearance, belt.Loss, belt.Clearance, belt.Bare)
	}
	if wall := eval(ridgeline.ClassBuilding, 3700, 4400, 6, none); wall.Loss.Diffraction != hard.Loss.Diffraction || wall.Bare != wall.Clearance {
		t.Errorf("buildings are not trees: %+v", wall.Loss)
	}
	for _, m := range []Model{P1812, P2001} {
		low.Model = m
		v := eval(ridgeline.ClassForest, 3700, 4400, 6, low)
		if v.Loss.Foliage == 0 || math.Abs(v.Loss.Total()-belt.Loss.Total()) > 8 {
			t.Errorf("%v: %+v, budget %+v", m, v.Loss, belt.Loss)
		}
		if !(v.Availability >= 0 && v.Availability <= 100) {
			t.Errorf("%v: availability %g", m, v.Availability)
		}
	}
}

func TestModels(t *testing.T) {
	t.Parallel()
	st := testStore(t)
	c := st.Cursor()
	defer c.Close()
	site := func(x float64) Site { return Site{Point: at(x, 5000), Height: 30, Power: 20} }
	last := math.Inf(-1)
	for _, q := range []float64{1, 50, 99, 99.99} {
		v, err := Evaluate(t.Context(), c, site(1000), site(7000), Radio{GHz: 6, Threshold: -110, Climate: climate(), Model: P2001, Time: q})
		if err != nil {
			t.Fatal(err)
		}
		if v.Loss.Total() < last || v.Availability < 50 {
			t.Errorf("%g %%: %+v, availability %g", q, v.Loss, v.Availability)
		}
		last = v.Loss.Total()
	}
	if _, err := Evaluate(t.Context(), c, site(1000), site(7000), Radio{GHz: 60, Threshold: -110, Climate: climate(), Model: P2001}); err == nil {
		t.Error("no error for a frequency that the model does not have")
	}
	if _, err := Evaluate(t.Context(), c, site(1000), site(7000), Radio{GHz: 6, Threshold: -110}); !errors.Is(err, ErrNoClimate) {
		t.Error("no climate:", err)
	}
	sea := []ridgeline.Sample{{Terrain: 0, Kind: ridgeline.GlobalModel}, {Dist: 3000, Terrain: 5, Kind: ridgeline.LidarEVRF}, {Dist: 9000, Terrain: 150, Kind: ridgeline.LidarEVRF}, {Dist: 99000, Terrain: 5, Kind: ridgeline.LidarEVRF}}
	e := newEngine(c, Radio{GHz: 1})
	e.thin(sea, false)
	if err := e.findSea(sea); err != nil || !slices.Equal(e.zones, []propagation.Zone{propagation.Sea, propagation.Coastal, propagation.Inland, propagation.Inland}) {
		t.Error(e.zones, err)
	}
}

func TestAntennas(t *testing.T) {
	s := Sector{Peak: 17, AzWidth: 65, ElWidth: 8}
	if g := s.Gain(32.5, 0); math.Abs(g-14) > 1e-9 {
		t.Error("the half-power angle must have 3 dB less gain:", g)
	}
	if s.Gain(190, 0) != s.Gain(-170, 0) {
		t.Error("angles do not wrap")
	}
	if s.AzWidth = 360; s.Gain(180, 0) != 17 {
		t.Error("a sector of 360 degrees is not the same in all directions")
	}
}

func msi() string {
	var b strings.Builder
	b.WriteString("NAME Test 17\nFREQUENCY 3500\nGAIN 14.85 dBd\nHORIZONTAL 360\n")
	for i := range 360 {
		b.WriteString(strings.Join([]string{strconv.Itoa(i), strconv.Itoa(min(i, 360-i) / 4)}, " ") + "\n")
	}
	b.WriteString("VERTICAL 360\n")
	for i := range 360 {
		b.WriteString(strconv.Itoa(i) + ".0 " + strconv.Itoa(min(i, 30)) + "\n")
	}
	return b.String()
}
func TestAntennaFiles(t *testing.T) {
	p, err := ParsePattern(msi())
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Test 17" || math.Abs(p.Peak-17) > 1e-9 || p.Gain(0, 0) != p.Peak || math.Abs(p.Gain(0, -10)-7) > 1e-9 || p.Gain(180, 0) != p.Peak-45 {
		t.Error(p.Name, p.Peak, p.Gain(0, -10), p.Gain(180, 0))
	}
	for in, want := range map[string]float64{"17.5 dBi": 17.5, "17.5dBi": 17.5, "(dBi) 17.5": 17.5, "15.35 dBd": 17.5, "15.35": 17.5} {
		if g, err := msiGain(in); err != nil || math.Abs(g-want) > 1e-9 {
			t.Error(in, g, err)
		}
	}
	for _, s := range []string{"", "GAIN x", "GAIN 3\nHORIZONTAL 360\n0 1\n", strings.Replace(msi(), "\n5 1\n", "\n5\n", 1), "<html>", "REVNUM:,NSMA WG16.99.050\n"} {
		if _, err := ParsePattern(s); err == nil {
			t.Errorf("no error for %.30q", s)
		}
	}

	// an antenna with an electrical downtilt of 4 degrees: in this format the lobe is at -4
	var b strings.Builder
	b.WriteString("REVNUM:,NSMA WG16.99.050\r\nMODNUM:,Tilted\r\nGUNITS:,DBD/DBR\r\nMDGAIN:,14.85,0.5\r\nNOFREQ:,1\r\nPATFRE:,851\r\nNUMCUT:,3\r\n")
	for _, c := range []struct {
		name, pol string
		peak      float64
		width     float64
	}{{"EL", "V/V", -4, 8}, {"AZ", "V/H", 90, 65}, {"AZ", "V/V", 0, 65}} {
		fmt.Fprintf(&b, "PATCUT:,%s\r\nPOLARI:,%s\r\nNUPOIN:,180\r\nFSTLST:,-180.000,+178.000\r\n", c.name, c.pol)
		for a := -180.; a < 180; a += 2 {
			fmt.Fprintf(&b, "%.3f,%.3f,\r\n", a, -math.Min(30, 12*math.Pow(wrap(a-c.peak)/c.width, 2)))
		}
	}
	b.WriteString("ENDFIL:,EOF\r\n")
	if p, err = ParsePattern(b.String()); err != nil {
		t.Fatal(err)
	}
	if p.Name != "Tilted" || math.Abs(p.Peak-17) > 1e-9 || math.Abs(p.Gain(0, -4)-17) > .01 || p.Gain(0, 4) > 6 || math.Abs(p.Gain(32.5, -4)-14) > .1 || math.Abs(p.Gain(-32.5, -4)-14) > .1 {
		t.Error(p.Name, p.Peak, p.Gain(0, -4), p.Gain(0, 4), p.Gain(32.5, -4))
	}
}

func TestShapes(t *testing.T) {
	for _, a := range Shapes {
		p := a.Pattern(a.String())
		for _, az := range []float64{0, 20, -45, 180} {
			for _, el := range []float64{0, -3, 5} {
				if d := math.Abs(p.Gain(az, el) - a.Gain(az, el)); d > 25 || az == 0 && d > 1e-9 {
					t.Errorf("%s at %g, %g: %g dB", a, az, el, d)
				}
			}
		}
	}
	a := Shapes[1] // 90 x 7 degrees
	for _, x := range []struct{ down, skew, az, el, sameAz, sameEl float64 }{
		{6, 0, 0, -6, 0, 0}, {6, 0, 90, 0, 90, 0}, {6, 0, 180, 6, 180, 0}, // the back points upward
		{0, 90, 0, 20, -20, 0}, {0, 90, 20, 0, 0, 20}, {0, 180, 15, 3, -15, -3}, {0, 0, 33, -4, 33, -4},
	} {
		if g, w := (Mounted{a, x.down, x.skew}).Gain(x.az, x.el), a.Gain(x.sameAz, x.sameEl); math.Abs(g-w) > 1e-6 {
			t.Errorf("%+v: %g dBi, not %g", x, g, w)
		}
	}
}

func TestTypical(t *testing.T) {
	names := map[string]bool{}
	for _, p := range Typical() {
		if names[p.Name] {
			t.Error("two antennas have the name", p.Name)
		}
		names[p.Name] = true
		switch p.Name {
		case "Vertical dipole":
			// the 3 dB width of a dipole is 78 degrees
			if g := p.Gain(200, 39); math.Abs(g-(dipole-3)) > .1 || p.Gain(0, 0) != dipole || p.Gain(10, 88) > dipole-20 {
				t.Error(p.Name, g, p.Gain(10, 88))
			}
		case "Isotropic":
			if p.Gain(123, -80) != 0 {
				t.Error(p.Name)
			}
		case "Omni 9 dBi":
			if p.V[10] != p.V[170] || p.V[350] != p.V[190] {
				t.Error("the vertical cut is not symmetric")
			}
		case "Yagi 10 dBi":
			if math.Abs(p.Gain(24, 0)-7) > .01 || p.Gain(180, 0) > -10 {
				t.Error(p.Name, p.Gain(24, 0), p.Gain(180, 0))
			}
		}
	}
}

func FuzzParsePattern(f *testing.F) {
	f.Add(msi())
	f.Add("GAIN 3 dBi\nVERTICAL 360\n0 0")
	f.Add("REVNUM:,X\nMDGAIN:,3\nPATCUT:,H\nPOLARI:,V/V\n0,0\n1,-1")
	f.Fuzz(func(t *testing.T, s string) {
		if p, err := ParsePattern(s); err == nil && math.IsNaN(p.Gain(12.5, -3)) {
			t.Fatal("gain is not a number")
		}
	})
}
