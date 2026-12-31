package link

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/consi/clearhop/propagation"
	"github.com/consi/clearhop/ridgeline"
)

// Model selects how to calculate the loss of a path.
type Model uint8

const (
	// Budget adds free space loss, diffraction (P.526) and gas loss (P.676). It is the usual method for microwave links.
	Budget Model = iota
	// P1812 is the model for terrestrial services from 30 MHz to 6 GHz, with ducts and troposcatter.
	P1812
	// P2001 is the general model from 30 MHz to 50 GHz, with fading, rain, ducts, troposcatter and sporadic E.
	P2001
)

func (m Model) String() string {
	return [...]string{"budget", "P.1812", "P.2001"}[min(m, P2001)]
}

// Trees selects what the trees do. The calculation knows them only from the land cover, so without it all objects are solid.
type Trees uint8

const (
	// RealTrees uses the smallest loss of three ways: over the trees as obstacles, through them with the loss of P.833, or through
	// the wood at a site and over all others.
	RealTrees Trees = iota
	// SolidTrees are obstacles, as the ground and the buildings.
	SolidTrees
	// NoTrees calculates as if there were no trees.
	NoTrees
)

// ErrNoClimate tells that a calculation needs the climate file.
var ErrNoClimate = errors.New("there is no climate data")

// Loss is the loss between two isotropic antennas, in dB.
type Loss struct {
	FreeSpace   float64
	Diffraction float64 // terrain, buildings, and trees if the wave goes over them
	Foliage     float64 // trees, if the wave goes through them
	Gas         float64
	Model       float64 // all other loss of the models P1812 and P2001, which do not have separate parts
	Trees       float64 // length of the path in the crowns, m
}

// Total returns the sum of all parts.
func (l *Loss) Total() float64 { return l.FreeSpace + l.Diffraction + l.Foliage + l.Gas + l.Model }

// engine calculates the loss of paths. It keeps its work memory, so only one goroutine can use it.
type engine struct {
	c             *ridgeline.Cursor
	r             Radio // Radius must be set
	gas           float64
	bands         []bands // of each sample, if they come from sketches
	total         bool    // only the sum of the loss is important, so do not look for trees that cannot change it
	soft          []bool  // for each sample: the object is a tree that the wave can go through
	near          []bool  // for each sample: it is in a wood that contains a site
	d, floor, top []float64
	index         []int32 // sample of each point of the thin profile
	clutter       []float64
	zones         []propagation.Zone
}

func newEngine(c *ridgeline.Cursor, r Radio) *engine {
	return &engine{c: c, r: r, gas: propagation.GasAttenuation(r.GHz, propagation.StandardAir)}
}

// siteRange is the distance in m in which trees higher than an antenna put the site into the woodland.
const siteRange = 10

// bands has the land cover and the tree density of a sample.
type bands struct {
	class, density float32
	bare           float32 // height without the trees, m
}

// class returns the land cover of sample i, if it is known.
func (e *engine) class(i int, p ridgeline.Point) (class ridgeline.Class, known bool, err error) {
	if len(e.bands) > 0 {
		b := e.bands[i].class
		return ridgeline.Class(max(0, b)), b >= 0, nil
	}
	v, err := e.c.BandAt(ridgeline.LandCover, p)
	if err != nil {
		if errors.Is(err, ridgeline.ErrNoData) {
			err = nil
		}
		return 0, false, err
	}
	return ridgeline.Class(v), true, nil
}

// density returns the tree density of sample i. Without data it is 0.
func (e *engine) density(i int, p ridgeline.Point) (float64, error) {
	if len(e.bands) > 0 {
		return max(0, float64(e.bands[i].density)), nil
	}
	v, err := e.c.Density(p)
	if err != nil && errors.Is(err, ridgeline.ErrNoData) {
		err = nil
	}
	return v, err
}

// foliage has the trees near the ray of a path.
type foliage struct {
	length   float64 // of the ray in the crowns, m
	loss     float64 // on the way through all trees, dB
	siteLoss float64 // only through the woods that contain a site, dB
	site     bool    // a site is in a wood
}

// woodGap is the distance in m without trees that separates two woods.
const woodGap = 20

