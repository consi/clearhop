package gugik

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

func slope(lat, lon float64) float64 { return 300 + 100*(lat-49) + 40*(lon-20) }

// tiff writes a file in the layout of Copernicus DEM: tiles, deflate, predictor 3, position of the pixel corner.
func tiff(c demCell, w, h, side int) []byte {
	le := binary.LittleEndian
	dx, dy := 1/float64(w), 1/float64(h)
	var data [][]byte
	for y0 := 0; y0 < h; y0 += side {
		for x0 := 0; x0 < w; x0 += side {
			var o bytes.Buffer
			z := zlib.NewWriter(&o)
			for y := range side {
				row := make([]byte, 4*side)
				for x := range side {
					v := math.Float32bits(float32(slope(float64(c.lat+1)-float64(y0+y)*dy, float64(c.lon)+float64(x0+x)*dx)))
					for k := range 4 {
						row[k*side+x] = byte(v >> (24 - 8*k))
					}
				}
				for i := len(row) - 1; i > 0; i-- {
					row[i] -= row[i-1]
				}
				z.Write(row)
			}
			z.Close()
			data = append(data, o.Bytes())
		}
	}
	var o, extra []byte
	const entries = 14
	base := 8 + 2 + 12*entries + 4
	o = append(o, "II*\x00\x08\x00\x00\x00"...)
	o = le.AppendUint16(o, entries)
	entry := func(id, kind uint16, n int, v []byte) {
		o = le.AppendUint32(le.AppendUint16(le.AppendUint16(o, id), kind), uint32(n))
		if len(v) > 4 {
			o = le.AppendUint32(o, uint32(base+len(extra)))
			extra = append(extra, v...)
		} else {
			o = append(append(o, v...), make([]byte, 4-len(v))...)
		}
	}
	short := func(v ...int) (b []byte) {
		for _, x := range v {
			b = le.AppendUint16(b, uint16(x))
		}
		return
	}
	long := func(v ...int) (b []byte) {
		for _, x := range v {
			b = le.AppendUint32(b, uint32(x))
		}
		return
	}
	double := func(v ...float64) (b []byte) {
		for _, x := range v {
			b = le.AppendUint64(b, math.Float64bits(x))
		}
		return
	}
	entry(256, 4, 1, long(w))
	entry(257, 4, 1, long(h))
	entry(258, 3, 1, short(32))
	entry(259, 3, 1, short(8))
	entry(277, 3, 1, short(1))
	entry(317, 3, 1, short(3))
	entry(322, 4, 1, long(side))
	entry(323, 4, 1, long(side))
	var off, cnt []int
	at := base + 8*len(data) + 24 + 48 + 16 // the other values come before the data
	if len(data) == 1 {
		at -= 8
	}
	for _, d := range data {
		off, cnt = append(off, at), append(cnt, len(d))
		at += len(d)
	}
	entry(324, 4, len(off), long(off...))
	entry(325, 4, len(cnt), long(cnt...))
	entry(339, 3, 1, short(3))
	entry(33550, 12, 3, double(dx, dy, 0))
	entry(33922, 12, 6, double(0, 0, 0, float64(c.lon)-dx/2, float64(c.lat+1)+dy/2, 0))
	entry(34735, 3, 8, short(1, 1, 0, 1, 1025, 0, 1, 1))
	o = append(append(o, 0, 0, 0, 0), extra...)
	for _, d := range data {
		o = append(o, d...)
	}
	return o
}

