package ridgeline

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"
)

// hills is a deterministic synthetic landscape over the whole country: ridges, forest with crowns, houses, one survey seam
// and an uncovered strip.
type hills struct{ id TileID }

var sines = func() (t [4096]float64) {
	for i := range t {
		t[i] = math.Sin(float64(i) * 2 * math.Pi / 4096)
	}
	return
}()

func sin(x float64) float64 { return sines[int(x*4096/(2*math.Pi))&4095] }
func noise(x, y float64) float64 {
	return sin(x)*sin(y*1.3+1.57) + .5*sin(2.1*x+1)*sin(1.7*y+2) + .25*sin(4.3*x-y+1.57)
}

// testW is the width of the test tiles in blocks. They have full height, so paths can cross from one to the other.
const testW = 48

func (h hills) cell(e, n int) (t, o int32) {
	x, y := float64(e), float64(n)
	g := 30000 + 9000*noise(x/1500, y/1300) + 800*noise(x/130, y/150) + 15*noise(x/3, y/4)
	t = int32(g)
	if f := noise(x/700+9, y/600); f > .2 {
		c := math.Hypot(math.Mod(x, 5)-2.5, math.Mod(y, 5)-2.5)
		o = int32(math.Max(0, 2400+500*noise(x/40, y/40)-450*c))
	} else if e/12%40 == 0 && n/10%30 == 0 {
		o = 700
	} else {
		o = int32(35 + 20*noise(x, y))
	}
	return
}
func (h hills) Rows(_ context.Context, y0, y1 int, t, o []int32) error {
	b := h.id.Bounds()
	i := 0
	for y := y0; y < y1; y++ {
		for x := range testW * BlockSize {
			t[i], o[i] = h.cell(int(b.MinE)+x, int(b.MaxN)-y)
			i++
		}
	}
	return nil
}
func (h hills) spec() TileSpec {
	s := TileSpec{ID: h.id, Sources: []Source{{ID: "outside"}, {Kind: LidarEVRF, Year: 2024, StepCM: 50, SigmaTerrain: 6, SigmaSurface: 6, ID: "a", License: "l"}, {Kind: LidarKRON, Year: 2013, StepCM: 100, SigmaTerrain: 15, SigmaSurface: 15, SigmaDatum: 9, ID: "b", License: "l"}}, CellSource: make([]uint8, testW*8*2048), w: testW, h: tileBlocks, e0: h.id.E * TileSize, n0: (h.id.N+1)*TileSize - 1}
	for i := range s.CellSource {
		x, y := i%(testW*8), i/(testW*8)
		s.CellSource[i] = 1
		if x+y/8 > 300 {
			s.CellSource[i] = 2
		}
		if h.id.N == 21 && y < 96 {
			s.CellSource[i] = 0
			if x >= 200 && x < 304 {
				s.CellSource[i] = 2
			}
		}
	}
	return s
}

var (
	storeOnce sync.Once
	storeDir  string
	storeErr  error
)

func TestMain(m *testing.M) {
	c := m.Run()
	if storeDir != "" && os.Getenv("RIDGELINE_TEST_STORE") == "" {
		os.RemoveAll(storeDir)
	}
	os.Exit(c)
}

