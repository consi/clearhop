package area

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/consi/clearhop/ridgeline"
)

// PointHelp describes the text forms that ParsePoint accepts.
const PointHelp = `52.4321, 19.4621                       latitude and longitude in degrees
52°25'55.6"N 19°27'43.6"E              degrees, minutes and seconds
52°25.926'N 19°27.726'E                degrees and minutes
533500, 506500                         E, N in EPSG:2180 (PL-1992)
5811000, 7327000                       X (north), Y (east) in PL-2000, EPSG:2176 to 2179
34U 395400 5810300                     UTM, zones 33 to 35
JO92RK                                 Maidenhead locator, the centre of the square
geo:52.4321,19.4621                    also an address from Google Maps or OpenStreetMap`

var errPoint = errors.New(`use latitude and longitude (52.4321, 19.4621 or 52°25'55"N 19°27'43"E), E, N in EPSG:2180, PL-2000, UTM (34U 395400 5810300) or a locator (JO92RK)`)

var (
	simplePoint = regexp.MustCompile(`^\s*\d+(\.\d+)?\s*,\s*\d+(\.\d+)?\s*$`)
	commas      = regexp.MustCompile(`^([+-]?\d+),(\d+)[,;\s]+([+-]?\d+),(\d+)$`)
	locator     = regexp.MustCompile(`^[A-R]{2}[0-9]{2}([A-X]{2}([0-9]{2}([A-X]{2})?)?)?$`)
	utm         = regexp.MustCompile(`^(33|34|35)\s*[TUV]?[\s,]+(\d{6}(?:\.\d+)?)\s*(?:M?\s*E)?[\s,]+(\d{7}(?:\.\d+)?)\s*(?:M?\s*N)?$`)
	token       = regexp.MustCompile(`\d+(?:\.\d+)?|[NSEW]|[-+°'":,;/\s]|.`)
	links       = []*regexp.Regexp{
		regexp.MustCompile(`!3d(-?\d+(?:\.\d+)?)!4d(-?\d+(?:\.\d+)?)`), // the place, and not the centre of the map
		regexp.MustCompile(`[?&]mlat=(-?\d+(?:\.\d+)?)&mlon=(-?\d+(?:\.\d+)?)`),
		regexp.MustCompile(`[?&](?:q|query|ll|sll|daddr|destination|center)=(?:loc:)?(-?\d+(?:\.\d+)?),\s*(-?\d+(?:\.\d+)?)`),
		regexp.MustCompile(`@(-?\d+(?:\.\d+)?),(-?\d+(?:\.\d+)?)`),
		regexp.MustCompile(`#map=[\d.]+/(-?\d+(?:\.\d+)?)/(-?\d+(?:\.\d+)?)`),
		regexp.MustCompile(`/(-?\d+\.\d+),\+?(-?\d+\.\d+)(?:[/?]|$)`),
		regexp.MustCompile(`^geo:(-?\d+(?:\.\d+)?),(-?\d+(?:\.\d+)?)`),
	}
	marks = strings.NewReplacer("′", "'", "’", "'", "‘", "'", "ʹ", "'", "`", "'", "´", "'", "″", `"`, "”", `"`, "“", `"`, "„", `"`, "ʺ", `"`, "''", `"`, "º", "°", "˚", "°", "−", "-", "–", "-", "\u00a0", " ")
)

// pl2000 returns the projection of a PL-2000 zone. The first digit of the easting is the number of the zone, 5 to 8.
func pl2000(zone int) ridgeline.Zone {
	return ridgeline.Zone{Meridian: float64(3 * zone), Scale: .999923, East: float64(zone)*1e6 + 500000}
}

func utmZone(zone int) ridgeline.Zone {
	return ridgeline.Zone{Meridian: float64(6*zone - 183), Scale: .9996, East: 500000}
}

func inPoland(lat, lon float64) bool {
	return lat >= 48.5 && lat <= 55.5 && lon >= 13.5 && lon <= 24.5
}