func TestTIFF(t *testing.T) {
	c := demCell{49, 20}
	b := tiff(c, 50, 70, 32)
	d, err := parseTIFF(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range [][2]float64{{49.5, 20.5}, {49.02, 20.01}, {49.999, 20.97}} {
		if v := d.at(q[0], q[1]); math.Abs(v-slope(q[0], q[1])) > .01 {
			t.Errorf("%v: got %.3f, want %.3f", q, v, slope(q[0], q[1]))
		}
	}
	if _, err := parseTIFF(b[:len(b)/2]); err == nil {
		t.Error("no error for a short file")
	}
	if _, err := parseTIFF([]byte("II")); err == nil {
		t.Error("no error for two bytes")
	}
}

func FuzzTIFF(f *testing.F) {
	f.Add(tiff(demCell{49, 20}, 9, 7, 16))
	f.Fuzz(func(t *testing.T, b []byte) {
		if d, err := parseTIFF(b); err == nil {
			d.at(49.5, 20.5)
		}
	})
}

func TestMargin(t *testing.T) {
	old := retryDelay
	retryDelay = time.Millisecond
	t.Cleanup(func() { retryDelay = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c demCell
		if _, err := fmt.Sscanf(filepath.Base(r.URL.Path), "Copernicus_DSM_COG_10_N%d_00_E%d_00_DEM.tif", &c.lat, &c.lon); err != nil || c.lat > 53 {
			http.NotFound(w, r)
			return
		}
		w.Write(tiff(c, 240, 360, 256))
	}))
	defer srv.Close()
	if l, err := MarginTiles(ridgeline.Bounds{MinE: 500000, MinN: 480000, MaxE: 560000, MaxN: 540000}); err != nil || len(l) != 0 {
		t.Error("an area in the interior has a margin:", l, err)
	}
	border, err := poland.Borders()
	if err != nil {
		t.Fatal(err)
	}
	install := func(id ridgeline.TileID) *ridgeline.Store {
		dir := t.TempDir()
		cat, _ := OpenCatalog(dir)
		cat.Want("edge", "Edge", nil, []ridgeline.TileID{id}, false)
		in := &Installer{Client: &Client{HTTP: srv.Client(), DEM: srv.URL + "/"}, Catalog: cat, Cache: filepath.Join(dir, "cache")}
		if err := in.Run(t.Context(), cat.Jobs(nil)); err != nil {
			t.Fatal(err)
		}
		if j := cat.Jobs(nil); len(j) != 0 {
			t.Fatal("work is left after the installation")
		}
		if p, err := cat.CheckFiles(true, nil); err != nil || len(p) > 0 {
			t.Fatal(p, err)
		}
		st, err := ridgeline.Open(dir, ridgeline.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}
	scan := func(id ridgeline.TileID, sea bool) {
		cur := install(id).Cursor()
		defer cur.Close()
		n := map[ridgeline.SourceKind]int{}
		for y := 100.; y < 16384; y += 900 {
			for x := 100.; x < 16384; x += 900 {
				p := ridgeline.Point{E: id.Bounds().MinE + x, N: id.Bounds().MinN + y}
				v, err := cur.At(p)
				if err != nil {
					t.Fatal(err)
				}
				n[v.Kind]++
				if v.Kind == ridgeline.NoData {
					continue
				}
				lat, lon := p.LatLon()
				want := slope(lat, lon)
				if sea {
					want = 0
				}
				if math.Abs(v.Terrain-want) > 1.5 {
					t.Errorf("%v: %.2f m, want %.2f m", p, v.Terrain, want)
				}
				if border.At(p) != nil {
					d := closestBorder(border, p)
					if d > nearBorder+100 {
						t.Errorf("%v is in Poland, %.0f m from the border", p, d)
					}
				} else if d := closestBorder(border, p); d > MarginWidth+400 {
					t.Errorf("%v is %.0f m from the border", p, d)
				}
			}
		}
		if n[ridgeline.GlobalModel] < 20 || n[ridgeline.NoData] < 20 {
			t.Errorf("tile %v: %v", id, n)
		}
	}
	tile := func(lat, lon float64) ridgeline.TileID {
		return ridgeline.TilesIn(at(ridgeline.FromLatLon(lat, lon)))[0]
	}
	scan(tile(49.42, 19.75), false) // Orava
	scan(tile(54.84, 18.3), true)   // the Baltic coast
}
func at(p ridgeline.Point) ridgeline.Bounds {
	return ridgeline.Bounds{MinE: p.E, MinN: p.N, MaxE: p.E, MaxN: p.N}
}
func closestBorder(b *ridgeline.Borders, p ridgeline.Point) float64 {
	d := math.Inf(1)
	for a := range b.Arcs(ridgeline.Bounds{MinE: p.E - 17000, MinN: p.N - 17000, MaxE: p.E + 17000, MaxN: p.N + 17000}, ridgeline.Country, 14) {
		for i := 1; i < len(a.Points); i++ {
			n := 1 + math.Ceil(a.Points[i-1].Dist(a.Points[i])/50)
			for k := 0.; k <= n; k++ {
				d = math.Min(d, p.Dist(a.Points[i-1].Lerp(a.Points[i], k/n)))
			}
		}
	}
	return d
}

func TestMosaicMargin(t *testing.T) {
	id := ridgeline.TileID{E: 30, N: 32}
	// a cell of 8 m that the lidar does not fill completely takes the global model
	outer := &marginRaster{e0: id.E * tileW, n0: (id.N+1)*tileW - 1, mask: make([]bool, blkW*blkW), posts: make([]float32, (cellsW+1)*(cellsW+1))}
	for i := range outer.posts {
		outer.posts[i] = 20000
	}
	for k := range outer.mask {
		outer.mask[k] = k%blkW < 100
	}
	s := &Sheet{ID: "A", Year: 2024, Terrain: Raster{StepCM: 100, Sigma: 10}, Surface: Raster{StepCM: 50, Sigma: 10}}
	lidar := &sheetRaster{e0: outer.e0 + 5003, n0: outer.n0 - 3, w: 2000, h: 500, terrain: make([]int32, 1e6), surface: make([]int32, 1e6)}
	for i := range lidar.terrain {
		lidar.terrain[i], lidar.surface[i] = 10000, 11000
	}
	m, err := newMosaic(id, []*Sheet{s}, func(*Sheet) (*sheetRaster, error) { return lidar, nil }, outer)
	if err != nil {
		t.Fatal(err)
	}
	h, o := make([]int32, tileW), make([]int32, tileW)
	if err := m.Rows(t.Context(), 100, 101, h, o); err != nil {
		t.Fatal(err)
	}
	src := m.sources()
	for _, c := range []struct {
		x    int
		h, o int32
		kind ridgeline.SourceKind
	}{{4000, 20000, 0, ridgeline.GlobalModel}, {5003, 20000, 0, ridgeline.GlobalModel}, {6000, 10000, 1000, ridgeline.LidarEVRF}, {6900, 10000, 1000, ridgeline.LidarEVRF}} {
		if k := src[m.label[100/cellM*cellsW+c.x/cellM]].Kind; h[c.x] != c.h || o[c.x] != c.o || k != c.kind {
			t.Errorf("column %d: %d cm, object %d cm, %v", c.x, h[c.x], o[c.x], k)
		}
	}
	if k := src[m.label[100/cellM*cellsW+8000/cellM]].Kind; k != ridgeline.NoData {
		t.Error("outside both:", k)
	}
}