// scan finds the trees near the ray between two heights above sea level. Trees count in proportion to the part of the first
// Fresnel zone that is lower than their tops, so there is no step when the ray comes near the crowns. The limit of P.833 is only
// for the wood that contains a site: some trees at the mast do not make another wood on the path cheap.
func (e *engine) scan(p []ridgeline.Sample, tx, rx float64) (o foliage, err error) {
	n := len(p) - 1
	d := p[n].Dist
	e.soft = append(e.soft[:0], make([]bool, n+1)...)
	e.near = append(e.near[:0], make([]bool, n+1)...)
	first, last, end := 0, 0, math.Inf(-1) // samples of the wood, and where it ends
	length, site := 0., false
	flush := func() {
		l := propagation.Woodland(e.r.GHz, length, e.r.Pol, site)
		o.length += length
		o.loss += l
		if site {
			o.siteLoss += l
			o.site = true
			for i := first; i <= last; i++ {
				e.near[i] = true
			}
		}
	}
	for i := 1; i < n; i++ {
		s := &p[i]
		if !(s.Object > 0) {
			continue
		}
		ray := tx + (rx-tx)*s.Dist/d - s.Dist*(d-s.Dist)/(2*e.r.Radius*1000)
		f := ridgeline.FirstFresnel(s.Dist, d, e.r.GHz)
		width := p[i+1].Dist - p[i-1].Dist
		gap, atSite := max(woodGap, 1.5*width), min(s.Dist, d-s.Dist) <= max(siteRange, width/2)
		low := s.Surface < ray-f
		if low && !atSite && s.Dist-end > gap {
			continue // too low to have an effect. Other low trees only connect the parts of a wood
		}
		class, known, err := e.class(i, s.Point)
		if err != nil {
			return o, err
		}
		if !known || !class.Trees() {
			continue // without land cover, all objects are solid
		}
		if s.Dist-end > gap {
			flush()
			first, length, site = i, 0, false
		}
		last, end = i, s.Dist
		site = site || atSite
		e.soft[i] = true
		if low {
			continue
		}
		cover, err := e.density(i, s.Point)
		if err != nil {
			return o, err
		}
		part := 1.
		if f > 0 {
			part = min(1, (s.Surface-ray+f)/(2*f))
		}
		length += part * cover * width / 2
	}
	flush()
	return o, nil
}

// thin reduces a profile to at most 1000 intervals. Each point keeps the highest surface of its interval. With the value through,
// trees do not count. The sites keep the terrain height. Places without data take the height of the point before.
func (e *engine) thin(p []ridgeline.Sample, through bool) {
	n := len(p) - 1
	k := max(1, (n+999)/1000)
	size := 2 + (n+k-2)/k
	e.d, e.floor, e.top, e.index = slices.Grow(e.d[:0], size)[:size], slices.Grow(e.floor[:0], size)[:size], slices.Grow(e.top[:0], size)[:size], slices.Grow(e.index[:0], size)[:size]
	ds, floors, tops, index, at := e.d, e.floor, e.top, e.index, 0
	add := func(i int, d, floor, top float64) {
		ds[at], floors[at], tops[at], index[at] = d/1000, floor, top, int32(i)
		at++
	}
	add(0, 0, p[0].Terrain, p[0].Terrain)
	for i := 1; i < n; i += k {
		best, top := -1, math.Inf(-1)
		for j := i; j < min(i+k, n); j++ {
			s := &p[j]
			h := s.Surface
			if through && e.soft[j] {
				if h = s.Terrain; len(e.bands) > 0 {
					h = float64(e.bands[j].bare)
				}
			}
			if s.HasData() && h > top {
				best, top = j, h
			}
		}
		if best < 0 {
			add(i, p[i].Dist, floors[at-1], tops[at-1])
			continue
		}
		add(best, p[best].Dist, p[best].Terrain, top)
	}
	add(n, p[n].Dist, p[n].Terrain, p[n].Terrain)
}

// loss calculates a profile. The heights are above the ground, and the gains are for the model P2001.
func (e *engine) loss(ctx context.Context, p []ridgeline.Sample, tx, rx, gainTX, gainRX float64) (Loss, error) {
	n := len(p) - 1
	a, b := p[0].Terrain+tx, p[n].Terrain+rx
	km := p[n].Dist / 1000
	o := Loss{FreeSpace: propagation.FreeSpace(km, e.r.GHz)}
	var trees foliage
	scan := func() error {
		f, err := e.scan(p, a, b)
		if e.r.Trees == RealTrees {
			trees, o.Trees = f, f.length
		}
		return err
	}
	// For a map, the first calculation comes before the scan, because many paths need no scan. Without trees it is not possible.
	late := e.total && e.r.Trees != NoTrees
	if !late {
		if err := scan(); err != nil {
			return o, err
		}
	}
	excess := func(through bool) (float64, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		e.thin(p, through)
		if e.r.Model == Budget || len(e.d) < 5 {
			return propagation.Diffraction(propagation.Path{D: e.d, H: e.top, TX: a, RX: b, GHz: e.r.GHz, Radius: e.r.Radius, Pol: e.r.Pol}), nil
		}
		v, err := e.model(p, tx, rx, gainTX, gainRX)
		return v - o.FreeSpace, err
	}
	over, err := excess(e.r.Trees == NoTrees)
	if err != nil {
		return o, err
	}
	if late && e.r.Trees == RealTrees && !(over <= 0) { // a way through the trees cannot be better than a free path
		if err := scan(); err != nil {
			return o, err
		}
	}
	// The other ways: through all trees, or through the wood at a site and over the others.
	through := func(loss float64) error {
		if loss >= over+o.Foliage {
			return nil // this way cannot be better
		}
		under, err := excess(true)
		if err == nil && under+loss < over+o.Foliage {
			over, o.Foliage = under, loss
		}
		return err
	}
	if trees.length > 0 {
		if err := through(trees.loss); err != nil {
			return o, err
		}
		if trees.site && trees.siteLoss < trees.loss {
			for i, near := range e.near {
				e.soft[i] = e.soft[i] && near
			}
			if err := through(trees.siteLoss); err != nil {
				return o, err
			}
		}
	}
	if e.r.Model == Budget {
		o.Diffraction, o.Gas = over, e.gas*km
	} else {
		o.Model = over
	}
	return o, nil
}

