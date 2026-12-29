package ridgeline

import (
	"fmt"
	"math"
)

// Point is a position in EPSG:2180, metres.
type Point struct{ E, N float64 }

func (p Point) String() string { return fmt.Sprintf("E %.1f N %.1f", p.E, p.N) }

// Dist returns the distance to q in metres.
func (p Point) Dist(q Point) float64 { return math.Hypot(p.E-q.E, p.N-q.N) }

// Lerp returns the point at fraction t of the way from p to q.
func (p Point) Lerp(q Point, t float64) Point { return Point{p.E + (q.E-p.E)*t, p.N + (q.N-p.N)*t} }

// Bounds is an axis-aligned rectangle in EPSG:2180, metres.
type Bounds struct{ MinE, MinN, MaxE, MaxN float64 }

// Around returns the square of the given half side centred on p.
func Around(p Point, r float64) Bounds { return Bounds{p.E - r, p.N - r, p.E + r, p.N + r} }

// Contains reports whether p lies inside b.
func (b Bounds) Contains(p Point) bool {
	return p.E >= b.MinE && p.E <= b.MaxE && p.N >= b.MinN && p.N <= b.MaxN
}

// Intersects reports whether b and c overlap.
func (b Bounds) Intersects(c Bounds) bool {
	return b.MinE <= c.MaxE && c.MinE <= b.MaxE && b.MinN <= c.MaxN && c.MinN <= b.MaxN
}

// Union returns the smallest rectangle holding both.
func (b Bounds) Union(c Bounds) Bounds {
	return Bounds{min(b.MinE, c.MinE), min(b.MinN, c.MinN), max(b.MaxE, c.MaxE), max(b.MaxN, c.MaxN)}
}

const (
	grsA = 6378137.0
	grsF = 1 / 298.257222101
	k0   = .9993
)

// FromLatLon converts WGS84/ETRS89 degrees to EPSG:2180.
func FromLatLon(lat, lon float64) Point {
	lat, lon = lat*math.Pi/180, lon*math.Pi/180
	const e2 = grsF * (2 - grsF)
	const ep = e2 / (1 - e2)
	s, c := math.Sincos(lat)
	t := s / c
	nu := grsA / math.Sqrt(1-e2*s*s)
	T, C, A := t*t, ep*c*c, (lon-19*math.Pi/180)*c
	M := grsA * ((1-e2/4-3*e2*e2/64-5*e2*e2*e2/256)*lat - (3*e2/8+3*e2*e2/32+45*e2*e2*e2/1024)*math.Sin(2*lat) +
		(15*e2*e2/256+45*e2*e2*e2/1024)*math.Sin(4*lat) - 35*e2*e2*e2/3072*math.Sin(6*lat))
	return Point{
		E: 500000 + k0*nu*(A+(1-T+C)*A*A*A/6+(5-18*T+T*T+72*C-58*ep)*math.Pow(A, 5)/120),
		N: -5300000 + k0*(M+nu*t*(A*A/2+(5-T+9*C+4*C*C)*math.Pow(A, 4)/24+(61-58*T+T*T+600*C-330*ep)*math.Pow(A, 6)/720)),
	}
}

// LatLon converts p to WGS84/ETRS89 degrees.
func (p Point) LatLon() (lat, lon float64) {
	lat, lon = 52, 19
	for range 30 {
		q := FromLatLon(lat, lon)
		dn, de := p.N-q.N, p.E-q.E
		lat += dn / 6371000 * 180 / math.Pi
		lon += de / 6371000 * 180 / math.Pi / math.Cos(lat*math.Pi/180)
		if math.Abs(dn)+math.Abs(de) < 1e-4 {
			break
		}
	}
	return
}
