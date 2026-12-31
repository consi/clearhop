package web

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/consi/clearhop/area"
	"github.com/consi/clearhop/link"
	"github.com/consi/clearhop/propagation"
	"github.com/consi/clearhop/ridgeline"
)

type position [2]float64 // E, N

func (p position) point() (ridgeline.Point, error) {
	if !(p[0] >= 0 && p[0] <= 1e6 && p[1] >= 0 && p[1] <= 1e6) {
		return ridgeline.Point{}, errors.New("the point is not in Poland")
	}
	return ridgeline.Point{E: p[0], N: p[1]}, nil
}

type pointResult struct {
	Lat     float64  `json:"lat"`
	Lon     float64  `json:"lon"`
	Terrain *float64 `json:"terrain,omitempty"` // m; missing without data
	Object  float64  `json:"object"`            // m
	Sigma   float64  `json:"sigma"`             // m
	Class   string   `json:"class,omitempty"`
	Survey  string   `json:"survey,omitempty"`
	Unit    string   `json:"unit,omitempty"`
	County  string   `json:"county,omitempty"`
}

func round(v float64, digits int) float64 {
	k := math.Pow10(digits)
	return math.Round(v*k) / k
}

// point describes one place.
func (s *Server) point(_ context.Context, q struct {
	At position `json:"at"`
}) (o pointResult, err error) {
	p, err := q.At.point()
	if err != nil {
		return o, err
	}
	lat, lon := p.LatLon()
	o.Lat, o.Lon = round(lat, 6), round(lon, 6)
	if u := s.m.At(p); u != nil {
		o.Unit, _, _ = strings.Cut(u.Name, " - ")
		i := slices.IndexFunc(s.m.Names(), func(n ridgeline.Name) bool { return n.Code == u.Code[:4] })
		if i >= 0 {
			o.County = s.m.Names()[i].Name
		}
	}
	c := s.st.Cursor()
	defer c.Close()
	v, err := c.At(p)
	if err != nil || !v.HasData() {
		return o, err
	}
	h := round(v.Terrain, 2)
	o.Terrain, o.Object = &h, v.Object
	if !math.IsInf(v.Sigma, 0) {
		o.Sigma = round(v.Sigma, 2)
	}
	src, err := c.SourceAt(p)
	if err != nil {
		return o, err
	}
	o.Survey = fmt.Sprintf("%v %d", src.Kind, src.Year)
	class, err := c.BandAt(ridgeline.LandCover, p)
	if err == nil && class != 0 {
		o.Class = ridgeline.Class(class).String()
	} else if errors.Is(err, ridgeline.ErrNoData) {
		err = nil
	}
	return o, err
}

// forms writes a position in all formats that locate reads.
func (s *Server) forms(_ context.Context, q struct {
	At position `json:"at"`
}) ([]area.Form, error) {
	p, err := q.At.point()
	if err != nil {
		return nil, err
	}
	return area.Forms(p), nil
}

// locate changes text to a position, see area.PointHelp.
func (s *Server) locate(_ context.Context, q struct {
	Text string `json:"text"`
}) (position, error) {
	p, err := area.ParsePoint(q.Text)
	return position{round(p.E, 1), round(p.N, 1)}, err
}

// station is one end of a link.
type station struct {
	At     position `json:"at"`
	Height float64  `json:"height"` // m above ground
	Gain   float64  `json:"gain"`   // dBi
	Power  float64  `json:"power"`  // dBm
	Loss   float64  `json:"loss"`   // dB of cables and connectors
}

// site examines the values and returns a site with an antenna that points at the other end.
func (q *station) site(name string) (o link.Site, err error) {
	if o.Point, err = q.At.point(); err != nil {
		return o, err
	}
	for _, x := range []limit{{"height", q.Height, 0, 500}, {"antenna gain", q.Gain, -20, 80}, {"power", q.Power, -50, 80}, {"cable loss", q.Loss, 0, 100}} {
		if err := x.check(); err != nil {
			return o, fmt.Errorf("site %s: %w", name, err)
		}
	}
	o.Height, o.Antenna, o.Aimed, o.Power, o.Feeder = q.Height, link.Isotropic(q.Gain), true, q.Power, q.Loss
	return o, nil
}

type limit struct {
	name         string
	v, low, high float64
}

func (x limit) check() error {
	if x.v >= x.low && x.v <= x.high {
		return nil
	}
	return fmt.Errorf("%s: the value must be from %g to %g", x.name, x.low, x.high)
}