// testStore builds two neighbouring tiles once for all tests.
func testStore(t testing.TB, o Options) *Store {
	storeOnce.Do(func() {
		if storeDir = os.Getenv("RIDGELINE_TEST_STORE"); storeDir != "" { // reuse a store, e.g. for the race detector
			if _, err := os.Stat(TileID{30, 21}.Path(storeDir)); err == nil {
				return
			}
			storeErr = os.MkdirAll(storeDir, 0o755)
		} else {
			storeDir, storeErr = os.MkdirTemp("", "ridgeline")
		}
		for _, id := range []TileID{{30, 20}, {30, 21}} {
			h := hills{id}
			d, _, err := EncodeTile(context.Background(), h.spec(), h)
			if err == nil {
				err = CompareRaster(context.Background(), d, h, nil)
			}
			if err == nil {
				_, err = VerifyBytes(context.Background(), d, true)
			}
			if err == nil {
				err = WriteTile(storeDir, id, d)
			}
			storeErr = errors.Join(storeErr, err)
		}
	})
	if storeErr != nil {
		t.Fatal(storeErr)
	}
	s, err := Open(storeDir, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var testArea = Bounds{30 * TileSize, 20 * TileSize, 30*TileSize + testW*BlockSize - 1, 22*TileSize - 1}

func randPoint(r *rand.Rand, b Bounds) Point {
	return Point{b.MinE + r.Float64()*(b.MaxE-b.MinE), b.MinN + r.Float64()*(b.MaxN-b.MinN)}
}

func TestSamplesMatchSource(t *testing.T) {
	s := testStore(t, Options{})
	c := s.Cursor()
	defer c.Close()
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		p := randPoint(r, testArea)
		q, err := c.At(p)
		if err != nil {
			t.Fatal(err)
		}
		if !q.HasData() {
			if p.N < 22*TileSize-900 {
				t.Fatalf("%v: unexpected gap", p)
			}
			continue
		}
		g, o := hills{}.cell(int(math.Floor(p.E+.5)), int(math.Floor(p.N+.5)))
		lim := 30.0
		if o >= 100 {
			lim = 100
		}
		if d := math.Abs(q.Terrain*100 - float64(g)); d > lim+1e-6 {
			t.Fatalf("%v: ground off by %.0f cm", p, d)
		}
		if q.Surface*100 < float64(g+o)-1e-6 {
			t.Fatalf("%v: top %.2f below source %.2f", p, q.Surface, float64(g+o)/100)
		}
	}
	if q, err := c.At(Point{100, 100}); err != nil || q.HasData() {
		t.Fatalf("outside the store: %+v, %v", q, err)
	}
}

// TestClearance compares pyramid-driven answers with a plain walk along the path, also across tile borders.
func TestClearance(t *testing.T) {
	s := testStore(t, Options{})
	c := s.Cursor()
	defer c.Close()
	r := rand.New(rand.NewPCG(3, 4))
	n := map[Status]int{}
	for i := range 6000 {
		a := randPoint(r, testArea)
		ang, d := r.Float64()*2*math.Pi, 60+r.Float64()*[]float64{400, 3000, 9000}[i%3]
		b := Point{a.E + d*math.Cos(ang), a.N + d*math.Sin(ang)}
		if !testArea.Contains(b) {
			continue
		}
		qa, _ := c.At(a)
		qb, _ := c.At(b)
		if !qa.HasData() || !qb.HasData() {
			continue
		}
		p := Path{A: a, B: b, HA: qa.Surface + 10 + r.Float64()*90, HB: qb.Surface + 5 + r.Float64()*60, FreqGHz: 5.8, Sigmas: -1}
		got, err := c.Clearance(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		hit, lower, gap := math.NaN(), false, false
		l := ray{d: d, h0: p.HA * 100, dh: (p.HB - p.HA) * 100, bulge: 100 * d * d / 1e6 / 17, fz: .6 * 1732 * math.Sqrt(d/1000/5.8)}
		l.d = a.Dist(b)
		// All crossings with cell borders, sorted, give the exact list of cells on the path.
		cut := []float64{0, 1}
		for _, q := range [][2]float64{{a.E + .5, b.E - a.E}, {a.N + .5, b.N - a.N}} {
			for v := math.Ceil(min(q[0], q[0]+q[1])); v <= max(q[0], q[0]+q[1]); v++ {
				cut = append(cut, (v-q[0])/q[1])
			}
		}
		sort.Float64s(cut)
		for j := 1; j < len(cut); j++ {
			u, v := cut[j-1], cut[j]
			if v-u < 1e-6 || v*l.d < 20 || (1-u)*l.d < 20 { // the pyramid walk can ignore such small corners
				continue
			}
			need := min(l.need(u), l.need(v))
			rg, k, x, y, err := c.locate(a.Lerp(b, (u+v)/2))
			if err != nil {
				t.Fatal(err)
			}
			bl, err := c.load(rg, k)
			if err != nil {
				t.Fatal(err)
			}
			if bl.Source(x, y).Kind == NoData {
				gap = true
				continue
			}
			if float64(bl.Surface(x, y)) > need {
				if math.IsNaN(hit) {
					hit = u * l.d
				}
				lower = lower || float64(bl.Surface(x, y)-bl.slack(x, y)) > need
			}
		}
		want := Clear
		switch {
		case lower:
			want = Blocked
		case gap:
			want = Unknown
		case !math.IsNaN(hit):
			want = Uncertain
		}
		if gap && got.Status == Unknown && want != Blocked {
			continue
		}
		if got.Status != want {
			t.Fatalf("path %d %v -> %v (%.0f m): got %v at %.1f, want %v at %.1f", i, a, b, d, got.Status, got.At, want, hit)
		}
		n[want]++
	}
	t.Log(n, "blocks decoded", c.Decoded())
	if n[Clear] < 200 || n[Blocked] < 200 || n[Uncertain] < 5 {
		t.Fatal("test paths are not varied enough: ", n)
	}
	// a margin can only make the answer more careful
	p := Path{A: Point{testArea.MinE + 1000, testArea.MinN + 5000}, B: Point{testArea.MinE + 2000, testArea.MinN + 5000}, HA: 2000, HB: 2000, FreqGHz: 5.8}
	if g, err := c.Clearance(t.Context(), p); err != nil || g.Status != Clear || g.Margin <= 0 {
		t.Fatalf("%+v %v", g, err)
	}
	p.B.E += 40000
	if g, err := c.Clearance(t.Context(), p); err != nil || g.Status != Unknown {
		t.Fatalf("path leaving the store: %+v %v", g, err)
	}
}

func TestStreams(t *testing.T) {
	s := testStore(t, Options{})
	c := s.Cursor()
	defer c.Close()
	area := Bounds{testArea.MinE + 1000, 21*TileSize - 500, testArea.MinE + 2000, 21*TileSize + 500}
	seen := map[Point]bool{}
	for b, err := range c.Blocks(t.Context(), area) {
		if err != nil {
			t.Fatal(err)
		}
		seen[Point{b.E, b.N}] = true
		q, _ := c.At(Point{b.E + 7, b.N - 9})
		if q.HasData() && math.Abs(q.Terrain*100-float64(b.Terrain(7, 9))) > 1e-6 {
			t.Fatal("block and sample disagree")
		}
	}
	if len(seen) != 17*16 && len(seen) != 17*17 && len(seen) != 16*17 {
		t.Fatalf("%d blocks", len(seen))
	}
	n := 0
	for q, err := range c.Overview(t.Context(), area) {
		if err != nil {
			t.Fatal(err)
		}
		g, _ := hills{}.cell(int(q.E), int(q.N))
		if math.Abs(q.Terrain*100-float64(g)) > 300 {
			t.Fatalf("node %v off: %.2f vs %d", q.Point, q.Terrain, g)
		}
		n++
	}
	if n != 125*125 && n != 126*126 && n != 126*125 {
		t.Fatalf("%d nodes", n)
	}
	n = 0
	for range c.Profile(t.Context(), Point{area.MinE, area.MinN}, Point{area.MinE + 100, area.MinN}, 1) {
		if n++; n == 10 {
			break // leaving early must be safe
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, err := range c.Blocks(ctx, area) {
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

// TestSplice rebuilds a tile from an existing file plus new data for some blocks. Kept blocks must not change at all.
func TestSplice(t *testing.T) {
	testStore(t, Options{})
	id := TileID{30, 20}
	base, err := os.ReadFile(id.Path(storeDir))
	if err != nil {
		t.Fatal(err)
	}
	h := hills{id}
	changed, cleared := make([]bool, testW*tileBlocks), make([]bool, testW*tileBlocks)
	for k := range changed {
		x, y := k%testW, k/testW
		changed[k] = (x-24)*(x-24)+(y-120)*(y-120) <= 20*20
		cleared[k] = y >= 200 && x > 30
	}
	keep := keepMask(changed, cleared, testW)
	sp := h.spec()
	sp.Sources = append([]Source{{Kind: LidarEVRF, Year: 2027, StepCM: 50, SigmaTerrain: 3, SigmaSurface: 3, ID: "new", License: "l"}}, sp.Sources[2], sp.Sources[1])
	for i := range sp.CellSource {
		if sp.CellSource[i] = 0; cleared[i/(testW*8)/8*testW+i%(testW*8)/8] {
			sp.CellSource[i] = 3
		}
	}
	sp.Sources = append(sp.Sources, Source{ID: "outside"})
	sp.Base, sp.Keep = base, keep
	src := raised{h, changed}
	d, rep, err := EncodeTile(t.Context(), sp, src)
	if err != nil {
		t.Fatal(err)
	}
	skip := make([]bool, len(keep))
	for k := range skip {
		skip[k] = keep[k] || cleared[k]
	}
	if err := CompareRaster(t.Context(), d, src, skip); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBytes(t.Context(), d, true); err != nil {
		t.Fatal(err)
	}
	a, _ := parseTile(base, true)
	b, _ := parseTile(d, true)
	var x, y Block
	for k := range keep {
		if !keep[k] {
			continue
		}
		if err := errors.Join(a.decode(k, &x, nil), b.decode(k, &y, nil)); err != nil {
			t.Fatal(err)
		}
		for j := range BlockSize {
			for i := range BlockSize {
				if x.Terrain(i, j) != y.Terrain(i, j) || x.Surface(i, j) != y.Surface(i, j) || *x.Source(i, j) != *y.Source(i, j) {
					t.Fatalf("kept block %d changed at %d,%d", k, i, j)
				}
			}
		}
		if x.Sigma() != y.Sigma() {
			t.Fatal("sigma changed")
		}
	}
	t.Logf("%+v", rep)
	keep[120*testW+3] = true // the block to the east changes
	if _, _, err := EncodeTile(t.Context(), sp, src); err == nil {
		t.Fatal("the encoder accepted a kept block next to a changed block")
	}
}

// raised is the test landscape with new, 25 m higher data in the changed blocks.
type raised struct {
	hills
	changed []bool
}

func (h raised) Rows(ctx context.Context, y0, y1 int, t, o []int32) error {
	h.hills.Rows(ctx, y0, y1, t, o)
	for i := range t {
		if x, y := i%(testW*BlockSize), y0+i/(testW*BlockSize); h.changed[y/BlockSize*testW+x/BlockSize] {
			t[i] += 2500
		}
	}
	return nil
}

// TestBoundedMemory opens and drops tiles under load from many goroutines and checks that nothing is left behind.
func TestBoundedMemory(t *testing.T) {
	s := testStore(t, Options{CacheMB: 4, MaxTiles: 1})
	goroutines := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(g), 9))
			for i := range 40 {
				c := s.Cursor()
				for range 200 {
					if _, err := c.At(randPoint(r, testArea)); err != nil {
						t.Error(err)
						return
					}
				}
				if i%5 == 0 {
					s.Refresh()
				}
				if i%7 != 0 { // forgotten cursors must be cleaned up too
					c.Close()
				}
			}
		}()
	}
	wg.Wait()
	for range 20 {
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
		if st := s.Stats(); st.OpenTiles <= 1 {
			break
		}
	}
	if st := s.Stats(); st.OpenTiles > 1 || st.CachedBlocks > 4<<20/20000 {
		t.Fatalf("%+v", st)
	}
	if n := runtime.NumGoroutine(); n > goroutines {
		t.Fatalf("%d goroutines leaked", n-goroutines)
	}
	c := s.Cursor()
	a := Point{testArea.MinE + 300, testArea.MinN + 3000}
	if _, err := c.At(a); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := c.At(a); err != nil { // the tile is still mapped for this cursor
		t.Fatal(err)
	}
	c.Close()
	if _, err := c.At(a); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestSteadyStateAllocs(t *testing.T) {
	s := testStore(t, Options{CacheMB: -1})
	c := s.Cursor()
	defer c.Close()
	r := rand.New(rand.NewPCG(5, 6))
	p := Path{HA: 700, HB: 700, FreqGHz: 5.8}
	f := func() {
		p.A = randPoint(r, testArea)
		p.B = Point{p.A.E, testArea.MinN + 100}
		if _, err := c.Clearance(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	for range 3000 {
		f() // decodes the node tiles
	}
	if n := testing.AllocsPerRun(500, f); n > 12 {
		t.Fatalf("%.0f allocations per clearance check", n)
	}
}

// TestDamagedBlocks changes bytes in the sections that the reader does not check at the start. A read must not panic, and it must
// not give wrong heights without an error.
func TestDamagedBlocks(t *testing.T) {
	d, err := os.ReadFile("testdata/v1.lpb")
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(7, 8))
	var b Block
	failed, silent := 0, 0
	good, err := parseTile(d, true)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]Block, good.w*good.h)
	for k := range want {
		if err := good.decode(k, &want[k], nil); err != nil {
			t.Fatal(err)
		}
	}
	for range 3000 {
		q := append([]byte{}, d...)
		rg, err := parseTile(q, true)
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			rg.blkD[r.IntN(len(rg.blkD))] ^= byte(1 + r.IntN(255))
			rg.postD[r.IntN(len(rg.postD))] ^= byte(1 + r.IntN(255))
		}
		for k := range rg.w * rg.h {
			if err := rg.decode(k, &b, nil); err != nil {
				if !errors.Is(err, ErrCorrupt) {
					t.Fatal(err)
				}
				failed++
			} else if b.ground != want[k].ground || b.mode != want[k].mode {
				silent++
			}
		}
		seen := false
		for _, s := range rg.crcs {
			seen = seen || s.check() != nil
		}
		if !seen {
			t.Fatal("no checksum found the damage")
		}
	}
	t.Logf("%d errors, %d wrong blocks without an error", failed, silent)
	if silent*50 > failed {
		t.Error("too many wrong blocks without an error")
	}
}

func TestTileInWrongPlace(t *testing.T) {
	testStore(t, Options{})
	dir := t.TempDir()
	d, _ := os.ReadFile(TileID{30, 20}.Path(storeDir))
	WriteTile(dir, TileID{31, 20}, d)
	s, _ := Open(dir, Options{})
	defer s.Close()
	c := s.Cursor()
	defer c.Close()
	if _, err := c.At(Point{31*TileSize + 5, 20*TileSize + 5}); !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
}

func TestLatLon(t *testing.T) {
	for _, q := range [][4]float64{{52.2296756, 21.0122287, 637384.24, 486754.55}, {49, 19, 500000, 125826.89}} {
		p := FromLatLon(q[0], q[1])
		if math.Abs(p.E-q[2]) > .01 || math.Abs(p.N-q[3]) > .01 {
			t.Fatal(p)
		}
		if a, b := p.LatLon(); math.Abs(a-q[0]) > 1e-8 || math.Abs(b-q[1]) > 1e-8 {
			t.Fatal(a, b)
		}
	}
}

func BenchmarkClearance(b *testing.B) {
	for _, mb := range []int{-1, 64} {
		b.Run(fmt.Sprintf("cache=%d", mb), func(b *testing.B) {
			s := testStore(b, Options{CacheMB: mb})
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				c := s.Cursor()
				defer c.Close()
				r := rand.New(rand.NewPCG(rand.Uint64(), 1))
				for pb.Next() {
					p := Path{A: randPoint(r, testArea), B: randPoint(r, testArea), HA: 450, HB: 420, FreqGHz: 5.8}
					if _, err := c.Clearance(context.Background(), p); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
func BenchmarkProfile(b *testing.B) {
	s := testStore(b, Options{CacheMB: -1})
	c := s.Cursor()
	defer c.Close()
	r := rand.New(rand.NewPCG(1, 1))
	var buf []Sample
	b.ReportAllocs()
	for b.Loop() {
		p := randPoint(r, Bounds{testArea.MinE, testArea.MinN, testArea.MaxE - 2500, testArea.MaxN})
		buf, _ = c.AppendProfile(context.Background(), buf[:0], p, Point{p.E + 2500, p.N}, 1)
	}
}

// TestHighSurface makes sure that the maximum pyramid cannot overflow, because then a blocked path could look clear.
func TestHighSurface(t *testing.T) {
	const n = 2 * BlockSize
	m := &memRaster{n, n, make([]int32, n*n), make([]int32, n*n)}
	for i := range m.t {
		m.t[i] = 200_000 + int32(i%n)*120
	}
	m.o[n*70+70] = 80_000
	s := TileSpec{w: 2, h: 2, Sources: []Source{{Kind: LidarEVRF, SigmaTerrain: 5}}, CellSource: make([]uint8, 256)}
	d, _, err := EncodeTile(t.Context(), s, m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBytes(t.Context(), d, true); err != nil {
		t.Fatal(err)
	}
	m.o[n*70+70] = maxSurface // terrain and obstacle together are too high
	if _, _, err := EncodeTile(t.Context(), s, m); err == nil {
		t.Fatal("no error for a surface that the pyramid cannot hold")
	}
}

// Refresh keeps the blocks of a file that is the same, and it finds a file that changed.
func TestRefreshKeeps(t *testing.T) {
	s := testStore(t, Options{})
	ids, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.ReadFile(ids[0].Path(s.Dir()))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := WriteTile(dir, ids[0], d); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(dir, Options{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := Point{testArea.MinE + 100, testArea.MinN + 100}
	read := func() (Sample, int) {
		c := s.Cursor()
		defer c.Close()
		v, err := c.At(p)
		if err != nil {
			t.Fatal(err)
		}
		return v, c.Decoded()
	}
	if v, n := read(); !v.HasData() || n != 1 {
		t.Fatal(v, n)
	}
	s.Refresh()
	if v, n := read(); !v.HasData() || n != 0 {
		t.Error("the block was lost:", v, n)
	}
	if err := os.Chtimes(ids[0].Path(dir), time.Now(), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	s.Refresh()
	if v, n := read(); !v.HasData() || n != 1 {
		t.Error("the new file was not read:", v, n)
	}
	if err := os.Remove(ids[0].Path(dir)); err != nil {
		t.Fatal(err)
	}
	s.Refresh()
	if v, _ := read(); v.HasData() {
		t.Error("the removed tile is still there")
	}
}

// The memory of a block that leaves the cache goes to another block, but never while a cursor uses it.
func TestBlockMemory(t *testing.T) {
	st := testStore(t, Options{CacheMB: 1}) // much smaller than the area, so blocks leave it all the time
	ids, err := st.List()
	if err != nil {
		t.Fatal(err)
	}
	area := ids[0].Bounds()
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(g), 9))
			c, alone := st.Cursor(), &Store{dir: st.dir, max: 4, open: map[TileID]*handle{}} // without a cache
			defer c.Close()
			w := alone.Cursor()
			defer alone.Close()
			defer w.Close()
			for range 150 {
				p := randPoint(r, area)
				for range 20 { // some reads of the same block, with work of the others between them
					q := Point{p.E + 30*r.Float64(), p.N + 30*r.Float64()}
					a, e1 := c.At(q)
					b, e2 := w.At(q)
					u, e3 := c.Sketch(q)
					v, e4 := w.Sketch(q)
					if err := errors.Join(e1, e2, e3, e4); err != nil || a != b || u != v {
						t.Errorf("%v: %v and %v, without a cache %v and %v (%v)", q, a, u, b, v, err)
						return
					}
					runtime.Gosched()
				}
			}
		}()
	}
	wg.Wait()
}