// surfaceRefractivity is the median surface refractivity at sea level in Poland, in N-units. In the map of P.453, it changes by
// less than 5 in Poland, which is 0.7 dB of the troposcatter loss in P.1812.
const surfaceRefractivity = 322

// model calculates the thin profile with P.1812 or P.2001.
func (e *engine) model(p []ridgeline.Sample, tx, rx, gainTX, gainRX float64) (float64, error) {
	if e.r.Climate == nil {
		return 0, ErrNoClimate
	}
	n := len(p) - 1
	mid := p[0].Point.Lerp(p[n].Point, .5)
	q := propagation.AreaPath{D: e.d, Terrain: e.floor, TX: tx, RX: rx, GHz: e.r.GHz, Pol: e.r.Pol, N050: surfaceRefractivity}
	q.Lat, _ = mid.LatLon()
	q.DN50, _ = e.r.Climate.At(ridgeline.DN50, mid)
	if err := e.findSea(p); err != nil {
		return 0, err
	}
	q.Zones = e.zones
	if e.r.Model == P1812 {
		e.clutter = slices.Grow(e.clutter[:0], len(e.d))[:len(e.d)]
		q.Clutter = e.clutter
		for i := range q.Clutter {
			q.Clutter[i] = e.top[i] - e.floor[i]
		}
		q.CoastTX, q.CoastRX = q.Coast()
		return propagation.P1812(q, e.r.time(), 50, propagation.LocationSigma(e.r.GHz, rx, p[n].Object, 100))
	}
	q.Terrain = e.top
	missing := ""
	v, err := propagation.P2001(propagation.WidePath{AreaPath: q, GainTX: gainTX, GainRX: gainRX, Field: func(name string, km float64) float64 {
		get := e.r.Climate.At
		if name == propagation.FieldTropo {
			get = e.r.Climate.Nearest
		}
		v, ok := get(name, p[0].Point.Lerp(p[n].Point, km*1000/p[n].Dist))
		if !ok {
			missing = name
		}
		return v
	}}, e.r.time())
	if missing != "" {
		return 0, fmt.Errorf("%w for %q", ErrNoClimate, missing)
	}
	return v.Total, err
}

// findSea sets the zone of each point. The sea is water at sea level. Land is coastal if it is lower than 100 m and the path
// has sea in a distance of 50 km. The calculation knows only the coast on the path, not the coast at its sides.
func (e *engine) findSea(p []ridgeline.Sample) error {
	e.zones = append(e.zones[:0], make([]propagation.Zone, len(e.d))...)
	any := false
	for i, k := range e.index {
		s := &p[k]
		if !s.HasData() || s.Terrain > .6 {
			continue
		}
		v, err := e.c.BandAt(ridgeline.LandCover, s.Point)
		if err != nil && !errors.Is(err, ridgeline.ErrNoData) {
			return err
		}
		if ridgeline.Class(v) == ridgeline.ClassWater || s.Kind == ridgeline.GlobalModel && s.Terrain <= 0 {
			e.zones[i], any = propagation.Sea, true
		}
	}
	if !any {
		return nil
	}
	pass := func(i, step int) {
		last := math.Inf(-1)
		for ; i >= 0 && i < len(e.zones); i += step {
			at := e.d[i] * float64(step)
			if e.zones[i] == propagation.Sea {
				last = at
			} else if at-last <= 50 && e.floor[i] < 100 {
				e.zones[i] = propagation.Coastal
			}
		}
	}
	pass(0, 1)
	pass(len(e.zones)-1, -1)
	return nil
}