// linkQuery has the settings of a link.
type linkQuery struct {
	A            station `json:"a"`
	B            station `json:"b"`
	GHz          float64 `json:"ghz"`
	MHz          float64 `json:"mhz"`
	SNR          float64 `json:"snr"`
	Polarization string  `json:"polarization"`
	Noise        string  `json:"noise"` // place of the receivers, for frequencies below 1 GHz: quiet, rural, residential or city
	Model        string  `json:"model"`
	Time         float64 `json:"time"`   // percent of the year, for p1812 and p2001
	Trees        string  `json:"trees"`  // model, solid or none, see link.Trees
	Sector       *sector `json:"sector"` // the antenna of A, if it does not point at B
}

type sector struct {
	Azimuth float64 `json:"azimuth"`
	Tilt    float64 `json:"tilt"` // mechanical, positive = downward
	Skew    float64 `json:"skew"` // rotation around the main direction, positive = clockwise from behind
	antenna
}

// mounted returns the antenna of a sector with a gain.
func (s *sector) mounted(peak float64) link.Antenna {
	return link.Mounted{Antenna: s.pattern(peak), Down: s.Tilt, Skew: s.Skew}
}

func (s *sector) check() error {
	for _, v := range []float64{s.Azimuth, s.Tilt, s.Skew} {
		if !(v >= -360 && v <= 360) {
			return errors.New("the angles of the sector must be from -360 to 360 degrees")
		}
	}
	if len(s.H) != 360 || len(s.V) != 360 {
		return errors.New("the antenna needs 360 values for each plane")
	}
	return nil
}

type linkResult struct {
	Distance     float64    `json:"distance"` // km
	Azimuth      [2]float64 `json:"azimuth"`
	Tilt         [2]float64 `json:"tilt"`
	Height       [2]float64 `json:"height"`   // antennas above sea level, m
	Received     float64    `json:"received"` // at B, dBm
	Threshold    float64    `json:"threshold"`
	Margin       float64    `json:"margin"`    // of the weaker direction
	Up           float64    `json:"up"`        // received at A, dBm
	Clearance    float64    `json:"clearance"` // 1 = the first Fresnel zone is free
	Bare         float64    `json:"bare"`      // the clearance without trees
	Worst        float64    `json:"worst"`     // position of the smallest clearance, m
	Unknown      float64    `json:"unknown"`   // part of the path without data
	Sigma        float64    `json:"sigma"`
	FreeSpace    float64    `json:"freeSpace"`
	Diffraction  float64    `json:"diffraction"`
	Foliage      float64    `json:"foliage"`
	Gas          float64    `json:"gas"`
	ModelLoss    float64    `json:"modelLoss"`
	Trees        float64    `json:"trees"` // m
	Rain         float64    `json:"rain"`  // percent of the year
	Fade         float64    `json:"fade"`
	Availability float64    `json:"availability"`
	Radius       float64    `json:"radius"` // effective Earth radius, km
	Profile      profile    `json:"profile"`
}

// profile has one value for each interval of the path: the sample with the highest surface. The lists have the differences to the
// value before, because a user who moves a site gets many profiles, and small whole numbers are short and fast to write.
type profile struct {
	At      []int  `json:"at"`      // m
	Terrain []int  `json:"terrain"` // 0.1 m above sea level
	Object  []int  `json:"object"`  // 0.1 m
	Kind    string `json:"kind"`    // one letter for each sample: g ground, t trees, b building, w water, - no data
}

const (
	profilePoints = 600
	maxDistance   = 150e3 // m
)

// radio reads the settings that all calculations have.
func (s *Server) radio(ghz float64, polarization, noise, model string, time float64, trees string) (r link.Radio, err error) {
	r = link.Radio{GHz: ghz, Time: time}
	switch trees {
	case "", "model":
	case "solid":
		r.Trees = link.SolidTrees
	case "none":
		r.Trees = link.NoTrees
	default:
		return r, fmt.Errorf("unknown value %q for the trees", trees)
	}
	switch noise {
	case "quiet":
		r.Env = propagation.QuietRural
	case "", "rural":
		r.Env = propagation.Rural
	case "residential":
		r.Env = propagation.Residential
	case "city":
		r.Env = propagation.City
	default:
		return r, fmt.Errorf("unknown noise %q", noise)
	}
	if polarization == "v" {
		r.Pol = propagation.Vertical
	}
	switch model {
	case "", "budget":
	case "p1812":
		r.Model = link.P1812
	case "p2001":
		r.Model = link.P2001
	default:
		return r, fmt.Errorf("unknown model %q", model)
	}
	if r.Model != link.Budget && !(time > 0 && time <= 100) {
		return r, errors.New("the time must be more than 0 and not more than 100 %")
	}
	if r.Climate, err = s.st.Climate(); errors.Is(err, ridgeline.ErrNoData) {
		err = fmt.Errorf("%w; run \"clearhop doctor climate\"", link.ErrNoClimate)
	}
	return r, err
}

