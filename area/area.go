// Package area changes user text into parts of the country: administrative areas, circles and boxes.
package area

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

// Poland returns a map with the boundaries that are part of the program.
func Poland() (*Map, error) {
	b, err := poland.Borders()
	if err != nil {
		return nil, err
	}
	return &Map{b}, nil
}

// Map finds areas in a set of boundaries.
type Map struct{ *ridgeline.Borders }

// Area is a part of the country that a user selected.
type Area struct {
	Key    string // stable text form; ParseArea accepts it
	Name   string
	Bounds ridgeline.Bounds
	code   string // TERYT prefix, empty for geometric areas
	m      *Map
	disc   *ridgeline.Point
	radius float64
}

// Code returns the TERYT code of a voivodeship, a county or a municipality, and an empty code for Poland. A circle or a box has
// no code.
func (a *Area) Code() (string, bool) { return a.code, a.code != "" || a.Key == "poland" }

// Touches reports whether some part of b is in the area.
func (a *Area) Touches(b ridgeline.Bounds) bool {
	if !a.Bounds.Intersects(b) {
		return false
	}
	if a.code == "" && a.disc == nil && a.Key != "poland" {
		return true
	}
	if a.disc == nil {
		for _, u := range a.m.UnitsIn(b) {
			if strings.HasPrefix(u.Municipality(), a.code) {
				return true
			}
		}
		return false
	}
	q := ridgeline.Point{E: min(max(a.disc.E, b.MinE), b.MaxE), N: min(max(a.disc.N, b.MinN), b.MaxN)}
	return q.Dist(*a.disc) <= a.radius
}

var fold = strings.NewReplacer("ą", "a", "ć", "c", "ę", "e", "ł", "l", "ń", "n", "ó", "o", "ś", "s", "ź", "z", "ż", "z")

func normal(s string) string { return fold.Replace(strings.ToLower(strings.TrimSpace(s))) }

type entry struct{ kind, code, name string }

func (m *Map) gazetteer() (o []entry) {
	for _, n := range m.Names() {
		k := "county"
		if len(n.Code) == 2 {
			k = "voivodeship"
		}
		o = append(o, entry{k, n.Code, n.Name})
	}
	seen := map[string]bool{}
	for _, u := range m.Units() {
		if c := u.Municipality(); !seen[c] && u.Code[7] != '8' && u.Code[7] != '9' {
			seen[c] = true
			o = append(o, entry{"municipality", c, u.Name})
		}
	}
	sort.Slice(o, func(i, j int) bool {
		return len(o[i].code) < len(o[j].code) || len(o[i].code) == len(o[j].code) && o[i].code < o[j].code
	})
	return
}

// Match is one search result.
type Match struct{ Key, Kind, Name, Parent string }

// Search finds voivodeships, counties and municipalities by name or TERYT code. Polish letters and case are not important.
func (m *Map) Search(q string) (o []Match) {
	g := m.gazetteer()
	name := map[string]string{}
	for _, e := range g {
		name[e.code] = e.name
	}
	q = normal(q)
	for pass := range 2 { // exact names first
		for _, e := range g {
			n := normal(e.name)
			exact := n == q || e.code == q
			if exact == (pass == 0) && (exact || strings.Contains(n, q) || len(q) >= 2 && strings.HasPrefix(e.code, q) && len(e.code) <= len(q)+2) {
				p := ""
				if len(e.code) > 2 {
					p = name[e.code[:2]]
				}
				if len(e.code) == 6 {
					p = name[e.code[:4]] + ", " + p
				}
				o = append(o, Match{e.kind + ":" + e.code, e.kind, e.name, p})
			}
		}
	}
	return
}

// AreaHelp describes the text forms that ParseArea accepts.
const AreaHelp = `poland                        the whole country
county:1404                   a county by TERYT code or name
voivodeship:mazowieckie       a voivodeship
municipality:"Gostynin"       a municipality
gostyniński                   a name alone, if only one area matches
52.43,19.46+10km              a circle around a point, in any form that ParsePoint reads
bbox:500000,490000,520000,505000   E,N,E,N in EPSG:2180, metres`