// ParsePoint reads a position in one of the forms of PointHelp.
func ParsePoint(s string) (ridgeline.Point, error) {
	fail := func(err error) (ridgeline.Point, error) {
		if len(s) > 80 {
			s = s[:80]
		}
		return ridgeline.Point{}, fmt.Errorf("point %q: %w", s, err)
	}
	degrees := func(lat, lon float64) (ridgeline.Point, error) {
		if !inPoland(lat, lon) {
			return fail(errors.New("not in Poland"))
		}
		return ridgeline.FromLatLon(lat, lon), nil
	}
	if len(s) > 4000 {
		return fail(errPoint)
	}
	t := strings.TrimSpace(s)
	if low := strings.ToLower(t); strings.Contains(low, "://") || strings.HasPrefix(low, "geo:") {
		if u, err := url.PathUnescape(t); err == nil {
			t = u
		}
		for _, r := range links {
			if m := r.FindStringSubmatch(t); m != nil {
				lat, _ := strconv.ParseFloat(m[1], 64)
				lon, _ := strconv.ParseFloat(m[2], 64)
				return degrees(lat, lon)
			}
		}
		return fail(errors.New("the address has no position; open it and copy the position or the complete address"))
	}
	t = strings.ToUpper(marks.Replace(t))
	if locator.MatchString(t) {
		return degrees(fromLocator(t))
	}
	if m := utm.FindStringSubmatch(t); m != nil {
		zone, _ := strconv.Atoi(m[1])
		e, _ := strconv.ParseFloat(m[2], 64)
		n, _ := strconv.ParseFloat(m[3], 64)
		return degrees(utmZone(zone).LatLon(e, n))
	}
	if m := commas.FindStringSubmatch(t); m != nil { // decimal commas
		t = m[1] + "." + m[2] + " " + m[3] + "." + m[4]
	}
	a, b, named, ok := pair(t)
	switch {
	case !ok && fixLocator(t) != "":
		return fail(errors.New(wrongLocator(t)))
	case !ok:
		return fail(errPoint)
	case named || math.Abs(a) <= 180 && math.Abs(b) <= 180:
		if !named && !inPoland(a, b) && inPoland(b, a) { // longitude first, as in GeoJSON
			a, b = b, a
		}
		return degrees(a, b)
	case a > 100000 && a < 900000 && b > 100000 && b < 900000:
		return ridgeline.Point{E: a, N: b}, nil
	}
	for _, x := range [2][2]float64{{a, b}, {b, a}} { // the official sequence is X, thus north, and then Y
		zone := int(x[1] / 1e6)
		if zone < 5 || zone > 8 || x[0] < 5.3e6 || x[0] > 6.2e6 || math.Abs(x[1]-float64(zone)*1e6-500000) > 250000 {
			continue
		}
		if lat, lon := pl2000(zone).LatLon(x[1], x[0]); inPoland(lat, lon) {
			return ridgeline.FromLatLon(lat, lon), nil
		}
	}
	return fail(errors.New("not in Poland"))
}

// pair reads two numbers or two angles. With the letters N and E, a is the latitude.
func pair(s string) (a, b float64, named, ok bool) {
	var part [2][]float64 // numbers
	var letter [2]string
	var degree [2]bool
	k, sign, signs := 0, 1., [2]float64{1, 1}
	list := token.FindAllString(s, -1)
	var numbers []float64
	letters, circles := 0, 0
	for _, x := range list {
		switch {
		case strings.Contains("NSEW", x):
			letters++
		case x == "°":
			circles++
		}
	}
	prefix := len(list) > 0 && strings.Contains("NSEW", list[0])
	if letters != 0 && letters != 2 || circles != 0 && circles != 2 {
		return
	}
	for _, x := range list {
		switch c := x[0]; {
		case c >= '0' && c <= '9':
			v, err := strconv.ParseFloat(x, 64)
			if err != nil {
				return
			}
			if letters == 0 && circles == 2 && degree[0] && k == 0 && len(part[0]) > 0 && nextIsDegree(list, len(numbers)) {
				k = 1
			}
			if len(part[k]) == 0 {
				signs[k] = sign
			} else if sign < 0 {
				return
			}
			part[k], numbers, sign = append(part[k], v), append(numbers, v), 1
		case strings.Contains("NSEW", x):
			if prefix && letter[0] != "" || !prefix && k == 1 && len(part[1]) == 0 {
				if k == 1 {
					return
				}
				k = 1
			}
			if letter[k] != "" {
				return
			}
			if letter[k] = x; !prefix {
				k = min(1, k+1)
			}
		case x == "°":
			degree[k] = true
		case c == '-':
			sign = -1
		case strings.ContainsAny(x, "+'\":,;/ \t\r\n"):
		default:
			return
		}
	}
	if letters == 0 && circles == 0 {
		n := len(numbers)
		if n != 2 && n != 4 && n != 6 {
			return
		}
		part[0], part[1] = numbers[:n/2], numbers[n/2:]
		if n == 2 && strings.Count(s, "-") > 0 {
			return // a negative number is never in Poland
		}
	}
	var v [2]float64
	for i, l := range part {
		if len(l) == 0 || len(l) > 3 {
			return
		}
		for j, x := range l {
			if j > 0 && x >= 60 || j < len(l)-1 && x != math.Trunc(x) {
				return
			}
			v[i] += x / math.Pow(60, float64(j))
		}
		v[i] *= signs[i]
		if letter[i] == "S" || letter[i] == "W" {
			v[i] = -v[i]
		}
	}
	if letters == 0 {
		return v[0], v[1], false, true
	}
	north := func(l string) bool { return l == "N" || l == "S" }
	if letter[0] == "" || letter[1] == "" || north(letter[0]) == north(letter[1]) {
		return
	}
	if !north(letter[0]) {
		v[0], v[1] = v[1], v[0]
	}
	return v[0], v[1], true, true
}

