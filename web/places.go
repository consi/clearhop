package web

import (
	"cmp"
	"hash/fnv"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/consi/clearhop/ridgeline"
)

// place is a name on the map. The browser also searches in these names.
type place struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // voivodeship, county, city, village or district
	Code string `json:"code"`
	E    int    `json:"e"`
	N    int    `json:"n"`
	Size int    `json:"size"` // side of a square with the same area, m
}

func checksum(b []byte) uint64 {
	h := fnv.New64a()
	h.Write(b)
	return h.Sum64()
}

// findPlaces calculates the centres of all areas from their boundaries.
func findPlaces(m *ridgeline.Borders) []place {
	type sum struct{ a, e, n float64 }
	sums := map[string]*sum{}
	var mid = ridgeline.Point{E: 5e5, N: 5e5}
	add := func(code string, a, e, n float64) {
		s := sums[code]
		if s == nil {
			s = &sum{}
			sums[code] = s
		}
		s.a, s.e, s.n = s.a+a, s.e+e, s.n+n
	}
	for arc := range m.Arcs(ridgeline.Bounds{MaxE: 1e6, MaxN: 1e6}, ridgeline.District, 14) {
		var a, e, n float64
		for i := 1; i < len(arc.Points); i++ {
			p, q := arc.Points[i-1], arc.Points[i]
			px, py, qx, qy := p.E-mid.E, p.N-mid.N, q.E-mid.E, q.N-mid.N
			c := px*qy - qx*py
			a, e, n = a+c/2, e+(px+qx)*c/6, n+(py+qy)*c/6
		}
		for side, u := range []*ridgeline.Unit{arc.Left, arc.Right} {
			if u == nil {
				continue
			}
			k := float64(1 - 2*side)
			for _, code := range []string{u.Code, u.Code[:4], u.Code[:2]} {
				add(code, k*a, k*e, k*n)
			}
		}
	}
	var o []place
	put := func(name, kind, code string) {
		if s := sums[code]; s != nil && s.a != 0 {
			o = append(o, place{name, kind, strings.ReplaceAll(code, "_", ""), int(mid.E + s.e/s.a), int(mid.N + s.n/s.a), int(math.Sqrt(math.Abs(s.a)))})
		}
	}
	for _, n := range m.Names() {
		if len(n.Code) == 2 {
			put(n.Name, "voivodeship", n.Code)
		} else if r, _ := utf8.DecodeRuneInString(n.Name); len(n.Code) == 4 && unicode.IsLower(r) { // the others are cities
			put(n.Name, "county", n.Code)
		}
	}
	short := func(u ridgeline.Unit) string {
		name, _, _ := strings.Cut(u.Name, " - ")
		if name == strings.ToUpper(name) { // some names have only capital letters in the source
			r, n := utf8.DecodeRuneInString(name)
			name = string(r) + strings.ToLower(name[n:])
		}
		return name
	}
	towns, split := map[string]bool{}, map[string]string{} // split: cities that have only districts
	for _, u := range m.Units() {
		switch u.Code[7] {
		case '1', '4':
			towns[u.Code[:4]+short(u)] = true
			put(short(u), "city", u.Code)
		case '8', '9':
			put(short(u), "district", u.Code)
			split[u.Code[:4]] = u.Code
		}
	}
	for code := range split {
		for _, n := range m.Names() { // the county of such a city has its name
			if n.Code == code && !towns[code+n.Name] {
				put(n.Name, "city", code)
			}
		}
	}
	for _, u := range m.Units() {
		if u.Code[7] == '2' && !towns[u.Code[:4]+short(u)] { // the area around a town has the same name
			s := sums[u.Code]
			if s == nil || s.a == 0 {
				continue
			}
			if at := m.At(ridgeline.Point{E: mid.E + s.e/s.a, N: mid.N + s.n/s.a}); at == nil || short(*at) != short(u) || at.Code == u.Code {
				put(short(u), "village", u.Code)
			}
		}
	}
	slices.SortStableFunc(o, func(a, b place) int { return cmp.Or(cmp.Compare(b.Size, a.Size), cmp.Compare(a.Code, b.Code)) })
	return o
}
