package ridgeline

import (
	"math"
	"testing"
)

// kruger is another way to calculate the projection, with the series of Krüger to the third order (error below 1 mm).
func kruger(z Zone, lat, lon float64) (east, north float64) {
	const n = grsF / (2 - grsF)
	a := grsA / (1 + n) * (1 + n*n/4 + n*n*n*n/64)
	alpha := [3]float64{n/2 - 2*n*n/3 + 5*n*n*n/16, 13*n*n/48 - 3*n*n*n/5, 61 * n * n * n / 240}
	k := 2 * math.Sqrt(n) / (1 + n)
	s, l := math.Sin(lat*math.Pi/180), (lon-z.Meridian)*math.Pi/180
	t := math.Sinh(math.Atanh(s) - k*math.Atanh(k*s))
	xi, eta := math.Atan2(t, math.Cos(l)), math.Atanh(math.Sin(l)/math.Sqrt(1+t*t))
	x, y := xi, eta
	for i, v := range alpha {
		m := 2 * float64(i+1)
		x += v * math.Sin(m*xi) * math.Cosh(m*eta)
		y += v * math.Cos(m*xi) * math.Sinh(m*eta)
	}
	return z.East + z.Scale*a*y, z.North + z.Scale*a*x
}

func TestZones(t *testing.T) {
	for _, z := range []Zone{CS92, {21, .999923, 7500000, 0}, {21, .9996, 500000, 0}} {
		for lat := 48.5; lat <= 55.5; lat += .5 {
			for d := -5.5; d <= 5.5; d += .5 {
				e, n := z.Project(lat, z.Meridian+d)
				e1, n1 := kruger(z, lat, z.Meridian+d)
				if m := math.Hypot(e-e1, n-n1); m > .01 {
					t.Errorf("%v %v,%v: %.4f m different", z, lat, z.Meridian+d, m)
				}
				if a, b := z.LatLon(e, n); math.Hypot(a-lat, b-z.Meridian-d) > 1e-8 {
					t.Errorf("%v %v,%v: the inverse gives %v,%v", z, lat, z.Meridian+d, a, b)
				}
			}
		}
	}
}
