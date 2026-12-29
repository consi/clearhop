package ridgeline

import (
	"context"
	"errors"
	"math"
)

// Status is the answer to "does this path clear the terrain?".
type Status uint8

const (
	Unknown   Status = iota // part of the path has no data
	Clear                   // clear even if heights are off by the margin
	Uncertain               // depends on errors of the data or on rounding in the file
	Blocked                 // blocked even with the margin in the link's favour
)

func (s Status) String() string { return [...]string{"unknown", "clear", "uncertain", "blocked"}[s&3] }

// Path is a radio path between two antennas.
type Path struct {
	A, B    Point
	HA, HB  float64 // antenna heights above sea level, metres
	FreqGHz float64
	K       float64 // effective Earth radius factor, default 4/3
	Fresnel float64 // required fraction of the first Fresnel zone; 0 selects 0.6, negative means none
	Sigmas  float64 // safety margin in standard deviations of the data; 0 selects 1, negative means none
	Skip    float64 // metres ignored next to each antenna; 0 selects 20, negative means none
}

func pick(v, def float64) float64 {
	if v == 0 {
		return def
	}
	return math.Max(v, 0)
}

// FirstFresnel returns the first Fresnel zone radius in metres at d1 of d metres.
func FirstFresnel(d1, d, freqGHz float64) float64 {
	if d <= 0 {
		return 0
	}
	return 17.32 * math.Sqrt(math.Max(0, d1*(d-d1))/1e3/d/freqGHz)
}

// Clearance is the result of Cursor.Clearance.
type Clearance struct {
	Status Status
	At     float64 // metres from A to the first obstruction or gap in the data, NaN when clear
	Margin float64 // metres of safety margin applied
}

type ray struct {
	d, h0, dh, bulge, fz, skip float64
	x0, y0, dx, dy             float64 // in cells of the current tile
}

// need is the lowest height, in cm, that obstructs the path at fraction t.
func (l *ray) need(t float64) float64 {
	q := t * (1 - t)
	return l.h0 + l.dh*t - l.bulge*q - l.fz*math.Sqrt(math.Max(q, 0))
}

type span struct {
	id     TileID
	t0, t1 float64
}

// Clearance examines a path. It uses the maximum pyramid first, and it decodes a block only if the pyramid gives no answer.
func (c *Cursor) Clearance(ctx context.Context, p Path) (Clearance, error) {
	o := Clearance{At: math.NaN()}
	d := p.A.Dist(p.B)
	if !(p.FreqGHz > 0) || !(d > 0) || math.IsInf(d, 0) {
		return o, errors.New("ridgeline: path needs two different points and a positive frequency")
	}
	k := pick(p.K, 4./3)
	if k == 0 {
		k = 4. / 3
	}
	l := ray{d: d, h0: p.HA * 100, dh: (p.HB - p.HA) * 100, bulge: 100 * d * d / 1e6 / (12.75 * k), fz: pick(p.Fresnel, .6) * 1732 * math.Sqrt(d/1000/p.FreqGHz), skip: pick(p.Skip, 20)}
	var buf [8]span
	spans := buf[:0]
	sigma := 0.0
	gap := math.Inf(1)
	var rerr error
	walk(p.A.E+.5, p.A.N+.5, p.B.E-p.A.E, p.B.N-p.A.N, TileSize, 0, 1, func(x, y int, t0, t1 float64) bool {
		r, err := c.tile(TileID{x, y})
		if errors.Is(err, ErrNoData) {
			gap = math.Min(gap, t0)
			return true
		}
		if err != nil {
			rerr = err
			return false
		}
		spans = append(spans, span{TileID{x, y}, t0, t1})
		l.enter(r, p)
		walk(l.x0, l.y0, l.dx, l.dy, BlockSize, t0, t1, func(x, y int, b0, b1 float64) bool {
			if x < 0 || y < 0 || x >= r.w || y >= r.h {
				return true
			}
			q := y*r.w + x
			for _, i := range [2]uint8{r.src.a[q], r.src.b[q]} {
				if i == noSecond {
					continue
				}
				if s := &r.src.src[i]; s.Kind != NoData {
					sigma = math.Max(sigma, s.sigmaSurface())
				}
			}
			if v := r.src.errCode[q]; v != 255 {
				sigma = math.Max(sigma, decodeSigma(v))
			} else {
				for i := math.Ceil(b0 * d / 4); i <= b1*d/4; i++ {
					u := i * 4 / d
					cx, cy := int(l.x0+l.dx*u)-x*BlockSize, int(l.y0+l.dy*u)-y*BlockSize
					if cx >= 0 && cy >= 0 && cx < BlockSize && cy < BlockSize && r.src.src[r.src.id(q, cx, cy)].Kind == NoData {
						gap = math.Min(gap, u)
						break
					}
				}
			}
			return true
		})
		return true
	})
	if rerr != nil {
		return o, rerr
	}
	m := pick(p.Sigmas, 1) * sigma
	o.Margin = m / 100
	scan := func(margin float64, lower bool) (float64, error) {
		for _, s := range spans {
			r, err := c.tile(s.id)
			if err != nil {
				return 0, err
			}
			l.enter(r, p)
			q := l
			q.h0 -= margin
			hit, err := c.scan(ctx, r, &q, 0, s.t0, s.t1, lower)
			if err != nil || !math.IsNaN(hit) {
				return hit * d, err
			}
		}
		return math.NaN(), nil
	}
	hit, err := scan(m, false)
	if err != nil {
		return o, err
	}
	if math.IsNaN(hit) {
		if o.Status = Clear; !math.IsInf(gap, 1) {
			o.Status, o.At = Unknown, gap*d
		}
		return o, nil
	}
	o.Status, o.At = Uncertain, hit
	sure, err := scan(-m, true)
	if err != nil {
		return o, err
	}
	if !math.IsNaN(sure) {
		o.Status, o.At = Blocked, sure
	} else if !math.IsInf(gap, 1) {
		o.Status, o.At = Unknown, gap*d
	}
	return o, nil
}
func (l *ray) enter(r *tile, p Path) {
	l.x0, l.y0 = p.A.E-float64(r.e0)+.5, float64(r.n0)-p.A.N+.5
	l.dx, l.dy = p.B.E-p.A.E, p.A.N-p.B.N
}

