package link

import (
	"cmp"
	"context"
	"errors"
	"iter"
	"math"
	"runtime"
	"slices"
	"sync"

	"github.com/consi/clearhop/ridgeline"
)

// Area describes a coverage calculation.
type Area struct {
	Center   ridgeline.Point
	Radius   float64 // m
	Step     float64 // distance between receivers, m
	Receiver Site    // height, antenna and feeder of all receivers; the antennas point at the sector
	Workers  int     // 0 = one for each processor
	// Samples limits the heights that the calculation reads on each path. They are 1 to 4 m apart, so a path of more than 4 m x
	// Samples has more of them. 0 = 800. Fewer heights miss obstacles, so the result is too good. RMS error against heights with a
	// distance of 1 m, in dB, on real data around a town:
	//
	//	                  800    2000   3000
	//	1.5 to 6 km       3.1    2.0    1.7
	//	7 to 25 km        3.0    3.0    3.0
	Samples int
	// Relief gives the relief of a tile, and false if it is not ready. If it is set, paths of 2 km or more use it for all places
	// that are far from the sites. In flat land, paths of more than 8 km are still 1 to 2 dB too good. A path of 50 km goes through 800 blocks, so this is 20 to 40 times faster. RMS error against
	// heights with a distance of 1 m, in dB, 4 to 42 km around a mountain at 145 MHz and 5.8 GHz:
	//
	//	800 samples  1.6 to 3.4  2.9 to 5.2
	//	Relief       2.2 to 3.7  3.4 to 5.1
	//	Rough        4.4 to 5.7  5.5 to 9.8
	Relief func(ridgeline.TileID) (*ridgeline.Relief, bool)
	// Rough uses the relief also at the receivers. It is 4 times faster again, and good for a first look.
	Rough bool
	// Careful reads the blocks at each place where an object can come near the ray, on paths of all lengths. Without it, this ends
	// at 8 km. It is for files.
	Careful bool
	// Window limits the calculation to a part of the circle. The places do not move.
	Window *ridgeline.Bounds
	// Known gives values that the caller has from a coarser map of the same area, or false. The place is a number of steps to
	// the east and to the north of the centre. All workers call it at the same time.
	Known func(east, north int) (received, elevation float32, ok bool)
}

// Row is one row of a coverage map, from west to east. Received is in dBm, NaN outside the circle or without data.
type Row struct {
	Index    int     // 0 is the north row
	Rows     int     // number of all rows
	East     int     // place of the first point: steps from the centre to the east
	North    int     // place of the row: steps from the centre to the north
	West     float64 // easting of the first point
	Northing float64
	Received []float32
	// Elevation is the direction from the sector to each receiver, degrees above the horizontal. With an isotropic sector, this and
	// Received are sufficient to apply any antenna later, without a new calculation.
	Elevation []float32
}

// mostSide is the largest number of places on a side of a map. The radius has no limit, because a detail map is a small part of it.
const mostSide = 40000