// link calculates a link between two points.
func (s *Server) link(ctx context.Context, q linkQuery) (*linkResult, error) {
	v, c, err := s.evaluate(ctx, q)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	o := &linkResult{
		Distance: v.Distance, Azimuth: [2]float64{v.AzimuthAB, v.AzimuthBA}, Tilt: [2]float64{v.TiltAB, v.TiltBA}, Height: [2]float64{v.HeightA, v.HeightB},
		Received: v.AB.Received, Threshold: v.AB.Threshold, Margin: math.Min(v.AB.Margin, v.BA.Margin), Up: v.BA.Received, Clearance: v.Clearance, Bare: v.Bare, Worst: v.Worst.Dist, Unknown: v.Unknown, Sigma: v.Sigma,
		FreeSpace: v.Loss.FreeSpace, Diffraction: v.Loss.Diffraction, Foliage: v.Loss.Foliage, Gas: v.Loss.Gas, ModelLoss: v.Loss.Model, Trees: v.Loss.Trees,
		Rain: v.RainOutage, Fade: v.FadeOutage, Availability: v.Availability, Radius: v.Radius,
	}
	if math.IsNaN(o.Margin) || math.IsInf(o.Margin, 0) || math.IsInf(o.Clearance, 0) || math.IsInf(o.Sigma, 0) {
		return nil, errors.New("the path has too few places with data")
	}
	o.Profile, err = shorten(c, v.Profile)
	return o, err
}

// evaluate does the calculation. The cursor stays open for more questions about the path.
func (s *Server) evaluate(ctx context.Context, q linkQuery) (*link.Result, *ridgeline.Cursor, error) {
	from, e1 := q.A.site("A")
	to, e2 := q.B.site("B")
	if err := errors.Join(e1, e2, limit{"bandwidth", q.MHz, .0001, 10000}.check(), limit{"signal-to-noise ratio", q.SNR, -30, 60}.check()); err != nil {
		return nil, nil, err
	}
	if from.Point.Dist(to.Point) > maxDistance {
		return nil, nil, fmt.Errorf("the path is longer than %g km", maxDistance/1000)
	}
	r, err := s.radio(q.GHz, q.Polarization, q.Noise, q.Model, q.Time, q.Trees)
	if err != nil {
		return nil, nil, err
	}
	r.MHz, r.SNR = q.MHz, q.SNR
	if q.Sector != nil {
		if err := q.Sector.check(); err != nil {
			return nil, nil, err
		}
		from.Antenna, from.Azimuth, from.Aimed = q.Sector.mounted(q.A.Gain), q.Sector.Azimuth, false
	}
	c := s.st.Cursor()
	v, err := link.Evaluate(ctx, c, from, to, r)
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return v, c, nil
}

// shorten reduces a profile to a size that a screen can show.
func shorten(c *ridgeline.Cursor, p []ridgeline.Sample) (o profile, err error) {
	kind := make([]byte, 0, profilePoints+2)
	o.At, o.Terrain, o.Object = make([]int, 0, profilePoints+2), make([]int, 0, profilePoints+2), make([]int, 0, profilePoints+2)
	var last [3]int
	add := func(s *ridgeline.Sample) error {
		k := byte('g')
		if !s.HasData() {
			k = '-'
		} else {
			class, err := c.BandAt(ridgeline.LandCover, s.Point)
			if err != nil && !errors.Is(err, ridgeline.ErrNoData) {
				return err
			}
			switch cl := ridgeline.Class(class); {
			case cl == ridgeline.ClassWater:
				k = 'w'
			case s.Object > 0 && (cl == ridgeline.ClassBuilding || cl == ridgeline.ClassUrban || cl == ridgeline.ClassUnknown):
				k = 'b'
			case s.Object > 0:
				k = 't'
			}
		}
		v := [3]int{int(math.Round(s.Dist)), int(math.Round(s.Terrain * 10)), int(math.Round(s.Object * 10))}
		o.At, o.Terrain, o.Object = append(o.At, v[0]-last[0]), append(o.Terrain, v[1]-last[1]), append(o.Object, v[2]-last[2])
		last = v
		kind = append(kind, k)
		return nil
	}
	n := len(p) - 1
	step := max(1, (n+profilePoints-1)/profilePoints)
	if err := add(&p[0]); err != nil {
		return o, err
	}
	for i := 1; i < n; i += step {
		best := i
		for j := i; j < min(i+step, n); j++ {
			if p[j].HasData() && (!p[best].HasData() || p[j].Surface > p[best].Surface) {
				best = j
			}
		}
		if err := add(&p[best]); err != nil {
			return o, err
		}
	}
	err = add(&p[n])
	o.Kind = string(kind)
	return o, err
}
