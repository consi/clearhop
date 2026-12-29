package itu

import (
	"archive/zip"
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/consi/clearhop/ridgeline"
)

// text writes a map with the value f(lat, lon).
func text(l layout, f func(lat, lon float64) float64) []byte {
	var b bytes.Buffer
	for j := range l.rows {
		for i := range l.cols {
			fmt.Fprintf(&b, " %.3f", f(l.north-l.step*float64(j), l.west+math.Abs(l.step)*float64(i)))
		}
		b.WriteString("\r\n")
	}
	return b.Bytes()
}

func archive(t *testing.T, files map[string][]byte) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for n, d := range files {
		w, err := z.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(d)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func plane(lat, lon float64) float64 { return 3 + lat/4 + lon/8 }

// fake returns the content of the two archives. The rain map goes from south to north, with a coarser grid than the real one.
func fake(t *testing.T) (p2001, p837 map[string][]byte) {
	p2001 = map[string][]byte{}
	for _, m := range maps {
		if m.at == nil {
			continue
		}
		f := plane
		if m.nearest {
			f = func(_, lon float64) float64 { return 5 + math.Round(math.Max(0, math.Min(1, lon-18))) }
		}
		p2001["maps/"+strings.ToUpper(m.file)] = text(*m.at, f)
	}
	l := layout{-90, -180, -.5, 361, 721}
	inner := archive(t, map[string][]byte{"R001.TXT": text(l, plane), "LAT_R001.TXT": text(l, func(a, _ float64) float64 { return a }), "LON_R001.TXT": text(l, func(_, o float64) float64 { return o })})
	return p2001, map[string][]byte{"P.837-8/R001.zip": inner, "P.837-8/programs.zip": bytes.Repeat([]byte("not a zip file, and not necessary "), 1e6), "readme.pdf": nil}
}

func TestBuild(t *testing.T) {
	a, b := fake(t)
	save := func(name string, m map[string][]byte) Source {
		b := archive(t, m)
		return Source{bytes.NewReader(b), name, int64(len(b))}
	}
	pa, pb := save("a.zip", a), save("b.zip", b)
	c, err := Build(pa, pb)
	if err != nil {
		t.Fatal(err)
	}
	d, err := c.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d bytes, %d fields", len(d), len(c.Fields))
	if c, err = ridgeline.ParseClimate(d); err != nil {
		t.Fatal(err)
	}
	for _, q := range [][2]float64{{52, 19}, {49.03, 22.61}, {54.8, 14.2}} {
		p := ridgeline.FromLatLon(q[0], q[1])
		for _, m := range maps {
			if m.nearest {
				continue
			}
			want := m.sign * plane(q[0], q[1])
			if v, ok := c.At(m.field, p); !ok || math.Abs(v-want) > .06 {
				t.Errorf("%s at %v: got %.3f, want %.3f", m.field, q, v, want)
			}
		}
	}
	if v, _ := c.Nearest("tropo", ridgeline.FromLatLon(52, 15)); v != 5 {
		t.Error("zone in the west:", v)
	}
	if v, _ := c.Nearest("tropo", ridgeline.FromLatLon(52, 21)); v != 6 {
		t.Error("zone in the east:", v)
	}
	if _, err := Build(pa); err == nil || !strings.Contains(err.Error(), "do not contain") {
		t.Error("a missing archive:", err)
	}
	a["maps/H0.TXT"] = a["maps/H0.TXT"][:5000]
	if _, err := Build(save("c.zip", a), pb); err == nil || !strings.Contains(err.Error(), "h0.txt") {
		t.Error("a damaged map:", err)
	}
	if _, err := Build(Source{strings.NewReader("<html>not found</html>"), "x.zip", 22}); err == nil {
		t.Error("no error for a file that is not an archive")
	}
}
