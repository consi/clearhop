package gugik

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

// The test server publishes four small sheets around the corner of four blocks in tile 30/32. Sheet A exists in two surveys.
type testSheet struct {
	id, height, report string
	year               int
	b                  ridgeline.Bounds
	add                float64 // m, makes surveys different
	full               bool
}

const cornerE, cornerN = 30*16384 + 640, 32*16384 + 6400

func (s testSheet) terrain(e, n float64) float64 {
	return 120 + 5*math.Sin(e/90) + 4*math.Cos(n/70) + s.add
}
func (s testSheet) hole(e, n float64) bool { return !s.full && n < s.b.MinN+60 }

func (s testSheet) file(surface, asXYZ bool) []byte {
	var o bytes.Buffer
	step := 1.
	if surface && s.height == "EVRF2007" {
		step = .5
	}
	w, h := int((s.b.MaxE-s.b.MinE)/step), int((s.b.MaxN-s.b.MinN)/step)
	val := func(e, n float64) float64 {
		v := s.terrain(e, n)
		if surface && int(e)%50 < 10 && int(n)%50 < 10 {
			v += 12
		}
		return v
	}
	if asXYZ {
		z := zip.NewWriter(&o)
		f, _ := z.Create("sheet.xyz")
		for x := range w {
			for y := range h {
				e, n := s.b.MinE+float64(x)*step, s.b.MinN+float64(y)*step
				if !s.hole(e, n) {
					fmt.Fprintf(f, "%.2f\t%.2f\t%.2f\r\n", e, n, val(e, n))
				}
			}
		}
		z.Close()
		return o.Bytes()
	}
	fmt.Fprintf(&o, "ncols %d\nnrows %d\nxllcenter %.2f\nyllcenter %.2f\ncellsize %.2f\nnodata_value -9999\n", w, h, s.b.MinE, s.b.MinN, step)
	for y := h - 1; y >= 0; y-- {
		for x := range w {
			e, n := s.b.MinE+float64(x)*step, s.b.MinN+float64(y)*step
			if s.hole(e, n) {
				o.WriteString("-9999 ")
			} else {
				fmt.Fprintf(&o, "%.2f ", val(e, n))
			}
		}
		o.WriteString("\n")
	}
	return o.Bytes()
}

type testServer struct {
	*httptest.Server
	sheets []testSheet
	date   atomic.Int64 // of the land cover packages
	cover  []byte
	files  atomic.Int32 // sheet downloads
	breaks atomic.Int32 // number of downloads to interrupt
	ranges atomic.Int32
}

func (s *testServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/cover/") {
		http.ServeContent(w, r, "", time.Unix(s.date.Load(), 0), bytes.NewReader(s.cover))
		return
	}
	if strings.HasPrefix(r.URL.Path, "/file/") {
		s.files.Add(1)
		var i, surface int
		fmt.Sscanf(filepath.Base(r.URL.Path), "%d_%d", &i, &surface)
		d := s.sheets[i].file(surface == 1, strings.HasSuffix(r.URL.Path, ".zip"))
		if r.Header.Get("Range") != "" {
			s.ranges.Add(1)
		} else if s.breaks.Add(-1) >= 0 {
			w.Header().Set("Content-Length", strconv.Itoa(len(d)))
			w.Write(d[:len(d)/2])
			return // the connection breaks
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(d))
		return
	}
	layer := r.URL.Query().Get("TYPENAMES")
	var o strings.Builder
	o.WriteString(`<wfs:FeatureCollection xmlns:wfs="w" xmlns:gml="g" xmlns:gugik="u">`)
	found := false
	for i, t := range s.sheets {
		surface := 0
		if strings.Contains(layer, "NMPT") {
			surface = 1
		}
		if !strings.Contains(r.URL.Path, t.height) || !strings.HasSuffix(layer, strconv.Itoa(t.year)) {
			continue
		}
		found = true
		format, ext, step := "ARC/INFO ASCII GRID", "asc", "1.00 m"
		if t.height == "KRON86" {
			format, ext = "ASCII XYZ GRID", "xyz.zip"
		} else if surface == 1 {
			step = "0.50 m"
		}
		full := "TAK"
		if !t.full {
			full = "NIE"
		}
		fmt.Fprintf(&o, `<wfs:member><gugik:X><gml:boundedBy><gml:Envelope><gml:lowerCorner>%f %f</gml:lowerCorner><gml:upperCorner>%f %f</gml:upperCorner></gml:Envelope></gml:boundedBy><gugik:godlo>%s</gugik:godlo><gugik:char_przestrz>%s</gugik:char_przestrz><gugik:blad_sr_wys>0.10</gugik:blad_sr_wys><gugik:czy_ark_wypelniony>%s</gugik:czy_ark_wypelniony><gugik:nr_zglosz>%s</gugik:nr_zglosz><gugik:format>%s</gugik:format><gugik:uklad_xy>PL-1992</gugik:uklad_xy><gugik:zrodlo_danych>Skaning laserowy</gugik:zrodlo_danych><gugik:url_do_pobrania>%s/file/%d_%d_%s.%s</gugik:url_do_pobrania></gugik:X></wfs:member>`,
			t.b.MinN, t.b.MinE, t.b.MaxN, t.b.MaxE, t.id, step, full, t.report, format, s.URL, i, surface, t.id, ext)
	}
	if !found {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `<ows:ExceptionReport xmlns:ows="o"><ows:Exception><ows:ExceptionText>TypeName doesn't exist</ows:ExceptionText></ows:Exception></ows:ExceptionReport>`)
		return
	}
	o.WriteString(`</wfs:FeatureCollection>`)
	fmt.Fprint(w, o.String())
}

