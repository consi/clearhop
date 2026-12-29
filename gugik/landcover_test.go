package gugik

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/consi/clearhop/ridgeline"
)

// shapefile makes a .shp file with one polygon. Each ring is a list of coordinates.
func shapefile(rings ...[]float64) []byte {
	le := binary.LittleEndian
	var r []byte
	f := func(v ...float64) {
		for _, x := range v {
			r = le.AppendUint64(r, math.Float64bits(x))
		}
	}
	b := []float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	n := 0
	for _, g := range rings {
		n += len(g) / 2
		for i, v := range g {
			b[i%2], b[2+i%2] = min(b[i%2], v), max(b[2+i%2], v)
		}
	}
	r = le.AppendUint32(r, 5)
	f(b...)
	r = le.AppendUint32(le.AppendUint32(r, uint32(len(rings))), uint32(n))
	n = 0
	for _, g := range rings {
		r = le.AppendUint32(r, uint32(n))
		n += len(g) / 2
	}
	for _, g := range rings {
		f(g...)
	}
	o := make([]byte, 100)
	binary.BigEndian.PutUint32(o, 9994)
	o = binary.BigEndian.AppendUint32(o, 1)
	o = binary.BigEndian.AppendUint32(o, uint32(len(r)/2))
	return append(o, r...)
}
func box(e, n, w, h float64) []float64 {
	return []float64{e, n, e, n + h, e + w, n + h, e + w, n, e, n}
}
func coverZip(t testing.TB, layers map[string][]byte) string {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, d := range layers {
		w, _ := z.Create("X__OT_" + name + "_A.shp")
		w.Write(d)
	}
	z.Close()
	p := filepath.Join(t.TempDir(), "cover.zip")
	if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLandCover(t *testing.T) {
	id := ridgeline.TileID{E: 30, N: 32}
	const w, s = 30 * 16384, 32 * 16384
	p := coverZip(t, map[string][]byte{
		"PTTR": shapefile(box(w-100, s-100, 5000, 5000)),
		"PTLZ": shapefile(box(w+1000, s+1000, 1000, 1000), box(w+1400, s+1400, 200, 200)), // with a clearing
		"BUBD": shapefile(box(w+3001, s+3001, 3, 3)),
	})
	var l LandCover
	if err := l.Add(p); err != nil {
		t.Fatal(err)
	}
	r := l.Raster(id)
	at := func(e, n float64) ridgeline.Class { return r[int((16384-n)/4)*coverW+int(e/4)] }
	for _, c := range []struct {
		e, n float64
		want ridgeline.Class
	}{{10, 10, ridgeline.ClassOpen}, {1100, 1100, ridgeline.ClassForest}, {1500, 1500, ridgeline.ClassOpen}, {1998, 1998, ridgeline.ClassForest}, {2002, 1500, ridgeline.ClassOpen}, {3002, 3002, ridgeline.ClassBuilding}, {4895, 100, ridgeline.ClassOpen}, {4905, 100, ridgeline.ClassUnknown}, {9000, 9000, ridgeline.ClassUnknown}} {
		if got := at(c.e, c.n); got != c.want {
			t.Errorf("(%g, %g): %v, want %v", c.e, c.n, got, c.want)
		}
	}
	if err := l.Add(coverZip(t, map[string][]byte{"XXXX": nil})); err == nil {
		t.Error("no error for a package without land cover")
	}
}

func FuzzShapes(f *testing.F) {
	f.Add(shapefile(box(30*16384+10, 32*16384+10, 50, 50), box(30*16384+20, 32*16384+20, 5, 5)))
	f.Fuzz(func(t *testing.T, d []byte) {
		var l LandCover
		if l.shapes(d, 0) == nil && len(l.polygons) < 4 {
			l.Raster(ridgeline.TileID{E: 30, N: 32})
		}
	})
}

// TestCoverSize measures the band on a real county package. The variable CLEARHOP_BDOT gives its path.
func TestCoverSize(t *testing.T) {
	p := os.Getenv("CLEARHOP_BDOT")
	if p == "" {
		t.Skip("CLEARHOP_BDOT not set")
	}
	var l LandCover
	if err := l.Add(p); err != nil {
		t.Fatal(err)
	}
	for _, id := range []ridgeline.TileID{{E: 32, N: 30}, {E: 33, N: 30}} {
		c := l.Raster(id)
		n := [8]int{}
		for _, v := range c {
			n[v]++
		}
		s, err := coverBand(c, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		raw := make([]byte, len(c))
		for i, v := range c {
			raw[i] = byte(v)
		}
		if d := os.Getenv("CLEARHOP_DUMP"); d != "" {
			os.WriteFile(filepath.Join(d, "clas"+id.String()[:2]+".raw"), raw, 0o644)
		}
		med, _ := ridgeline.EncodeBand(ridgeline.LandCover, "", ridgeline.Levels, coverN, blkW*blkW, func(k int, d []int32) {
			o := k/blkW*coverN*coverW + k%blkW*coverN
			for i := range d {
				d[i] = int32(c[o+i/coverN*coverW+i%coverN])
			}
		})
		t.Logf("tile %v: classes %v, band %d bytes, with the MED prediction %d", id, n, len(s.Data), len(med.Data))
	}
}