// walk calls f for each square with the side s that the path crosses between t0 and t1.
func walk(x0, y0, dx, dy, s, t0, t1 float64, f func(x, y int, t0, t1 float64) bool) {
	for t := t0; t < t1; {
		n, X, Y := next(x0, y0, dx, dy, s, t, t1)
		if !f(X, Y, t, n) {
			return
		}
		t = n
	}
}
func next(x0, y0, dx, dy, s, t, t1 float64) (n float64, x, y int) {
	const eps = 1e-8
	X, Y := math.Floor((x0+dx*(t+eps))/s), math.Floor((y0+dy*(t+eps))/s)
	n = t1
	if dx > 0 {
		n = math.Min(n, ((X+1)*s-x0)/dx)
	} else if dx < 0 {
		n = math.Min(n, (X*s-x0)/dx)
	}
	if dy > 0 {
		n = math.Min(n, ((Y+1)*s-y0)/dy)
	} else if dy < 0 {
		n = math.Min(n, (Y*s-y0)/dy)
	}
	if n <= t {
		n = t + eps
	}
	return n, int(X), int(Y)
}

var pyramidLevels = [4]int{1024, 256, 64, 16}

// scan returns the position of the first obstruction between t0 and t1, or NaN if there is none.
func (c *Cursor) scan(ctx context.Context, r *tile, l *ray, lv int, t0, t1 float64, lower bool) (float64, error) {
	S := pyramidLevels[lv]
	for t := t0; t < t1; {
		n, X, Y := next(l.x0, l.y0, l.dx, l.dy, float64(S), t, t1)
		if X < 0 || Y < 0 || X*S >= r.w*BlockSize || Y*S >= r.h*BlockSize {
			t = n
			continue
		}
		var mx, pa, pb float64
		switch lv {
		case 0:
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			mx = float64(r.max1024[Y*r.w1024+X])
		case 1:
			mx = float64(r.max256[Y*r.w256+X])
		default:
			bx, by := X*S/BlockSize, Y*S/BlockSize
			e := r.maxCell(by*r.w + bx)
			mx = float64(e.mx)
			if lv == 3 {
				mx -= float64(int32(e.q>>(4*(Y%4*4+X%4))&15) * e.st)
			}
			f := func(u float64) float64 {
				return float64(e.gx)*(l.x0+l.dx*u-float64(bx*BlockSize)) + float64(e.gy)*(l.y0+l.dy*u-float64(by*BlockSize))
			}
			pa, pb = f(t), f(n)
		}
		// the lowest height of the ray in this piece: the ends of the line, the largest Earth bulge and the largest Fresnel radius
		m := math.Max(t, math.Min(n, .5))
		q := m * (1 - m)
		cut := l.bulge*q + l.fz*math.Sqrt(math.Max(q, 0))
		if mx > math.Min(l.h0+l.dh*t-pa, l.h0+l.dh*n-pb)-cut {
			if lv < 3 {
				if hit, err := c.scan(ctx, r, l, lv+1, t, n, lower); err != nil || !math.IsNaN(hit) {
					return hit, err
				}
			} else {
				// Visit each 1 m cell on the path, also a cell where the path crosses only a corner.
				for u := t; u < n; {
					v, x, y := next(l.x0, l.y0, l.dx, l.dy, 1, u, n)
					u0 := u
					u = v
					if v*l.d < l.skip || (1-u0)*l.d < l.skip {
						continue
					}
					x, y = min(max(x, 0), r.w*BlockSize-1), min(max(y, 0), r.h*BlockSize-1)
					b, err := c.load(r, y/BlockSize*r.w+x/BlockSize)
					if err != nil {
						return 0, err
					}
					h := b.Surface(x%BlockSize, y%BlockSize)
					if lower {
						h -= b.slack(x%BlockSize, y%BlockSize)
					}
					if float64(h) > math.Min(l.need(u0), l.need(v)) && b.Source(x%BlockSize, y%BlockSize).Kind != NoData {
						return u0, nil
					}
				}
			}
		}
		t = n
	}
	return math.NaN(), nil
}