func newServer(t *testing.T) *testServer {
	sheet := func(x, y float64) ridgeline.Bounds {
		return ridgeline.Bounds{MinE: cornerE + x, MinN: cornerN + y, MaxE: cornerE + x + 320, MaxN: cornerN + y + 320}
	}
	s := &testServer{sheets: []testSheet{
		{"A", "EVRF2007", "new", 2024, sheet(-320, 0), 0, false},
		{"A", "KRON86", "old", 2012, sheet(-320, 0), .5, true},
		{"B", "KRON86", "old", 2012, sheet(0, 0), .5, true},
		{"C", "EVRF2007", "new", 2024, sheet(-320, -320), 0, true},
		{"D", "EVRF2007", "new", 2024, sheet(0, -320), 0, true},
	}}
	s.date.Store(1.7e9)
	b, err := os.ReadFile(coverZip(t, map[string][]byte{"PTLZ": shapefile(box(cornerE-320, cornerN, 300, 300)), "PTWP": shapefile(box(cornerE-320, cornerN-320, 300, 300))}))
	if err != nil {
		t.Fatal(err)
	}
	s.cover = b
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	old := retryDelay
	retryDelay = time.Millisecond
	t.Cleanup(func() { retryDelay = old })
	return s
}

func TestInstall(t *testing.T) {
	srv := newServer(t)
	srv.breaks.Store(3)
	dir := t.TempDir()
	c := &Client{HTTP: srv.Client(), Base: srv.URL + "/", Cover: srv.URL + "/cover/"}
	area := ridgeline.Bounds{MinE: cornerE - 300, MinN: cornerN - 300, MaxE: cornerE + 300, MaxN: cornerN + 300}
	sheets, err := c.Sheets(t.Context(), area)
	if err != nil {
		t.Fatal(err)
	}
	if len(sheets) != 4 || len(sheets["A"]) != 2 || sheets["A"][0].KRON {
		t.Fatalf("%+v", sheets)
	}
	cat, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	pick := func(ids string) map[string][]Sheet {
		o := map[string][]Sheet{}
		for _, id := range strings.Split(ids, "") {
			o[id] = Choose(sheets[id])
		}
		return o
	}
	run := func(force func(*Sheet) bool) []TileJob {
		t.Helper()
		if err := cat.FindCover(t.Context(), c, Counties(cat.Sheets)); err != nil {
			t.Fatal(err)
		}
		jobs := cat.Jobs(force)
		in := &Installer{Client: c, Catalog: cat, Cache: filepath.Join(dir, "cache")}
		if err := in.Run(t.Context(), jobs); err != nil {
			t.Fatal(err)
		}
		if p, err := cat.CheckFiles(true, nil); err != nil || len(p) > 0 {
			t.Fatal(p, err)
		}
		return jobs
	}
	cat.Want("west", "West", pick("AC"), nil, false)
	if j := run(nil); len(j) != 1 || !j[0].Fresh {
		t.Fatalf("%+v", j)
	}
	if srv.ranges.Load() == 0 {
		t.Error("an interrupted download did not continue")
	}
	cat.Want("east", "East", pick("BD"), nil, false)
	if j := run(nil); len(j) != 1 || j[0].Fresh { // adds blocks to the existing tile
		t.Fatalf("%+v", j)
	}
	if j := cat.Jobs(nil); len(j) != 0 {
		t.Fatal("work is left after the installation")
	}

	st, err := ridgeline.Open(dir, ridgeline.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cur := st.Cursor()
	defer cur.Close()
	check := func(x, y float64, s int, kind ridgeline.SourceKind) {
		t.Helper()
		p := ridgeline.Point{E: cornerE + x, N: cornerN + y}
		v, err := cur.At(p)
		if err != nil {
			t.Fatal(err)
		}
		want := 0.
		if kind != ridgeline.NoData {
			want = srv.sheets[s].terrain(p.E, p.N)
		}
		if kind == ridgeline.LidarKRON {
			d, err := KronToEVRF(p)
			if err != nil {
				t.Fatal(err)
			}
			want += d / 100
		}
		if v.Kind != kind || math.Abs(v.Terrain-want) > .35 {
			t.Errorf("(%g, %g): %v %.2f m, want %v %.2f m", x, y, v.Kind, v.Terrain, kind, want)
		}
	}
	check(-100, 200, 0, ridgeline.LidarEVRF)
	check(-100, 20, 1, ridgeline.LidarKRON) // the hole in the new survey, filled from the old one
	check(100, 200, 2, ridgeline.LidarKRON)
	check(-100, -200, 3, ridgeline.LidarEVRF)
	check(100, -200, 4, ridgeline.LidarEVRF)
	check(1000, 1000, 0, ridgeline.NoData)
	bands := func(x, y float64, class ridgeline.Class, trees func(float64) bool) {
		t.Helper()
		p := ridgeline.Point{E: cornerE + x, N: cornerN + y}
		if v, err := cur.BandAt(ridgeline.LandCover, p); err != nil || ridgeline.Class(v) != class {
			t.Errorf("(%g, %g): class %v, want %v, %v", x, y, ridgeline.Class(v), class, err)
		}
		if v, err := cur.Density(p); err != nil || !trees(v) {
			t.Errorf("(%g, %g): density %g, %v", x, y, v, err)
		}
	}
	none, some := func(v float64) bool { return v == 0 }, func(v float64) bool { return v > 0 }
	bands(-100, 200, ridgeline.ClassForest, func(float64) bool { return true })
	bands(-100, -200, ridgeline.ClassWater, func(float64) bool { return true })
	bands(100, 200, ridgeline.ClassUnknown, func(float64) bool { return true })
	bands(1000, 1000, ridgeline.ClassUnknown, none)
	tower := ridgeline.Point{E: math.Floor((cornerE-100)/50)*50 + 5, N: math.Floor((cornerN+200)/50)*50 + 5}
	bands(tower.E-cornerE, tower.N-cornerN, ridgeline.ClassForest, some)

	files := srv.files.Load() // a new land cover package does not need the sheets
	srv.date.Add(86400)
	if j := run(nil); len(j) != 1 || !j[0].Recover {
		t.Fatalf("%+v", j)
	}
	if srv.files.Load() != files {
		t.Error("the new land cover downloaded sheets")
	}
	st.Refresh()
	bands(tower.E-cornerE, tower.N-cornerN, ridgeline.ClassForest, some)

	if j := run(func(s *Sheet) bool { return s.ID == "D" }); len(j) != 1 {
		t.Fatal("force did not build the tile again")
	}
	cat.Drop("east")
	run(nil)
	st.Refresh()
	cur.Close()
	cur = st.Cursor()
	check(100, 200, 0, ridgeline.NoData)
	check(-100, 200, 0, ridgeline.LidarEVRF)
	cat.Drop("west")
	if j := run(nil); len(j) != 1 || !j[0].Delete {
		t.Fatalf("%+v", j)
	}
	if l, _ := filepath.Glob(filepath.Join(dir, "base", "*", "*.lpb")); len(l) != 0 {
		t.Error("tiles are left after the removal:", l)
	}
	if l, _ := filepath.Glob(filepath.Join(dir, "cache", "*.*")); len(l) != 0 {
		t.Error("downloads are left in the cache:", l)
	}
	again, err := OpenCatalog(dir)
	if err != nil || len(again.Areas) != 0 {
		t.Error("the saved catalog is not empty:", again, err)
	}
}

// TestImportAndFetch puts an imported area and sheets from the server into one tile.
// countyPart makes a part of an export file: one block of a county that also has sheets at the corner of the test server, but
// far from them. The value at is the number of the block.
func countyPart(t *testing.T) (id ridgeline.TileID, corner ridgeline.Point, code string, at int, part []byte) {
	t.Helper()
	m, err := poland.Borders()
	if err != nil {
		t.Fatal(err)
	}
	id = ridgeline.TileID{E: 30, N: 32}
	corner = ridgeline.Point{E: cornerE - 100, N: cornerN + 200}
	code = m.At(corner).Municipality()[:4]
	touch := m.TileUnits(id).Touch(code)
	// the imported part: one block row far from the sheets, in the same county
	at = -1
	for k, ok := range touch {
		if x, y := k%blkW, k/blkW; ok && x > 20 && y > 180 {
			at = k
			break
		}
	}
	if at < 0 {
		t.Skip("the county has no blocks there")
	}
	cells := make([]uint8, cellsW*cellsW)
	for i := range 64 {
		cells[(at/blkW*8+i/8)*cellsW+at%blkW*8+i%8] = 1
	}
	part, _, err = ridgeline.EncodeTile(t.Context(), ridgeline.TileSpec{ID: id, Sources: []ridgeline.Source{{Kind: ridgeline.NoData}, {Kind: ridgeline.LidarEVRF, Year: 2020, StepCM: 100, SigmaTerrain: 5, SigmaSurface: 5}}, CellSource: cells}, level(7700))
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestImportAndFetch(t *testing.T) {
	srv := newServer(t)
	dir := t.TempDir()
	c := &Client{HTTP: srv.Client(), Base: srv.URL + "/", Cover: srv.URL + "/cover/"}
	id, corner, code, at, part := countyPart(t)
	cat, _ := OpenCatalog(dir)
	cat.AddImport("county:"+code, "County", ImportEntry{File: "x.rlef", Code: code, Total: 1})
	if _, err := cat.MergeTile(t.Context(), id, part, []string{"s1"}, []string{"county:" + code}, new(sync.Mutex)); err != nil {
		t.Fatal(err)
	}
	if !cat.Installed(id, "s1") || len(cat.Jobs(nil)) != 0 {
		t.Fatal("the import is not complete")
	}
	run := func() []TileJob {
		t.Helper()
		if err := cat.FindCover(t.Context(), c, nil); err != nil {
			t.Fatal(err)
		}
		jobs := cat.Jobs(nil)
		in := &Installer{Client: c, Catalog: cat, Cache: filepath.Join(dir, "cache")}
		if err := in.Run(t.Context(), jobs); err != nil {
			t.Fatal(err)
		}
		if l := cat.Jobs(nil); len(l) != 0 {
			t.Fatal("work is left")
		}
		return jobs
	}
	kinds := func(imported, sheet ridgeline.SourceKind) {
		t.Helper()
		st, err := ridgeline.Open(dir, ridgeline.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		cur := st.Cursor()
		defer cur.Close()
		b := id.Bounds()
		p := ridgeline.Point{E: b.MinE + float64(at%blkW*64+30), N: b.MaxN - float64(at/blkW*64+30)}
		v, e1 := cur.At(p)
		w, e2 := cur.At(corner)
		if err := errors.Join(e1, e2); err != nil {
			t.Fatal(err)
		}
		if v.Kind != imported || w.Kind != sheet || imported != ridgeline.NoData && math.Abs(v.Terrain-77) > .3 {
			t.Errorf("imported place %v %.2f m, sheet %v", v.Kind, v.Terrain, w.Kind)
		}
	}
	kinds(ridgeline.LidarEVRF, ridgeline.NoData)
	sheets, err := c.Sheets(t.Context(), ridgeline.Bounds{MinE: cornerE - 300, MinN: cornerN - 300, MaxE: cornerE + 300, MaxN: cornerN + 300})
	if err != nil {
		t.Fatal(err)
	}
	cat.Want("west", "West", map[string][]Sheet{"A": Choose(sheets["A"])}, nil, false)
	if j := run(); len(j) != 1 || j[0].Fresh {
		t.Fatalf("%+v", j)
	}
	kinds(ridgeline.LidarEVRF, ridgeline.LidarEVRF)
	cat.Drop("west")
	run()
	kinds(ridgeline.LidarEVRF, ridgeline.LidarEVRF) // the sheet is in the imported county, so its data stays
	cat.Want("west", "West", map[string][]Sheet{"A": Choose(sheets["A"])}, nil, false)
	run()
	cat.Drop("county:" + code)
	run()
	kinds(ridgeline.NoData, ridgeline.LidarEVRF)
	cat.Drop("west")
	if j := run(); len(j) != 1 || !j[0].Delete {
		t.Fatalf("%+v", j)
	}
}

// level is flat ground, in cm.
type level int32

func (l level) Rows(_ context.Context, _, _ int, t, o []int32) error {
	for i := range t {
		t[i], o[i] = int32(l), 0
	}
	return nil
}

func TestInstallErrors(t *testing.T) {
	srv := newServer(t)
	dir := t.TempDir()
	c := &Client{HTTP: srv.Client(), Base: srv.URL + "/"}
	cat, _ := OpenCatalog(dir)
	bad := Sheet{ID: "X", Year: 2024, Full: true, Bounds: srv.sheets[3].b, Terrain: Raster{srv.URL + "/nothing/1.asc", 100, 10}, Surface: Raster{srv.URL + "/nothing/2.asc", 100, 10}}
	cat.Want("x", "X", map[string][]Sheet{"X": {bad}}, nil, false)
	in := &Installer{Client: c, Catalog: cat, Cache: filepath.Join(dir, "cache")}
	if err := in.Run(t.Context(), cat.Jobs(nil)); err == nil {
		t.Error("no error for a file that is not a grid")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := in.Run(ctx, cat.Jobs(nil)); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if len(cat.Tiles) != 0 {
		t.Error("a failed build is in the catalog")
	}
}

// An import changes a tile after the plan of a fetch. The fetch must keep the imported data and the entries of the catalog.
func TestImportDuringFetch(t *testing.T) {
	srv := newServer(t)
	dir := t.TempDir()
	c := &Client{HTTP: srv.Client(), Base: srv.URL + "/", Cover: srv.URL + "/cover/"}
	id, corner, code, at, part := countyPart(t)
	sheets, err := c.Sheets(t.Context(), ridgeline.Bounds{MinE: cornerE - 300, MinN: cornerN - 300, MaxE: cornerE + 300, MaxN: cornerN + 300})
	if err != nil {
		t.Fatal(err)
	}
	cat, _ := OpenCatalog(dir)
	cat.Want("west", "West", map[string][]Sheet{"A": Choose(sheets["A"])}, nil, false)
	if err := errors.Join(cat.FindCover(t.Context(), c, nil), cat.Save()); err != nil {
		t.Fatal(err)
	}
	key := "county:" + code
	var once sync.Once
	in := &Installer{Client: c, Catalog: cat, Cache: filepath.Join(dir, "cache"), Observe: func(e Event) {
		if e.Kind != TileStart {
			return
		}
		once.Do(func() { // another process
			other, err := OpenCatalog(dir)
			if err != nil {
				t.Error(err)
				return
			}
			other.AddImport(key, "County", ImportEntry{File: "x.rlef", Code: code, Total: 1})
			if _, err := other.MergeTile(t.Context(), id, part, []string{"s1"}, []string{key}, new(sync.Mutex)); err != nil {
				t.Error(err)
			}
		})
	}}
	if err := in.Run(t.Context(), cat.Jobs(nil)); err != nil {
		t.Fatal(err)
	}
	disk, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	if disk.Area("west") == nil || disk.Area(key) == nil || len(disk.Area(key).Import.Tiles) != 1 || len(disk.Jobs(nil)) != 0 {
		t.Errorf("the catalog lost a change: %+v", disk.Areas)
	}
	if p, err := disk.CheckFiles(true, nil); err != nil || len(p) != 0 {
		t.Error(p, err)
	}
	st, err := ridgeline.Open(dir, ridgeline.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cur := st.Cursor()
	defer cur.Close()
	b := id.Bounds()
	v, e1 := cur.At(ridgeline.Point{E: b.MinE + float64(at%blkW*64+30), N: b.MaxN - float64(at/blkW*64+30)})
	w, e2 := cur.At(corner)
	if err := errors.Join(e1, e2); err != nil || !v.HasData() || !w.HasData() {
		t.Error("imported place:", v.Kind, "sheet:", w.Kind, err)
	}
}

// Many processes write the catalog at the same time.
func TestSaveTogether(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			c, err := OpenCatalog(dir)
			if err != nil {
				t.Error(err)
				return
			}
			for k := range 5 {
				c.AddImport(fmt.Sprint("area", i, k), "x", ImportEntry{ID: "a"})
				c.Tiles[fmt.Sprintf("%d/%d", i, k)] = TileEntry{Bytes: k}
				if k == 4 {
					c.Drop(fmt.Sprint("area", i, 0))
					delete(c.Tiles, fmt.Sprintf("%d/0", i))
				}
				if err := c.Save(); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	c, err := OpenCatalog(dir)
	if err != nil || len(c.Areas) != 32 || len(c.Tiles) != 32 {
		t.Error("areas:", len(c.Areas), "tiles:", len(c.Tiles), err)
	}
}

func TestLock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); !errors.Is(err, ErrLocked) {
		t.Error("two locks at the same time:", err)
	}
	if _, err := Share(dir); !errors.Is(err, ErrLocked) {
		t.Error("an old program works alone:", err)
	}
	unlock()
	a, e1 := Share(dir)
	b, e2 := Share(dir)
	if err := errors.Join(e1, e2); err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); !errors.Is(err, ErrLocked) {
		t.Error("a lock beside a shared one:", err)
	}
	a()
	b()
	if u, err := Lock(dir); err != nil {
		t.Error(err)
	} else {
		u()
	}
}

func TestKronToEVRF(t *testing.T) {
	for _, p := range [][2]float64{{52.43, 19.46}, {49.3, 20}, {54.5, 18.5}, {53, 23}} {
		if v, err := KronToEVRF(ridgeline.FromLatLon(p[0], p[1])); err != nil || v < 12 || v > 21 {
			t.Error(p, v, err)
		}
	}
	if _, err := KronToEVRF(ridgeline.FromLatLon(40, 10)); err == nil {
		t.Error("no error outside Poland")
	}
}

func FuzzReadASC(f *testing.F) {
	f.Add("ncols 2\nnrows 2\nxllcenter 1.0\nyllcenter 2.0\ncellsize 1\nnodata_value -9999\n1.5 -2.25\n-9999 4\n")
	f.Fuzz(func(t *testing.T, s string) {
		if strings.Contains(strings.ToLower(s), "ncols 1") && len(s) > 200 {
			t.Skip()
		}
		if g, err := readASC(strings.NewReader(s)); err == nil && len(g.v) != g.w*g.h {
			t.Fatal(g.w, g.h, len(g.v))
		}
	})
}

func FuzzReadXYZ(f *testing.F) {
	f.Add("10.5\t20.5\t100.25\r\n10.5\t21.5\t-3\r\n")
	b := ridgeline.Bounds{MinE: 10, MinN: 20, MaxE: 60, MaxN: 70}
	f.Fuzz(func(t *testing.T, s string) {
		if g, err := readXYZ(strings.NewReader(s), b, 1); err == nil {
			g.at(12, 25)
			g.highest(59.9, 69.9)
		}
	})
}
