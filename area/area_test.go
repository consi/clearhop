package area

import (
	"strings"
	"testing"

	"github.com/consi/clearhop/ridgeline"
)

func polandMap(t testing.TB) *Map {
	m, err := Poland()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAt(t *testing.T) {
	m := polandMap(t)
	for _, c := range []struct {
		lat, lon float64
		code     string
	}{{52.2318, 21.0060, "146501"}, {52.4294, 19.4619, "140401"}, {50.0614, 19.9372, "126101"}, {54.3520, 18.6466, "226101"}, {52.0, 14.0, ""}, {48.0, 20.0, ""}} {
		u := m.At(ridgeline.FromLatLon(c.lat, c.lon))
		got := ""
		if u != nil {
			got = u.Municipality()
		}
		if got != c.code {
			t.Errorf("%v,%v: got %q, want %q", c.lat, c.lon, got, c.code)
		}
	}
}

func TestParseArea(t *testing.T) {
	m := polandMap(t)
	for in, key := range map[string]string{"county:1404": "county:1404", "gostyniński": "county:1404", "GOSTYNINSKI": "county:1404", "County:gostyninski": "county:1404", "voivodeship:mazowieckie": "voivodeship:14", "poland": "poland", "52.43, 19.46+10km": "52.43,19.46+10km", "52.43,19.46+500m": "52.43,19.46+0.5km", "bbox:520000,505000,500000,490000": "bbox:500000,490000,520000,505000"} {
		a, err := m.ParseArea(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if a.Key != key {
			t.Errorf("%q: got key %q, want %q", in, a.Key, key)
		}
		if b, err := m.ParseArea(a.Key); err != nil || b.Bounds != a.Bounds {
			t.Errorf("%q: key %q does not give the same area: %v", in, a.Key, err)
		}
	}
	for _, in := range []string{"", "atlantis", "city:x", "bbox:1,2,3", "bbox:1,2,3,4", "52,19+-3km", "52,19+x", "60,19+3km"} {
		if a, err := m.ParseArea(in); err == nil {
			t.Errorf("%q: got %+v, want an error", in, a)
		}
	}
}

func TestTouches(t *testing.T) {
	a, err := polandMap(t).ParseArea("county:1404")
	if err != nil {
		t.Fatal(err)
	}
	p := ridgeline.FromLatLon(52.4294, 19.4619)
	if !a.Touches(ridgeline.Around(p, 10)) || !a.Touches(ridgeline.Around(p, 200000)) {
		t.Error("the county must contain the town of Gostynin")
	}
	if q := ridgeline.FromLatLon(52.2318, 21.0060); a.Touches(ridgeline.Around(q, 1000)) {
		t.Error("the county must not contain Warsaw")
	}
}

func FuzzParseArea(f *testing.F) {
	for _, s := range strings.Split(AreaHelp, "\n") {
		f.Add(strings.TrimSpace(s[:30]))
	}
	m := polandMap(f)
	f.Fuzz(func(t *testing.T, s string) {
		if a, err := m.ParseArea(s); err == nil && !a.Bounds.Intersects(a.Bounds) {
			t.Fatalf("%q gives bounds %+v", s, a.Bounds)
		}
	})
}