// Cover calculates the received power around a sector. If the radio has no climate, it uses the climate of the store. The rows
// come from north to south. If the loop ends early, all work stops before Cover returns.
func Cover(ctx context.Context, st *ridgeline.Store, tx Site, r Radio, a Area) iter.Seq2[Row, error] {
	return func(yield func(Row, error) bool) {
		if err := r.check(); err != nil {
			yield(Row{}, err)
			return
		}
		if !(a.Step >= 1) || !(a.Radius >= a.Step) {
			yield(Row{}, errors.New("the step must be 1 m or more, and not more than the radius"))
			return
		}
		var err error
		if r.Climate == nil {
			if r.Climate, err = st.Climate(); err != nil {
				yield(Row{}, errors.Join(ErrNoClimate, err))
				return
			}
		}
		if _, r.Radius, err = r.climateAt(a.Center); err != nil {
			yield(Row{}, err)
			return
		}
		span, ok := a.span()
		if !ok {
			yield(Row{}, errors.New("this part of the map is not in the circle"))
			return
		}
		if span.east-span.west > mostSide || span.north-span.south > mostSide {
			yield(Row{}, errors.New("the map has too many places: use a larger step or a smaller part"))
			return
		}
		n := a.Workers
		if n <= 0 {
			n = runtime.GOMAXPROCS(0)
		}
		ctx, cancel := context.WithCancel(ctx)
		// The rows go out in bands. The workers calculate squares of a band, because the paths to neighbouring places go through the
		// same blocks. With complete rows, the blocks do not fit into the cache, and each one is decoded again and again.
		side := max(4, min(8, int(squareSize/a.Step))) // larger squares are not faster, and the rows come later
		width, height := span.east-span.west+1, span.north-span.south+1
		type band struct {
			rows []Row
			errs []error // of each square
			left sync.WaitGroup
		}
		type job struct {
			*band
			square int
		}
		jobs, queue := make(chan job, n), make(chan *band, 2) // the queue limits the rows in memory
		var wg sync.WaitGroup
		defer wg.Wait()
		defer cancel()
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := worker{engine: newEngine(st.Cursor(), r), tx: tx, a: a}
				w.total = true
				defer w.c.Close()
				for j := range jobs {
					j.errs[j.square] = w.square(ctx, j.rows, j.square*side, min((j.square+1)*side, width))
					j.left.Done()
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(jobs)
			defer close(queue)
			for first := 0; first < height; first += side {
				b := &band{rows: make([]Row, min(side, height-first)), errs: make([]error, (width+side-1)/side)}
				for i := range b.rows {
					north := span.north - first - i
					b.rows[i] = Row{Index: first + i, Rows: height, East: span.west, North: north, West: a.Center.E + float64(span.west)*a.Step, Northing: a.Center.N + float64(north)*a.Step, Received: make([]float32, width), Elevation: make([]float32, width)}
				}
				b.left.Add(len(b.errs))
				select {
				case queue <- b:
				case <-ctx.Done():
					return
				}
				for i := range b.errs {
					jobs <- job{b, i} // the workers take all jobs, also after the end of the context
				}
			}
		}()
		for b := range queue {
			b.left.Wait()
			if i := slices.IndexFunc(b.errs, func(err error) bool { return err != nil }); i >= 0 {
				yield(Row{}, b.errs[i])
				return
			}
			for _, row := range b.rows {
				if !yield(row, nil) {
					return
				}
			}
		}
		if err := ctx.Err(); err != nil {
			yield(Row{}, err)
		}
	}
}

// squareSize is the largest side in m of the squares of places that one worker calculates.
const squareSize = 2000

type worker struct {
	*engine
	tx  Site
	a   Area
	buf []ridgeline.Sample

	relief   *ridgeline.Relief // of the tile reliefOf
	reliefOf ridgeline.TileID
	ready    bool
}

// span has the first and the last place on each axis, in steps from the centre.
type span struct{ west, east, south, north int }

func (a *Area) span() (span, bool) {
	h := int(a.Radius / a.Step)
	o := span{-h, h, -h, h}
	if b := a.Window; b != nil {
		steps := func(v float64) float64 { return math.Max(float64(-h-1), math.Min(float64(h+1), v/a.Step)) }
		o.west, o.east = max(-h, int(math.Ceil(steps(b.MinE-a.Center.E)))), min(h, int(math.Floor(steps(b.MaxE-a.Center.E))))
		o.south, o.north = max(-h, int(math.Ceil(steps(b.MinN-a.Center.N)))), min(h, int(math.Floor(steps(b.MaxN-a.Center.N))))
	}
	return o, o.west <= o.east && o.south <= o.north
}

// square calculates the places from one column to another one in some rows.
func (w *worker) square(ctx context.Context, rows []Row, from, to int) error {
	for _, o := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		for i := from; i < to; i++ {
			if w.a.Known != nil {
				if v, el, ok := w.a.Known(o.East+i, o.North); ok {
					o.Received[i], o.Elevation[i] = v, el
					continue
				}
			}
			v, el, err := w.received(ctx, ridgeline.Point{E: o.West + float64(i)*w.a.Step, N: o.Northing})
			if err != nil {
				return err
			}
			o.Received[i], o.Elevation[i] = float32(v), float32(el)
		}
	}
	return nil
}