// nextIsDegree reports whether a degree sign follows the number with an index.
func nextIsDegree(list []string, index int) bool {
	for i, x := range list {
		if x[0] < '0' || x[0] > '9' {
			continue
		}
		if index--; index < 0 {
			for _, y := range list[i+1:] {
				if strings.TrimSpace(y) != "" {
					return y == "°"
				}
			}
			return false
		}
	}
	return false
}

// fixLocator corrects a locator that has 0 for O, or 1 for I, or the reverse. It returns nothing if this does not give a locator.
func fixLocator(s string) string {
	b := []byte(strings.ToUpper(strings.TrimSpace(s)))
	if len(b) < 4 || b[0] < 'A' || b[1] < 'A' || locator.Match(b) {
		return ""
	}
	for i, c := range b {
		if letter := i%4 < 2; letter && c == '0' {
			b[i] = 'O'
		} else if letter && c == '1' {
			b[i] = 'I'
		} else if !letter && c == 'O' {
			b[i] = '0'
		} else if !letter && (c == 'I' || c == 'L') {
			b[i] = '1'
		}
	}
	if !locator.Match(b) {
		return ""
	}
	return string(b)
}

func wrongLocator(s string) string {
	return fmt.Sprintf("did you mean the locator %s? The letter O and the digit 0 look the same, and so do I and 1", fixLocator(s))
}

// fromLocator returns the centre of a square.
func fromLocator(s string) (lat, lon float64) {
	lon, lat = -180, -90
	w := 20. // degrees of longitude; a square has half of them in latitude
	for i := 0; i < len(s); i += 2 {
		first := byte('A')
		switch {
		case i%4 == 2:
			first, w = '0', w/10
		case i > 0:
			w /= 24
		}
		lon += float64(s[i]-first) * w
		lat += float64(s[i+1]-first) * w / 2
	}
	return lat + w/4, lon + w/2
}

func toLocator(lat, lon float64) string {
	var o []byte
	x, y, w := lon+180, lat+90, 20.
	for i := range 5 {
		first := byte('A')
		switch {
		case i%2 == 1:
			first, w = '0', w/10
		case i > 0:
			w /= 24
		}
		a, b := math.Floor(x/w), math.Floor(y/(w/2))
		x, y = x-a*w, y-b*w/2
		o = append(o, first+byte(a), first+byte(b))
	}
	return string(o)
}

// Form is a position as text.
type Form struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Text string `json:"text"`
}

// Forms writes a position in all forms that ParsePoint reads.
func Forms(p ridgeline.Point) []Form {
	lat, lon := p.LatLon()
	angle := func(v float64, parts int, letter string) string {
		if parts == 2 {
			m := math.Round(v * 60 * 1e4) // 0.0001 minutes
			return fmt.Sprintf("%d°%07.4f'%s", int(m/6e5), math.Mod(m, 6e5)/1e4, letter)
		}
		s := math.Round(v * 3600 * 100)
		return fmt.Sprintf(`%d°%02d'%05.2f"%s`, int(s/36e4), int(math.Mod(s, 36e4)/6e3), math.Mod(s, 6e3)/100, letter)
	}
	zone := max(5, min(8, int(math.Round(lon/3))))
	y, x := pl2000(zone).Project(lat, lon)
	number := int(lon/6) + 31
	e, n := utmZone(number).Project(lat, lon)
	return []Form{
		{"degrees", "Degrees", fmt.Sprintf("%.6f, %.6f", lat, lon)},
		{"seconds", "Degrees, minutes, seconds", angle(lat, 3, "N") + " " + angle(lon, 3, "E")},
		{"minutes", "Degrees, minutes", angle(lat, 2, "N") + " " + angle(lon, 2, "E")},
		{"2180", "PL-1992, EPSG:2180: E, N", fmt.Sprintf("%.1f, %.1f", p.E, p.N)},
		{"2000", "PL-2000: X, Y", fmt.Sprintf("%.1f, %.1f", x, y)},
		{"utm", "UTM", fmt.Sprintf("%dU %.1f %.1f", number, e, n)},
		{"locator", "Locator", toLocator(lat, lon)},
	}
}

func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}
