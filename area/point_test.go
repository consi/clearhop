package area

import (
	"math"
	"strings"
	"testing"

	"github.com/consi/clearhop/ridgeline"
)

func TestParsePoint(t *testing.T) {
	want := ridgeline.FromLatLon(52.4321, 19.4621)
	for s, most := range map[string]float64{ // m
		"52.4321, 19.4621": .01, "52.4321,19.4621": .01, "52.4321 19.4621": .01, "52.4321;19.4621": .01, "  52.4321\t19.4621\n": .01,
		"52,4321 19,4621": .01, "52,4321, 19,4621": .01, "19.4621, 52.4321": .01, "N52.4321 E19.4621": .01, "52.4321N, 19.4621E": .01,
		"52.4321° N, 19.4621° E": .01, "E 19.4621 N 52.4321": .01, "19.4621e 52.4321n": .01, "52.4321°, 19.4621°": .01,
		`52°25'55.56"N 19°27'43.56"E`: .2, `52° 25′ 55.56″ N, 19° 27′ 43.56″ E`: .2, `N 52°25'55.56" E 19°27'43.56"`: .2, `52°25'55.56'' 19°27'43.56''`: .2,
		"52 25 55.56 19 27 43.56": .2, "52:25:55.56N 19:27:43.56E": .2, "52°25.926'N 19°27.726'E": .2, "N52 25.926 E19 27.726": .2, "52 25.926, 19 27.726": .2, "52°25.926' 19°27.726'": .2,
		"geo:52.4321,19.4621?z=15": .01, "https://www.google.com/maps/@52.4321,19.4621,15z": .01, "https://www.google.com/maps?q=52.4321,19.4621": .01,
		"https://www.google.com/maps/place/X/@52.1,19.1,15z/data=!3m1!4b1!4m4!3m3!8m2!3d52.4321!4d19.4621": .01, "https://maps.google.com/?q=52.4321%2C19.4621": .01,
		"https://www.google.com/maps/search/52.4321,+19.4621": .01, "https://www.openstreetmap.org/?mlat=52.4321&mlon=19.4621#map=15/52.1/19.1": .01, "https://www.openstreetmap.org/#map=15/52.4321/19.4621": .01,
	} {
		p, err := ParsePoint(s)
		if err != nil {
			t.Error(err)
		} else if p.Dist(want) > most {
			t.Errorf("%q is %.2f m away", s, p.Dist(want))
		}
	}
	for _, s := range []string{"", "Gostynin", "52", "52.4", "52.4,", "1,2,3", "60, 19", "52, 30", "52.4S 19.4E", "52.4N 19.4W", "52.4N 19.4N", "-52.4, 19.4", "52.4, -19.4", "N 52.4 19.4", "52°70'N 19°10'E", "52.5°30'N 19°10'E",
		"JO", "JZ92", "AA00", "https://example.org/", "https://maps.app.goo.gl/abc", "34U 1 2", "100, 200", "1e9, 5", "NaN, NaN", strings.Repeat("5", 5000), "52 25 55 19 27", "5000000, 9000000", "°°", "N E", "--52, 19"} {
		if p, err := ParsePoint(s); err == nil {
			t.Errorf("%.40q: got %v, want an error", s, p)
		}
	}
}

// Each form must give the same place again. The tests of ridgeline examine the projection.
func TestForms(t *testing.T) {
	for _, q := range [][2]float64{{52.4321, 19.4621}, {54.8, 18.3}, {49.05, 22.85}, {50.9, 14.9}, {52.2318, 21.006}, {53.99999999, 17.99999999}, {51, 24.1}, {52, 16.5}, {52, 19.5}} {
		p := ridgeline.FromLatLon(q[0], q[1])
		for _, f := range Forms(p) {
			most := .5
			if f.ID == "locator" {
				most = 20
			}
			back, err := ParsePoint(f.Text)
			if err != nil || back.Dist(p) > most {
				t.Errorf("%v: %s %q is %.2f m away: %v", q, f.Name, f.Text, back.Dist(p), err)
			}
			if a, err := polandMap(t).ParseArea(f.Text + "+3km"); err != nil || a.disc.Dist(p) > most+.2 {
				t.Errorf("area %q: %v", f.Text, err)
			} else if b, err := polandMap(t).ParseArea(a.Key); err != nil || b.Bounds != a.Bounds {
				t.Errorf("key %q: %v", a.Key, err)
			}
		}
	}
	if s := toLocator(52.4321, 19.4621); s[:6] != "JO92RK" {
		t.Error(s)
	}
	if lat, lon := fromLocator("JO92"); lat != 52.5 || lon != 19 {
		t.Error(lat, lon)
	}
}

func FuzzParsePoint(f *testing.F) {
	for _, s := range strings.Split(PointHelp, "\n") {
		f.Add(strings.TrimSpace(s[:39]))
	}
	f.Add("https://www.google.com/maps/@52.4321,19.4621,15z")
	f.Fuzz(func(t *testing.T, s string) {
		if p, err := ParsePoint(s); err == nil && !(p.E > 0 && p.E < 1e6 && p.N > -1e5 && p.N < 1e6) || math.IsNaN(p.E) {
			t.Fatalf("%q gives %v", s, p)
		}
	})
}