// received returns the power at one receiver and its elevation. It uses a coarser profile than Evaluate on long paths.
func (w *worker) received(ctx context.Context, p ridgeline.Point) (power, elevation float64, err error) {
	if w.a.Center.Dist(p) > w.a.Radius {
		return math.NaN(), 0, nil
	}
	d := w.tx.Point.Dist(p)
	if d < 1 {
		return math.NaN(), 0, nil
	}
	rough := w.a.Rough && w.isLong(d)
	if rough { // before the long work
		s, _, ready := w.rough(p)
		if rough = ready; ready && !s.HasData() {
			return math.NaN(), 0, nil
		}
	}
	if !rough {
		if end, err := w.c.At(p); err != nil || !end.HasData() {
			return math.NaN(), 0, err
		}
	}
	if err := w.profile(ctx, p, d); err != nil {
		return 0, 0, err
	}
	n := len(w.buf) - 1
	if !w.buf[0].HasData() || !w.buf[n].HasData() {
		return math.NaN(), 0, nil
	}
	rx := &w.a.Receiver
	az, el := azimuth(w.tx.Point, p), (math.Atan((w.buf[n].Terrain+rx.Height-w.buf[0].Terrain-w.tx.Height)/d)-d/2/(w.r.Radius*1000))*180/math.Pi
	g, gt := 0., gain(&w.tx, az, el)
	if rx.Antenna != nil {
		g = rx.Antenna.Gain(0, 0)
	}
	l, err := w.loss(ctx, w.buf, w.tx.Height, rx.Height, gt, g)
	if err != nil {
		return 0, 0, err
	}
	return w.tx.Power - w.tx.Feeder + gt - l.Total() + g - rx.Feeder, el, nil
}