// ParseArea changes user text into an area.
func (m *Map) ParseArea(s string) (*Area, error) {
	s = strings.TrimSpace(s)
	low := normal(s)
	if low == "poland" || low == "all" {
		return m.byCode("poland", "Poland", "")
	}
	if r, ok := strings.CutPrefix(low, "bbox:"); ok {
		f := strings.Split(r, ",")
		var v [4]float64
		if len(f) != 4 {
			return nil, fmt.Errorf("area %q: bbox needs four numbers: E,N,E,N", s)
		}
		for i := range v {
			var err error
			if v[i], err = strconv.ParseFloat(strings.TrimSpace(f[i]), 64); err != nil {
				return nil, fmt.Errorf("area %q: %q is not a number", s, f[i])
			}
		}
		b := ridgeline.Bounds{MinE: min(v[0], v[2]), MinN: min(v[1], v[3]), MaxE: max(v[0], v[2]), MaxN: max(v[1], v[3])}
		if b.MinE < 100000 || b.MaxE > 900000 || b.MinN < 100000 || b.MaxN > 900000 {
			return nil, fmt.Errorf("area %q: not in Poland; the numbers are metres in EPSG:2180", s)
		}
		return &Area{Key: fmt.Sprintf("bbox:%.0f,%.0f,%.0f,%.0f", b.MinE, b.MinN, b.MaxE, b.MaxN), Name: fmt.Sprintf("%.1f × %.1f km box", (b.MaxE-b.MinE)/1e3, (b.MaxN-b.MinN)/1e3), Bounds: b, m: m}, nil
	}
	if at, rad, ok := cutLast(low, "+"); ok && strings.ContainsAny(at, "0123456789") {
		at, _, _ = cutLast(s, "+") // an error shows the text as the user wrote it
		p, err := ParsePoint(at)
		if err != nil {
			return nil, err
		}
		if !simplePoint.MatchString(at) { // the key has only one form
			lat, lon := p.LatLon()
			at = fmt.Sprintf("%.6f,%.6f", lat, lon)
			p = ridgeline.FromLatLon(math.Round(lat*1e6)/1e6, math.Round(lon*1e6)/1e6)
		}
		k := 1000.0
		num := strings.TrimSuffix(rad, "km")
		if n, ok := strings.CutSuffix(num, "m"); ok {
			num, k = n, 1
		}
		r, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
		if err != nil || !(r > 0) || r*k > 500000 {
			return nil, fmt.Errorf("area %q: %q is not a radius", s, rad)
		}
		r *= k
		return &Area{Key: fmt.Sprintf("%s+%gkm", strings.ReplaceAll(at, " ", ""), r/1000), Name: fmt.Sprintf("%g km around %s", r/1000, at), Bounds: ridgeline.Around(p, r), disc: &p, radius: r, m: m}, nil
	}
	kind, q := "", s
	if k, r, ok := strings.Cut(s, ":"); ok {
		switch normal(k) {
		case "county":
			kind = "county"
		case "voivodeship", "province":
			kind = "voivodeship"
		case "municipality":
			kind = "municipality"
		default:
			return nil, fmt.Errorf("area %q: unknown kind %q; valid forms:\n%s", s, k, AreaHelp)
		}
		q = r
	}
	var hit, exact []Match
	n := normal(q)
	for _, x := range m.Search(q) {
		if kind != "" && x.Kind != kind {
			continue
		}
		hit = append(hit, x)
		if e := normal(x.Name); e == n || strings.HasSuffix(x.Key, ":"+n) {
			exact = append(exact, x)
		}
	}
	if len(exact) == 1 {
		hit = exact
	}
	switch {
	case len(hit) == 0 && kind == "" && locator.MatchString(strings.ToUpper(s)):
		return nil, fmt.Errorf("area %q: a locator needs a radius, for example %s+15km", s, s)
	case len(hit) == 0 && kind == "" && fixLocator(s) != "":
		return nil, fmt.Errorf("area %q: %s. It also needs a radius: %s+15km", s, wrongLocator(s), fixLocator(s))
	case len(hit) == 0:
		return nil, fmt.Errorf("area %q: nothing found; try \"clearhop doctor areas %s\"", s, q)
	case len(hit) > 1:
		var l []string
		for _, x := range hit[:min(6, len(hit))] {
			l = append(l, fmt.Sprintf("  %-22s %s (%s)", x.Key, x.Name, x.Parent))
		}
		return nil, &manyError{fmt.Sprintf("area %q: %d matches, use one of these keys:\n%s", s, len(hit), strings.Join(l, "\n"))}
	}
	_, code, _ := strings.Cut(hit[0].Key, ":")
	return m.byCode(hit[0].Key, hit[0].Name+" "+hit[0].Kind, code)
}

// manyError tells that a name has more than one match.
type manyError struct{ text string }

func (e *manyError) Error() string { return e.text }

// mostWords is the largest number of arguments that ParseAreas joins to one name, such as "municipality: Nowe Miasto nad Pilica".
const mostWords = 6

// ParseAreas reads the arguments of a command. A name with spaces needs no quotes: the longest sequence of arguments that is a
// name or a circle is one area. So "Strzelce Opolskie" is the town, and not Strzelce and the voivodeship.
func (m *Map) ParseAreas(args []string) (o []*Area, err error) {
	for i := 0; i < len(args); {
		var a *Area
		n := min(mostWords, len(args)-i)
		for ; n > 1; n-- {
			var many *manyError
			if a, err = m.ParseArea(strings.Join(args[i:i+n], " ")); err == nil {
				break
			} else if errors.As(err, &many) {
				return nil, err
			}
		}
		if n == 1 {
			if a, err = m.ParseArea(args[i]); err != nil {
				return nil, err
			}
		}
		o = append(o, a)
		i += n
	}
	return o, nil
}

func (m *Map) byCode(key, name, code string) (*Area, error) {
	b := ridgeline.Bounds{MinE: math.Inf(1), MinN: math.Inf(1), MaxE: math.Inf(-1), MaxN: math.Inf(-1)}
	for a := range m.Arcs(ridgeline.Bounds{MaxE: 1e6, MaxN: 1e6}, ridgeline.Municipality, 14) {
		for _, u := range []*ridgeline.Unit{a.Left, a.Right} {
			if u == nil || !strings.HasPrefix(u.Municipality(), code) {
				continue
			}
			for _, p := range a.Points {
				b = b.Union(ridgeline.Bounds{MinE: p.E, MinN: p.N, MaxE: p.E, MaxN: p.N})
			}
			break
		}
	}
	if math.IsInf(b.MinE, 1) {
		return nil, fmt.Errorf("area %s has no boundary", key)
	}
	return &Area{Key: key, Name: name, Bounds: b, code: code, m: m}, nil
}
