package link

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/consi/clearhop/propagation"
	"github.com/consi/clearhop/ridgeline"
)

// Site is one end of a link.
type Site struct {
	Point   ridgeline.Point
	Height  float64 // antenna height above ground, m
	Antenna Antenna
	Azimuth float64 // main direction, degrees from grid north. Only for a Sector or Pattern that does not point at the other site.
	Aimed   bool    // the antenna points exactly at the other site
	Power   float64 // transmitter power, dBm
	Feeder  float64 // loss of cables and connectors, dB
}

// noiseFigure is a typical value of a receiver in dB.
const noiseFigure = 6

// Radio has the settings that both sites use.
type Radio struct {
	GHz       float64
	MHz       float64 // channel bandwidth
	SNR       float64 // signal-to-noise ratio that the modulation needs, dB
	Threshold float64 // receiver sensitivity in dBm; 0 = calculate it from MHz and SNR
	Pol       propagation.Polarization
	Env       propagation.Environment // for the man-made noise below 1 GHz
	Climate   *ridgeline.Climate
	Radius    float64 // effective Earth radius in km, 0 = median from the climate
	Model     Model
	Time      float64 // P1812 and P2001: percentage of the year in which the loss is not higher; 0 = 50
	Trees     Trees
}

func (r *Radio) check() error {
	if !(r.GHz >= .03 && r.GHz <= 100) {
		return fmt.Errorf("frequency %g GHz is not in the range from 0.03 to 100", r.GHz)
	}
	if r.Threshold == 0 && !(r.MHz > 0) {
		return errors.New("give the bandwidth or the receiver sensitivity")
	}
	return nil
}
func (r *Radio) time() float64 {
	if r.Time == 0 {
		return 50
	}
	return r.Time
}

// climateAt returns the outage values and the effective Earth radius at a place.
func (r *Radio) climateAt(p ridgeline.Point) (o propagation.Climate, radius float64, err error) {
	if r.Climate == nil {
		return o, 0, ErrNoClimate
	}
	var v [3]float64
	for i, name := range []string{ridgeline.Rain001, ridgeline.DN65, ridgeline.DN50} {
		var ok bool
		if v[i], ok = r.Climate.At(name, p); !ok {
			return o, 0, fmt.Errorf("%w for %q", ErrNoClimate, name)
		}
	}
	if radius = r.Radius; radius == 0 {
		radius = propagation.EarthRadius(v[2])
	}
	return propagation.Climate{Rain001: v[0], DN1: v[1]}, radius, nil
}

// Sensitivity returns the lowest usable input power at a receiver, in dBm.
func (r *Radio) Sensitivity() float64 {
	if r.Threshold != 0 {
		return r.Threshold
	}
	return propagation.ThermalNoise(r.MHz) + propagation.NoiseFactor(r.GHz, noiseFigure, r.Env) + r.SNR
}

// Direction has the levels of a path in one direction.
type Direction struct {
	TXGain, RXGain float64 // dBi in the direction of the other site
	Received       float64 // dBm
	Threshold      float64 // dBm
	Margin         float64 // dB
}

// Result describes a point-to-point link.
type Result struct {
	Distance     float64 // km
	AzimuthAB    float64 // degrees from grid north
	AzimuthBA    float64
	TiltAB       float64 // degrees, positive upward
	TiltBA       float64
	HeightA      float64 // antenna height above sea level, m
	HeightB      float64
	Radius       float64 // effective Earth radius of the calculation, km
	Profile      []ridgeline.Sample
	Clearance    float64          // smallest free part of the first Fresnel zone: 1 = all free, 0 = line of sight only, below 0 = blocked
	Worst        ridgeline.Sample // the point with the smallest clearance
	Bare         float64          // the clearance without the trees
	Unknown      float64          // part of the path without data
	Sigma        float64          // largest terrain error on the path, m
	Loss         Loss
	AB, BA       Direction
	RainOutage   float64 // percent of the year. The model P2001 gives only the availability, not its parts.
	FadeOutage   float64 // percent of the year, multipath
	WorstMonth   float64 // percent of the worst month, multipath
	Availability float64 // percent of the year
}

// profileStep is the distance between samples in m. The samples are exact heights of 1 m cells, so a path must not skip cells.
const profileStep = 1