// profile reads the heights of the path to p. Paths for which Samples gives a distance of 4 m or more use sketches of the blocks.
// The sites are always exact.
func (w *worker) profile(ctx context.Context, p ridgeline.Point, d float64) (err error) {
	step := max(1, d/float64(cmp.Or(w.a.Samples, 800)))
	w.bands = w.bands[:0]
	if w.isLong(d) {
		if ok, err := w.long(ctx, p, d); ok || err != nil {
			return err
		}
		w.bands = w.bands[:0]
	}
	if step < ridgeline.SketchStep {
		w.buf, err = w.c.AppendProfile(ctx, w.buf[:0], w.tx.Point, p, step)
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w.buf = w.buf[:0]
	step = ridgeline.SketchStep // more would not see all obstacles
	n := int(math.Ceil(d/step - 1e-9))
	for i := range n + 1 {
		at := min(d, float64(i)*step)
		q := w.tx.Point.Lerp(p, at/d)
		var s ridgeline.SketchSample
		if i == 0 || i == n {
			s.Sample, err = w.c.At(q)
		} else {
			s, err = w.c.Sketch(q)
		}
		if err != nil {
			return err
		}
		s.Dist = at
		w.buf, w.bands = append(w.buf, s.Sample), append(w.bands, bands{float32(s.Class), float32(s.Density), float32(s.Terrain)})
	}
	return nil
}

// Near the sites, a long path reads the sketches of the blocks, because there a small error of a height is a large error of an
// angle. These are the distances in m. All paths have the same sector, so its blocks are always in the cache.
const (
	nearSector   = 1000
	nearReceiver = 150
	reliefPath   = 2000 // shorter paths do not use the relief
	// Up to this length, a path in a map that is not rough also reads the sketches at each place where an object can come near the
	// ray. In flat land this is almost everywhere, and each house and tree is important. From a mountain it is a small part.
	longPath = 8000
	slack    = 15 // m that an object can be higher than the top in the relief, because that is a mean
	treeNear = 2  // in a rough map, a receiver in the woods has a tree at this distance. The value comes from a comparison
)

// isLong tells if a path uses the relief.
func (w *worker) isLong(d float64) bool {
	return w.a.Relief != nil && d >= reliefPath
}

// long reads the heights of a long path from the relief, and near the sites from the sketches. It gives false if the relief of a
// tile is not ready.
func (w *worker) long(ctx context.Context, p ridgeline.Point, d float64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	w.buf = w.buf[:0]
	a := w.tx.Point
	add := func(at float64, s ridgeline.Sample, b bands) {
		s.Dist = at
		w.buf, w.bands = append(w.buf, s), append(w.bands, b)
	}
	near := func(from, to float64) error {
		for at := from; at < to; at += ridgeline.SketchStep {
			s, err := w.c.Sketch(a.Lerp(p, at/d))
			if err != nil {
				return err
			}
			s.Dist = at
			w.buf, w.bands = append(w.buf, s.Sample), append(w.bands, bands{float32(s.Class), float32(s.Density), float32(s.Terrain)})
		}
		return nil
	}
	s, err := w.c.At(a)
	if err != nil {
		return false, err
	}
	add(0, s, bands{class: -1, density: -1, bare: float32(s.Terrain)})
	if err := near(ridgeline.SketchStep, nearSector); err != nil {
		return false, err
	}
	end, careful := d-nearReceiver, !w.a.Rough && (w.a.Careful || d < longPath)
	var tx, rx float64 // heights of the antennas above sea level
	if w.a.Rough {
		end = d
	} else if careful {
		q, err := w.c.At(p)
		if err != nil {
			return false, err
		}
		tx, rx = s.Terrain+w.tx.Height, q.Terrain+w.a.Receiver.Height
	}
	// It gets only the height: with a pointer to the sample, each sample of the relief goes to the heap.
	close := func(at, surface float64) bool {
		ray := tx + (rx-tx)*at/d - at*(d-at)/(2*w.r.Radius*1000)
		return !(surface+slack < ray-ridgeline.FirstFresnel(at, d, w.r.GHz))
	}
	for at := float64(nearSector); at < end; at += ridgeline.ReliefStep {
		s, b, ready := w.rough(a.Lerp(p, at/d))
		if !ready {
			return false, nil
		}
		// The part of the path up to the next sample goes through up to three cells.
		read := careful && close(at, s.Surface)
		for k := 1.; k <= 2 && careful && !read; k++ {
			to := min(d, at+k*ridgeline.ReliefStep/2)
			o, _, ready := w.rough(a.Lerp(p, to/d))
			if !ready {
				return false, nil
			}
			read = close(to, o.Surface)
		}
		if read {
			if err := near(at, min(end, at+ridgeline.ReliefStep)); err != nil {
				return false, err
			}
			continue
		}
		add(at, s, b)
	}
	if w.a.Rough {
		s, b, ready := w.rough(p)
		if b.density >= .5 {
			add(d-treeNear, s, b)
		}
		add(d, s, b)
		return ready, nil
	}
	if err := near(end, d); err != nil {
		return false, err
	}
	if s, err = w.c.At(p); err != nil {
		return false, err
	}
	add(d, s, bands{class: -1, density: -1, bare: float32(s.Terrain)})
	return true, nil
}

// rough returns the cell of the relief at p. A place without data gives a sample without data.
func (w *worker) rough(p ridgeline.Point) (s ridgeline.Sample, b bands, ready bool) {
	const n = ridgeline.ReliefSize
	s = ridgeline.Sample{Point: p, Sigma: math.Inf(1)}
	e, north := int(math.Floor(p.E+.5)), int(math.Floor(p.N+.5))
	id := ridgeline.TileID{E: e >> 14, N: north >> 14}
	if id != w.reliefOf || !w.ready {
		w.relief, w.ready = w.a.Relief(id)
		w.reliefOf = id
	}
	r := w.relief
	if r == nil {
		return s, b, w.ready
	}
	i := (n-1-(north&(ridgeline.TileSize-1))/ridgeline.ReliefStep)*n + (e&(ridgeline.TileSize-1))/ridgeline.ReliefStep
	if r.Terrain[i] == ridgeline.NoRelief {
		return s, b, true
	}
	const top = ridgeline.ReliefTopUnit / 100.
	s.Kind, s.Terrain = ridgeline.LidarEVRF, float64(r.Terrain[i])*(ridgeline.ReliefUnit/100.)
	s.Surface = s.Terrain + float64(r.Crown[i])*top
	b = bands{class: float32(ridgeline.ClassOpen), bare: float32(s.Terrain + float64(r.Solid[i])*top)}
	if t := r.Trees[i]; t > 0 {
		s.Object = float64(r.Crown[i]) * top
		b.class, b.density = float32(ridgeline.ClassForest), float32(t)/100
	}
	return s, b, true
}