// Evaluate calculates a point-to-point link in both directions.
func Evaluate(ctx context.Context, c *ridgeline.Cursor, a, b Site, r Radio) (*Result, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	d := a.Point.Dist(b.Point)
	if d < 10 {
		return nil, errors.New("the sites are less than 10 m apart")
	}
	p, err := c.AppendProfile(ctx, nil, a.Point, b.Point, profileStep)
	if err != nil {
		return nil, err
	}
	n := len(p) - 1
	if !p[0].HasData() || !p[n].HasData() {
		return nil, fmt.Errorf("there is no terrain data at a site: %w", ridgeline.ErrNoData)
	}
	o := &Result{Distance: d / 1000, Profile: p, HeightA: p[0].Terrain + a.Height, HeightB: p[n].Terrain + b.Height, Clearance: math.Inf(1), Bare: math.Inf(1)}
	o.AzimuthAB = azimuth(a.Point, b.Point)
	o.AzimuthBA = math.Mod(o.AzimuthAB+180, 360)
	mid := a.Point.Lerp(b.Point, .5)
	cl, radius, err := r.climateAt(mid)
	if err != nil {
		return nil, err
	}
	drop := d / 2 / (radius * 1000)
	o.TiltAB = (math.Atan((o.HeightB-o.HeightA)/d) - drop) * 180 / math.Pi
	o.TiltBA = (math.Atan((o.HeightA-o.HeightB)/d) - drop) * 180 / math.Pi
	r.Radius, o.Radius = radius, radius
	gab, gba := gain(&a, o.AzimuthAB, o.TiltAB), gain(&b, o.AzimuthBA, o.TiltBA)
	e := newEngine(c, r)
	if o.Loss, err = e.loss(ctx, p, a.Height, b.Height, gab, gba); err != nil {
		return nil, err
	}
	unknown := 0
	for i := range p {
		s := &p[i]
		if !s.HasData() {
			unknown++
			continue
		}
		o.Sigma = math.Max(o.Sigma, s.Sigma)
		if i == 0 || i == n {
			continue
		}
		t := s.Dist / d
		line := o.HeightA + (o.HeightB-o.HeightA)*t - s.Dist*(d-s.Dist)/(2*radius*1000)
		zone := ridgeline.FirstFresnel(s.Dist, d, r.GHz)
		top := s.Surface
		if e.soft[i] {
			top = s.Terrain
		}
		o.Bare = math.Min(o.Bare, (line-top)/zone)
		if r.Trees != NoTrees {
			top = s.Surface
		}
		if f := (line - top) / zone; f < o.Clearance {
			o.Clearance, o.Worst = f, *s
		}
	}
	o.Clearance, o.Bare = math.Min(o.Clearance, 1), math.Min(o.Bare, 1)
	o.Unknown = float64(unknown) / float64(len(p))
	dir := func(tx, rx *Site, gt, gr float64) Direction {
		q := Direction{TXGain: gt, RXGain: gr, Threshold: r.Sensitivity()}
		q.Received = tx.Power - tx.Feeder + gt - o.Loss.Total() + gr - rx.Feeder
		q.Margin = q.Received - q.Threshold
		return q
	}
	o.AB, o.BA = dir(&a, &b, gab, gba), dir(&b, &a, gba, gab)
	lat, _ := mid.LatLon()
	margin := math.Min(o.AB.Margin, o.BA.Margin)
	if r.Model == P2001 {
		// The model gives the loss for a percentage of time, so look for the percentage that has no margin.
		allowed := o.Loss.Total() + margin
		lo, hi := 0., 100.
		for range 24 {
			e.r.Time = (lo + hi) / 2
			l, err := e.loss(ctx, p, a.Height, b.Height, gab, gba)
			if err != nil {
				return nil, err
			}
			if l.Total() <= allowed {
				lo = e.r.Time
			} else {
				hi = e.r.Time
			}
		}
		o.Availability = lo
		return o, nil
	}
	o.RainOutage = propagation.RainOutage(o.Distance, r.GHz, cl.Rain001, margin, r.Pol)
	o.WorstMonth, o.FadeOutage = propagation.MultipathOutage(o.Distance, r.GHz, o.HeightA, o.HeightB, margin, cl, lat)
	o.Availability = math.Max(0, 100-o.RainOutage-o.FadeOutage)
	return o, nil
}

func azimuth(a, b ridgeline.Point) float64 {
	return math.Mod(math.Atan2(b.E-a.E, b.N-a.N)*180/math.Pi+360, 360)
}
func gain(s *Site, az, el float64) float64 {
	if s.Antenna == nil {
		return 0
	}
	if s.Aimed {
		return s.Antenna.Gain(0, 0)
	}
	return s.Antenna.Gain(wrap(az-s.Azimuth), el)
}
